// Package setup holds the shared command line helpers for the paintboard
// tools: server metadata, token claiming and target construction.
package setup

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"paintboard/internal/pb"
)

// Meta is the subset of /api/meta used by the clients.
type Meta struct {
	Protocol int `json:"protocol"`
	Board    struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"board"`
	Issuance struct {
		AccessMode string `json:"access_mode"`
	} `json:"issuance"`
}

// FetchMeta reads the server metadata document.
func FetchMeta(server string) (*Meta, error) {
	c := &http.Client{Timeout: 20 * time.Second}
	resp, err := c.Get(strings.TrimRight(server, "/") + "/api/meta")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("meta: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var m Meta
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// ClaimToken asks the server to issue a paint token for uid.
func ClaimToken(server string, uid uint32) ([16]byte, error) {
	return ClaimTokenWithKey(server, uid, "")
}

// ClaimTokenWithKey asks the server to issue a paint token for uid, presenting
// the Luogu access key when the server requires one. An empty access key keeps
// the anonymous access_mode=none behaviour.
func ClaimTokenWithKey(server string, uid uint32, accessKey string) ([16]byte, error) {
	var zero [16]byte
	reqBody := struct {
		UID       uint32 `json:"uid"`
		AccessKey string `json:"access_key,omitempty"`
	}{UID: uid, AccessKey: strings.TrimSpace(accessKey)}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return zero, err
	}
	body := strings.NewReader(string(payload))
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Post(strings.TrimRight(server, "/")+"/api/paint-token", "application/json", body)
	if err != nil {
		return zero, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != 200 {
		return zero, fmt.Errorf("HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var r struct {
		PaintToken string `json:"paint_token"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return zero, err
	}
	return ParseUUID(r.PaintToken)
}

// ParseUUID decodes a 32 hex digit token, with or without dashes.
func ParseUUID(s string) ([16]byte, error) {
	var out [16]byte
	s = strings.ReplaceAll(strings.TrimSpace(s), "-", "")
	if len(s) != 32 {
		return out, fmt.Errorf("want 32 hex digits, got %d", len(s))
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return out, err
	}
	copy(out[:], b)
	return out, nil
}

// MaskToken shortens a raw token string for display in messages.
func MaskToken(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "-", "")
	if len(s) < 12 {
		return "****"
	}
	return s[:4] + "…" + s[len(s)-4:]
}

// ResolveTokens turns the -tokens/-uids flags into paint tokens. When explicit
// tokens are given they are used as-is; otherwise one token is claimed per uid
// (only possible when the server has access_mode=none).
func ResolveTokens(server, uidsRaw, tokensRaw string, meta *Meta) ([][16]byte, []uint32, error) {
	if strings.TrimSpace(tokensRaw) != "" {
		var out [][16]byte
		for _, part := range strings.Split(tokensRaw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			t, err := ParseUUID(part)
			if err != nil {
				return nil, nil, fmt.Errorf("bad token %q: %w", part, err)
			}
			out = append(out, t)
		}
		if len(out) == 0 {
			return nil, nil, errors.New("no paint tokens")
		}
		return out, nil, nil
	}

	var uids []uint32
	for _, part := range strings.Split(uidsRaw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		v, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return nil, nil, fmt.Errorf("bad uid %q", part)
		}
		uids = append(uids, uint32(v))
	}
	if len(uids) == 0 {
		return nil, nil, errors.New("provide -tokens or -uids (or PB_TOKENS / PB_UIDS)")
	}
	if meta.Issuance.AccessMode != "none" {
		return nil, nil, fmt.Errorf("server access_mode=%q needs a captcha or luogu access key; provide -tokens",
			meta.Issuance.AccessMode)
	}
	out := make([][16]byte, 0, len(uids))
	for _, uid := range uids {
		t, err := ClaimToken(server, uid)
		if err != nil {
			return nil, nil, fmt.Errorf("claim uid %d: %w", uid, err)
		}
		out = append(out, t)
		fmt.Printf("claimed paint token for uid %d\n", uid)
	}
	return out, uids, nil
}

// BuildTarget builds the target picture either from a solid rectangle or an
// image file scaled by an arbitrary factor (below 1 shrinks it). bgRaw optionally
// paints a black square behind the figure once the main target is complete:
// the background fills the target's footprint widened to a square, so the result
// reads as a square badge instead of a loose copy of the figure's aspect ratio.
// The rest of the canvas is left alone. halo is the width in cells of a ring
// painted around near-white parts of the pattern: those pixels would otherwise
// merge with the white canvas.
func BuildTarget(w, h int, path, rectRaw, colorRaw, bgRaw string, scale float64, xOff, yOff, halo int) (*pb.Target, error) {
	var bgCol uint32
	hasBG := false
	switch strings.ToLower(strings.TrimSpace(bgRaw)) {
	case "", "none", "off":
	default:
		col, err := ParseColor(bgRaw)
		if err != nil {
			return nil, fmt.Errorf("bad -bg: %w", err)
		}
		bgCol, hasBG = col, true
	}
	withBackground := func(x0, y0, x1, y1 int, fg func(x, y int) (uint32, bool)) *pb.Target {
		if !hasBG {
			return pb.BuildTarget(w, h, fg)
		}
		x0, y0, x1, y1 = squareBox(x0, y0, x1, y1, w, h)
		if x1 <= x0 || y1 <= y0 {
			return pb.BuildTarget(w, h, fg)
		}
		bg := func(x, y int) (uint32, bool) {
			if x < x0 || x >= x1 || y < y0 || y >= y1 {
				return 0, false
			}
			if _, ok := fg(x, y); ok {
				return 0, false
			}
			return bgCol, true
		}
		return pb.BuildLayeredTarget(w, h, fg, bg)
	}
	if rectRaw != "" {
		var x, y, rw, rh int
		if _, err := fmt.Sscanf(rectRaw, "%d,%d,%d,%d", &x, &y, &rw, &rh); err != nil {
			return nil, fmt.Errorf("bad -rect %q", rectRaw)
		}
		col, err := ParseColor(colorRaw)
		if err != nil {
			return nil, err
		}
		t := withBackground(x, y, x+rw, y+rh, func(px, py int) (uint32, bool) {
			if px >= x && px < x+rw && py >= y && py < y+rh {
				return col, true
			}
			return 0, false
		})
		t.SrcW, t.SrcH, t.OffX, t.OffY = rw, rh, x, y
		t.BasePx = rw * rh
		return t, nil
	}
	if path == "" {
		return nil, errors.New("provide -target <image> or -rect x,y,w,h")
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	if scale <= 0 {
		scale = 1
	}
	if scale < 0.05 {
		scale = 0.05
	}
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	iw := int(math.Round(float64(sw) * scale))
	ih := int(math.Round(float64(sh) * scale))
	if iw < 1 {
		iw = 1
	}
	if ih < 1 {
		ih = 1
	}
	if xOff < 0 {
		xOff = (w - iw) / 2
	}
	if yOff < 0 {
		yOff = (h - ih) / 2
	}
	grid := make([]uint32, w*h)
	mask := make([]bool, w*h)
	// Nearest-neighbour resampling. Each destination cell samples its source
	// rectangle, so an integer upscale is exactly block replication while a
	// downscale still keeps thin strokes (any covered pixel is a candidate).
	for dy := 0; dy < ih; dy++ {
		sy0, sy1 := dy*sh/ih, (dy+1)*sh/ih
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		py := yOff + dy
		if py < 0 || py >= h {
			continue
		}
		for dx := 0; dx < iw; dx++ {
			sx0, sx1 := dx*sw/iw, (dx+1)*sw/iw
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			col, ok := sampleCell(img, b, sx0, sy0, sx1, sy1)
			if !ok {
				continue
			}
			px := xOff + dx
			if px < 0 || px >= w {
				continue
			}
			grid[py*w+px] = col
			mask[py*w+px] = true
		}
	}
	haloCol := pb.RGBA(0, 0, 0)
	if hasBG && !isNearWhite(bgCol) {
		haloCol = bgCol
	}
	addHalo(grid, mask, w, h, halo, haloCol)
	x0, y0, x1, y1 := w, h, 0, 0
	for py := 0; py < h; py++ {
		for px := 0; px < w; px++ {
			if !mask[py*w+px] {
				continue
			}
			if px < x0 {
				x0 = px
			}
			if py < y0 {
				y0 = py
			}
			if px >= x1 {
				x1 = px + 1
			}
			if py >= y1 {
				y1 = py + 1
			}
		}
	}
	t := withBackground(x0, y0, x1, y1, func(px, py int) (uint32, bool) {
		i := py*w + px
		return grid[i], mask[i]
	})
	t.SrcW, t.SrcH, t.OffX, t.OffY = b.Dx(), b.Dy(), xOff, yOff
	t.BasePx = countOpaque(img, b)
	return t, nil
}

// squareBox widens a box to a square while staying inside the board, centred on
// the original box. A square footprint keeps the badge look when the picture is
// wider than tall (or the reverse) and the background is a square.
func squareBox(x0, y0, x1, y1, w, h int) (int, int, int, int) {
	if x1 <= x0 || y1 <= y0 {
		return x0, y0, x1, y1
	}
	bw, bh := x1-x0, y1-y0
	side := maxInt(bw, bh)
	if side > w {
		side = w
	}
	if side > h {
		side = h
	}
	cx, cy := (x0+x1)/2, (y0+y1)/2
	nx0, ny0 := cx-side/2, cy-side/2
	if nx0 < 0 {
		nx0 = 0
	}
	if ny0 < 0 {
		ny0 = 0
	}
	if nx0+side > w {
		nx0 = w - side
	}
	if ny0+side > h {
		ny0 = h - side
	}
	return nx0, ny0, nx0 + side, ny0 + side
}

// maxInt is a local integer maximum helper.
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// countOpaque returns how many source pixels are opaque. It is independent of
// the scale and of the halo, so it is a stable baseline for automatic sizing.
func countOpaque(img image.Image, b image.Rectangle) int {
	n := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a >= 0x8000 {
				n++
			}
		}
	}
	return n
}

// sampleCell returns the opaque source pixel nearest the centre of the source
// rectangle [sx0,sx1) x [sy0,sy1). Choosing the nearest opaque pixel keeps
// thin strokes visible when the image is downscaled.
func sampleCell(img image.Image, b image.Rectangle, sx0, sy0, sx1, sy1 int) (uint32, bool) {
	cx, cy := (sx0+sx1)/2, (sy0+sy1)/2
	var best uint32
	bestD := -1
	for y := sy0; y < sy1; y++ {
		for x := sx0; x < sx1; x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			if a < 0x8000 {
				continue
			}
			d := (x-cx)*(x-cx) + (y-cy)*(y-cy)
			if bestD < 0 || d < bestD {
				bestD = d
				best = pb.RGBA(uint8(r>>8), uint8(g>>8), uint8(bl>>8))
			}
		}
	}
	return best, bestD >= 0
}

// addHalo covers cells within halo cells of a near-white pattern pixel with
// col. A white pattern would otherwise merge into the white canvas, so only
// near-white pattern pixels need the ring; coloured patterns are visible on
// their own and get no halo.
func addHalo(grid []uint32, mask []bool, w, h, halo int, col uint32) {
	if halo <= 0 {
		return
	}
	light := make([]bool, len(grid))
	anyLight := false
	for i, ok := range mask {
		if ok && isNearWhite(grid[i]) {
			light[i] = true
			anyLight = true
		}
	}
	if !anyLight {
		return
	}
	ring := make([]int, 0, 1024)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*w + x
			if mask[i] {
				continue
			}
			found := false
			for dy := -halo; dy <= halo && !found; dy++ {
				ny := y + dy
				if ny < 0 || ny >= h {
					continue
				}
				for dx := -halo; dx <= halo; dx++ {
					nx := x + dx
					if nx < 0 || nx >= w {
						continue
					}
					if light[ny*w+nx] {
						found = true
						break
					}
				}
			}
			if found {
				ring = append(ring, i)
			}
		}
	}
	for _, i := range ring {
		grid[i] = col
		mask[i] = true
	}
}

// isNearWhite reports whether a packed colour is close enough to white to
// disappear into the default white canvas.
func isNearWhite(col uint32) bool {
	const t = 0xe0
	return col&0xff >= t && (col>>8)&0xff >= t && (col>>16)&0xff >= t
}

// ParseColor converts "#rrggbb" to a protocol colour.
func ParseColor(s string) (uint32, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) != 6 {
		return 0, fmt.Errorf("bad colour %q (want #rrggbb)", s)
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 0, err
	}
	return pb.PackedRGB(uint32(v)), nil
}

// Env returns the environment variable or a default.
func Env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// EnvInt is Env for integers.
func EnvInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// EnvBool is Env for booleans.
func EnvBool(k string, def bool) bool {
	if v := os.Getenv(k); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

// EnvFloat is Env for floats.
func EnvFloat(k string, def float64) float64 {
	if v := os.Getenv(k); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return def
}

// EnvDuration is Env for durations.
func EnvDuration(k string, def time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}
