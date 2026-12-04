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
	return BuildTargetWithCaption(w, h, path, rectRaw, colorRaw, bgRaw, scale, xOff, yOff, halo, "")
}

// TestCaption is drawn under the badge while the board is in its test phase, so
// the shared canvas advertises where the project lives. The official phase
// drops the line and rebuilds the square plate around the badge alone.
const TestCaption = "paint.zzwdsj.cc.cd"

// BuildTargetWithCaption is BuildTarget with an optional caption drawn under
// the figure, used in the test phase to show the project URL. The caption is
// white and sits on the black square; its font scales with the figure (one font
// pixel becomes several board cells), so the line keeps the same proportion to
// the badge at every size and never grows wider than the figure when there is
// room for that.
func BuildTargetWithCaption(w, h int, path, rectRaw, colorRaw, bgRaw string, scale float64, xOff, yOff, halo int, caption string) (*pb.Target, error) {
	if strings.TrimSpace(path) == "" && strings.TrimSpace(rectRaw) == "" {
		return nil, errors.New("provide -target <image> or -rect x,y,w,h")
	}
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
	grid := make([]uint32, w*h)
	mask := make([]bool, w*h)
	var srcW, srcH, offX, offY, basePx int
	if rectRaw != "" {
		var x, y, rw, rh int
		if _, err := fmt.Sscanf(rectRaw, "%d,%d,%d,%d", &x, &y, &rw, &rh); err != nil {
			return nil, fmt.Errorf("bad -rect %q", rectRaw)
		}
		col, err := ParseColor(colorRaw)
		if err != nil {
			return nil, err
		}
		for py := y; py < y+rh; py++ {
			if py < 0 || py >= h {
				continue
			}
			for px := x; px < x+rw; px++ {
				if px < 0 || px >= w {
					continue
				}
				grid[py*w+px] = col
				mask[py*w+px] = true
			}
		}
		srcW, srcH, offX, offY, basePx = rw, rh, x, y, rw*rh
	} else {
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
		srcW, srcH, offX, offY, basePx = b.Dx(), b.Dy(), xOff, yOff, countOpaque(img, b)
	}
	haloCol := pb.RGBA(0, 0, 0)
	if hasBG && !isNearWhite(bgCol) {
		haloCol = bgCol
	}
	addHalo(grid, mask, w, h, halo, haloCol)
	x0, y0, x1, y1, ok := maskBounds(mask, w, h)
	var capX0, capY0, capX1, capY1 int
	if ok && caption != "" {
		cx0, cy0, cx1, cy1, drawn := drawCaption(grid, mask, w, h, x0, y0, x1, y1, caption)
		// The caption is white like the badge, so it needs the same dark ring to
		// be visible on the white canvas before the plate is painted.
		addHalo(grid, mask, w, h, halo, haloCol)
		x0, y0, x1, y1, _ = maskBounds(mask, w, h)
		if drawn {
			// Widen the box by the halo ring so the scheduler also keeps the
			// outline that makes the white glyphs visible.
			pad := halo
			if pad < 0 {
				pad = 0
			}
			capX0, capY0, capX1, capY1 = cx0-pad, cy0-pad, cx1+pad, cy1+pad
			if capX0 < 0 {
				capX0 = 0
			}
			if capY0 < 0 {
				capY0 = 0
			}
			if capX1 > w {
				capX1 = w
			}
			if capY1 > h {
				capY1 = h
			}
		}
	}
	withBackground := func() *pb.Target {
		fg := func(px, py int) (uint32, bool) {
			i := py*w + px
			return grid[i], mask[i]
		}
		if !hasBG {
			return pb.BuildTarget(w, h, fg)
		}
		bx0, by0, bx1, by1 := squareBox(x0, y0, x1, y1, w, h)
		if bx1 <= bx0 || by1 <= by0 {
			return pb.BuildTarget(w, h, fg)
		}
		bg := func(px, py int) (uint32, bool) {
			if px < bx0 || px >= bx1 || py < by0 || py >= by1 {
				return 0, false
			}
			if mask[py*w+px] {
				return 0, false
			}
			return bgCol, true
		}
		return pb.BuildLayeredTarget(w, h, fg, bg)
	}
	t := withBackground()
	t.SrcW, t.SrcH, t.OffX, t.OffY = srcW, srcH, offX, offY
	t.BasePx = basePx
	t.CaptionX0, t.CaptionY0, t.CaptionX1, t.CaptionY1 = capX0, capY0, capX1, capY1
	return t, nil
}

// maskBounds returns the bounding box of the painted cells with an exclusive
// right/bottom edge.
func maskBounds(mask []bool, w, h int) (x0, y0, x1, y1 int, ok bool) {
	x0, y0, x1, y1 = w, h, 0, 0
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
	if x1 <= x0 || y1 <= y0 {
		return 0, 0, 0, 0, false
	}
	return x0, y0, x1, y1, true
}

// captionGlyphs is a small bitmap font covering the characters of the project
// URL. Glyphs are mostly three columns wide with one blank column between them,
// except 'w' which gets five columns: a three-column 'w' collapses into a shape
// that is easily mistaken for other letters at board resolution. Unknown
// characters advance the pen and draw nothing.
var captionGlyphs = map[rune][5]string{
	'p': {"###", "#.#", "###", "#..", "#.."},
	'a': {".#.", "#.#", "###", "#.#", "#.#"},
	'i': {".#.", "##.", ".#.", ".#.", "###"},
	'n': {"#.#", "##.", "#.#", "#.#", "#.#"},
	't': {".#.", "###", ".#.", ".#.", "..#"},
	'.': {"...", "...", "...", "...", ".#."},
	'z': {"###", "..#", ".#.", "#..", "###"},
	'w': {"#...#", "#...#", "#.#.#", "#.#.#", ".#.#."},
	'd': {"..#", "..#", "###", "#.#", "###"},
	's': {".##", "#..", ".#.", "..#", "##."},
	'j': {"..#", "...", "..#", "..#", "##."},
	'c': {".##", "#..", "#..", "#..", ".##"},
}

// glyphColumns returns the bitmap width of a glyph.
func glyphColumns(rows [5]string) int {
	return len(rows[0])
}

// drawCaption renders text as white cells below the figure box and returns the
// text box (exclusive right/bottom edge). The font scales with the figure (one
// font pixel becomes a small run of board cells), so the line keeps its
// proportion to the badge at every size and grows with it. The black plate is
// derived from the painted cells afterwards, so the caption always sits on it.
func drawCaption(grid []uint32, mask []bool, w, h, x0, y0, x1, y1 int, text string) (int, int, int, int, bool) {
	text = strings.TrimSpace(text)
	if text == "" || x1 <= x0 || y1 <= y0 {
		return 0, 0, 0, 0, false
	}
	runes := []rune(text)
	cols := 0
	for _, r := range runes {
		if rows, ok := captionGlyphs[r]; ok {
			cols += glyphColumns(rows) + 1 // glyph plus one blank column
		} else {
			cols += 4
		}
	}
	if cols > 0 {
		cols-- // no blank column after the last glyph
	}
	if cols <= 0 {
		return 0, 0, 0, 0, false
	}
	figW := x1 - x0
	if cols > w {
		return 0, 0, 0, 0, false // not even a single-cell font fits on the board
	}
	// One glyph pixel is sized so the whole line is about as wide as the badge,
	// which makes the caption shrink and grow together with the picture. For a
	// badge that is too small for a readable line the font stays at one cell and
	// the black plate widens to hold it.
	cell := figW / cols
	if cell < 1 {
		cell = 1
	}
	if lim := w / cols; lim < cell {
		cell = lim
	}
	if cell < 1 {
		return 0, 0, 0, 0, false
	}
	textW, textH := cols*cell, 5*cell
	gap := cell
	if gap < 1 {
		gap = 1
	}
	tx := x0 + (figW-textW)/2
	if tx < 0 {
		tx = 0
	}
	if tx+textW > w {
		tx = w - textW
	}
	ty := y1 + gap
	if ty+textH > h {
		return 0, 0, 0, 0, false // no room below the figure
	}
	white := pb.RGBA(255, 255, 255)
	pen := tx
	for _, r := range runes {
		rows, ok := captionGlyphs[r]
		if !ok {
			pen += 4 * cell
			continue
		}
		gw := glyphColumns(rows)
		for gy := 0; gy < 5; gy++ {
			row := rows[gy]
			for gx := 0; gx < gw && gx < len(row); gx++ {
				if row[gx] != '#' {
					continue
				}
				for dy := 0; dy < cell; dy++ {
					py := ty + gy*cell + dy
					if py < 0 || py >= h {
						continue
					}
					for dx := 0; dx < cell; dx++ {
						px := pen + gx*cell + dx
						if px < 0 || px >= w {
							continue
						}
						grid[py*w+px] = white
						mask[py*w+px] = true
					}
				}
			}
		}
		pen += (gw + 1) * cell
	}
	return tx, ty, tx + textW, ty + textH, true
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
