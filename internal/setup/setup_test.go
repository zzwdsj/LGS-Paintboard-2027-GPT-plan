package setup

import (
	"testing"

	"paintboard/internal/pb"
)

func TestBuildTargetBackgroundLayer(t *testing.T) {
	tgt, err := BuildTarget(4, 4, "", "0,0,2,2", "#010203", "#0e90d2", 1, -1, -1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if tgt.Len() != 16 || tgt.PhaseEnd != 4 {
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
