// Command bot paints a target picture on an ikapb 2027 paintboard.
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"paintboard/internal/pb"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("fatal: %v", err)
	}
}

func run() error {
	var (
		server   = flag.String("server", env("PB_SERVER", "https://pb.ika.zip"), "server base URL")
		uidsRaw  = flag.String("uids", env("PB_UIDS", ""), "comma separated uids to claim paint tokens for")
		tokens   = flag.String("tokens", env("PB_TOKENS", ""), "comma separated paint token UUIDs")
		target   = flag.String("target", env("PB_TARGET", ""), "target image (png/jpeg/gif)")
		rectRaw  = flag.String("rect", env("PB_RECT", ""), `solid rectangle test target "x,y,w,h"`)
		colorRaw = flag.String("color", env("PB_COLOR", "#000000"), "colour for -rect")
		scale    = flag.Int("scale", envInt("PB_SCALE", 1), "integer upscale factor for -target")
		offX     = flag.Int("x", envInt("PB_X", -1), "target x offset (-1 = centre)")
		offY     = flag.Int("y", envInt("PB_Y", -1), "target y offset (-1 = centre)")
		public   = flag.Bool("public", envBool("PB_PUBLIC", true), "subscribe to the public board stream")
		dur      = flag.Duration("duration", envDuration("PB_DURATION", 0), "run time (0 = forever)")
		debug    = flag.Bool("debug", envBool("PB_DEBUG", false), "log every paint, result, brush and sonar")
	)
	flag.Parse()

	if len(flag.Args()) > 0 {
		return fmt.Errorf("unexpected arguments: %v", strings.Join(flag.Args(), " "))
	}

	meta, err := fetchMeta(*server)
	if err != nil {
		return err
	}
	if meta.Protocol != 1 {
		return fmt.Errorf("unsupported protocol %d", meta.Protocol)
	}
	w, h := meta.Board.Width, meta.Board.Height
	fmt.Printf("board %dx%d, access_mode=%s\n", w, h, meta.Issuance.AccessMode)

	tgt, err := buildTarget(w, h, *target, *rectRaw, *colorRaw, *scale, *offX, *offY)
	if err != nil {
		return err
	}
	if tgt.Len() == 0 {
		return errors.New("target has no pixels")
	}
	fmt.Printf("target: %d pixels\n", tgt.Len())

	secrets, uidList, err := resolveTokens(*server, *uidsRaw, *tokens, meta)
	if err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	return pb.Run(ctx, pb.Config{
		Server:  *server,
		Tokens:  secrets,
		UIDs:    uidList,
		Target:  tgt,
		Public:  *public,
		Timeout: *dur,
		Debug:   *debug,
		Logger:  log.New(os.Stderr, "", log.LstdFlags|log.Lmicroseconds),
	})
}

type metaResp struct {
	Protocol int `json:"protocol"`
	Board    struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"board"`
	Issuance struct {
		AccessMode string `json:"access_mode"`
	} `json:"issuance"`
}

func fetchMeta(server string) (*metaResp, error) {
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
	var m metaResp
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

func resolveTokens(server, uidsRaw, tokensRaw string, meta *metaResp) ([][16]byte, []uint32, error) {
	if strings.TrimSpace(tokensRaw) != "" {
		var out [][16]byte
		for _, part := range strings.Split(tokensRaw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			t, err := parseUUID(part)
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
		t, err := claimToken(server, uid)
		if err != nil {
			return nil, nil, fmt.Errorf("claim uid %d: %w", uid, err)
		}
		out = append(out, t)
		fmt.Printf("claimed paint token for uid %d\n", uid)
	}
	return out, uids, nil
}

func claimToken(server string, uid uint32) ([16]byte, error) {
	var zero [16]byte
	body := strings.NewReader(fmt.Sprintf(`{"uid":%d}`, uid))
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
	return parseUUID(r.PaintToken)
}

func parseUUID(s string) ([16]byte, error) {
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

func buildTarget(w, h int, path, rectRaw, colorRaw string, scale int, xOff, yOff int) (*pb.Target, error) {
	if rectRaw != "" {
		var x, y, rw, rh int
		if _, err := fmt.Sscanf(rectRaw, "%d,%d,%d,%d", &x, &y, &rw, &rh); err != nil {
			return nil, fmt.Errorf("bad -rect %q", rectRaw)
		}
		col, err := parseColor(colorRaw)
		if err != nil {
			return nil, err
		}
		return pb.BuildTarget(w, h, func(px, py int) (uint32, bool) {
			if px >= x && px < x+rw && py >= y && py < y+rh {
				return col, true
			}
			return 0, false
		}), nil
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
	if scale < 1 {
		scale = 1
	}
	b := img.Bounds()
	iw, ih := b.Dx()*scale, b.Dy()*scale
	if xOff < 0 {
		xOff = (w - iw) / 2
	}
	if yOff < 0 {
		yOff = (h - ih) / 2
	}
	grid := make([]uint32, w*h)
	mask := make([]bool, w*h)
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			if a < 0x8000 {
				continue
			}
			col := pb.RGBA(uint8(r>>8), uint8(g>>8), uint8(bl>>8))
			for dy := 0; dy < scale; dy++ {
				py := yOff + y*scale + dy
				if py < 0 || py >= h {
					continue
				}
				for dx := 0; dx < scale; dx++ {
					px := xOff + x*scale + dx
					if px < 0 || px >= w {
						continue
					}
					grid[py*w+px] = col
					mask[py*w+px] = true
				}
			}
		}
	}
	return pb.BuildTarget(w, h, func(px, py int) (uint32, bool) {
		i := py*w + px
		return grid[i], mask[i]
	}), nil
}

func parseColor(s string) (uint32, error) {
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

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func envBool(k string, def bool) bool {
	if v := os.Getenv(k); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

func envDuration(k string, def time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}
