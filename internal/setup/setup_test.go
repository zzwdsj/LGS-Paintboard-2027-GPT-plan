package setup

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"paintboard/internal/pb"
)

func TestBuildTargetScalesImage(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, opaque func(x, y int) bool) string {
		img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
		for y := 0; y < 4; y++ {
			for x := 0; x < 4; x++ {
				if opaque(x, y) {
					img.Set(x, y, color.White)
				}
			}
		}
		path := filepath.Join(dir, name)
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
		f.Close()
		return path
	}
	all := write("all.png", func(x, y int) bool { return true })

	small, err := BuildTarget(10, 10, all, "", "", "", 0.5, -1, -1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := small.ForegroundCount(); got != 4 {
		t.Fatalf("downscale: fg = %d, want 4", got)
	}
	if x0, y0, x1, y1, ok := small.ForegroundBounds(); !ok || x1-x0 != 2 || y1-y0 != 2 {
		t.Fatalf("downscale: bounds = (%d,%d)-(%d,%d), ok=%v, want 2x2", x0, y0, x1, y1, ok)
	}

	large, err := BuildTarget(20, 20, all, "", "", "", 2, -1, -1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := large.ForegroundCount(); got != 64 {
		t.Fatalf("upscale: fg = %d, want 64", got)
	}

	line := write("line.png", func(x, y int) bool { return x == 1 })
	thin, err := BuildTarget(10, 10, line, "", "", "", 0.5, -1, -1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := thin.ForegroundCount(); got != 2 {
		t.Fatalf("downscale thin stroke: fg = %d, want 2", got)
	}
}

func TestBuildTargetBackgroundLayer(t *testing.T) {
	// The rectangle is 4x2, so the background is the 4x4 square around it: eight
	// cells of background plus eight of figure, and nothing outside the square.
	tgt, err := BuildTarget(8, 8, "", "0,0,4,2", "#010203", "#0e90d2", 1, -1, -1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if tgt.Len() != 16 || tgt.PhaseEnd != 8 {
		t.Fatalf("len=%d phaseEnd=%d", tgt.Len(), tgt.PhaseEnd)
	}
	bg, err := ParseColor("#0e90d2")
	if err != nil {
		t.Fatal(err)
	}
	for p := tgt.PhaseEnd; p < tgt.Len(); p++ {
		if tgt.Colors[p] != bg {
			t.Fatalf("background pixel %d has colour %x", p, tgt.Colors[p])
		}
		x, y := int(tgt.Idx[p])%8, int(tgt.Idx[p])/8
		if x >= 4 || y >= 4 {
			t.Fatalf("background pixel (%d,%d) is outside the square footprint", x, y)
		}
	}
}

func TestBuildTargetBackgroundIsSquare(t *testing.T) {
	// A wide rectangle keeps its area but the background is square around it.
	tgt, err := BuildTarget(20, 20, "", "2,6,10,4", "#010203", "#000000", 1, -1, -1, 0)
	if err != nil {
		t.Fatal(err)
	}
	x0, y0, x1, y1 := 20, 20, 0, 0
	for pos := 0; pos < tgt.Len(); pos++ {
		x, y := int(tgt.Idx[pos])%20, int(tgt.Idx[pos])/20
		if x < x0 {
			x0 = x
		}
		if y < y0 {
			y0 = y
		}
		if x >= x1 {
			x1 = x + 1
		}
		if y >= y1 {
			y1 = y + 1
		}
	}
	if x1-x0 != y1-y0 || x1-x0 != 10 {
		t.Fatalf("footprint = (%d,%d)-(%d,%d), want a 10x10 square", x0, y0, x1, y1)
	}
	if x0 != 2 || y0 != 3 {
		t.Fatalf("square offset = (%d,%d), want the rectangle centred at (2,3)", x0, y0)
	}
}

func TestCaptionDrawsOnAllFourSides(t *testing.T) {
	const w, h = 400, 300
	draw := func(figW, figH int, fontScale float64) []captionBox {
		grid := make([]uint32, w*h)
		mask := make([]bool, w*h)
		boxes, ok := drawCaptions(grid, mask, w, h, 100, 100, 100+figW, 100+figH, TestCaption, fontScale, 0)
		if !ok || len(boxes) != 4 {
			t.Fatalf("fig %dx%d scale %.1f: boxes=%d ok=%v, want 4", figW, figH, fontScale, len(boxes), ok)
		}
		return boxes
	}
	// One glyph pixel is figW/73 cells wide ('w' takes five columns), so the
	// horizontal lines span the figure width and the vertical ones its height.
	for _, size := range []int{73, 146} {
		cell := size / 73
		boxes := draw(size, size, 1)
		for i, b := range boxes {
			bw, bh := b.X1-b.X0, b.Y1-b.Y0
			if i < 2 { // above and below
				if bw != size || bh != 5*cell {
					t.Fatalf("size %d: horizontal box %d = %dx%d, want %dx%d", size, i, bw, bh, size, 5*cell)
				}
				continue
			}
			if bw != 5*cell || bh != size {
				t.Fatalf("size %d: vertical box %d = %dx%d, want %dx%d", size, i, bw, bh, 5*cell, size)
			}
		}
	}
	// The admin multiplier scales the glyphs independently of the figure.
	b := draw(73, 73, 2)[0]
	if bw, bh := b.X1-b.X0, b.Y1-b.Y0; bw != 146 || bh != 10 {
		t.Fatalf("2x caption = %dx%d, want 146x10", bw, bh)
	}
}

func TestBuildTargetCaptionOnlyInTestPhase(t *testing.T) {
	const w, h = 120, 80
	plain, err := BuildTargetWithCaption(w, h, "", "10,10,71,20", "#ffffff", "#000000", 1, -1, -1, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	testPhase, err := BuildTargetWithCaption(w, h, "", "10,10,71,20", "#ffffff", "#000000", 1, -1, -1, 1, TestCaption)
	if err != nil {
		t.Fatal(err)
	}
	if testPhase.BasePx != plain.BasePx {
		t.Fatalf("caption changed BasePx: %d vs %d", testPhase.BasePx, plain.BasePx)
	}
	if testPhase.ForegroundCount() <= plain.ForegroundCount() {
		t.Fatalf("caption added no pixels: %d vs %d", testPhase.ForegroundCount(), plain.ForegroundCount())
	}
	_, py0, _, py1, _ := plain.ForegroundBounds()
	_, ty0, _, ty1, _ := testPhase.ForegroundBounds()
	if ty0 >= py0 || ty1 <= py1 {
		t.Fatalf("caption bounds = (%d,%d), want text above and below the figure (%d,%d)", ty0, ty1, py0, py1)
	}
	// The black plate has to hold the caption line as well.
	if testPhase.PhaseEnd == 0 || testPhase.Len() <= testPhase.PhaseEnd {
		t.Fatalf("no background plate behind the captioned target: len=%d phaseEnd=%d", testPhase.Len(), testPhase.PhaseEnd)
	}
}

func TestBuildTargetBackgroundDisabled(t *testing.T) {
	for _, raw := range []string{"", "none", "off"} {
		tgt, err := BuildTarget(4, 4, "", "0,0,2,2", "#010203", raw, 1, -1, -1, 0)
		if err != nil {
			t.Fatal(err)
		}
		if tgt.Len() != 4 || tgt.PhaseEnd != 0 {
			t.Fatalf("%q: len=%d phaseEnd=%d", raw, tgt.Len(), tgt.PhaseEnd)
		}
	}
}

func TestAddHaloRingsPattern(t *testing.T) {
	const w, h = 7, 7
	grid := make([]uint32, w*h)
	mask := make([]bool, w*h)
	white := pb.RGBA(255, 255, 255)
	mask[3*w+3] = true
	grid[3*w+3] = white
	black := pb.RGBA(0, 0, 0)
	addHalo(grid, mask, w, h, 1, black)
	for y := 2; y <= 4; y++ {
		for x := 2; x <= 4; x++ {
			i := y*w + x
			if !mask[i] {
				t.Fatalf("(%d,%d) not filled by halo", x, y)
			}
			if x == 3 && y == 3 {
				if grid[i] != white {
					t.Fatalf("pattern pixel recoloured %x", grid[i])
				}
			} else if grid[i] != black {
				t.Fatalf("halo pixel (%d,%d) colour %x", x, y, grid[i])
			}
		}
	}
	if mask[1*w+1] {
		t.Fatal("halo is wider than requested")
	}
}

func TestAddHaloSkipsColouredPattern(t *testing.T) {
	const w, h = 7, 7
	grid := make([]uint32, w*h)
	mask := make([]bool, w*h)
	mask[3*w+3] = true
	grid[3*w+3] = pb.RGBA(200, 30, 40)
	addHalo(grid, mask, w, h, 1, pb.RGBA(0, 0, 0))
	for i, ok := range mask {
		if ok && i != 3*w+3 {
			t.Fatalf("coloured pattern should not get a halo, got cell %d", i)
		}
	}
}
