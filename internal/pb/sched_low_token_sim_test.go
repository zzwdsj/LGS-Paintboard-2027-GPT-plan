package pb

import (
	"fmt"
	"image/png"
	"math/rand"
	"os"
	"testing"
)

func simulationLogo(t *testing.T, side int) *Target {
	t.Helper()
	f, err := os.Open("../../assets/logo-white.png")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	const pad = 4
	w := side + 2*pad
	logo := make([]bool, w*w)
	for y := 1; y < side-1; y++ {
		for x := 1; x < side-1; x++ {
			_, _, _, a := img.At(b.Min.X+(x-1)*b.Dx()/(side-2), b.Min.Y+(y-1)*b.Dy()/(side-2)).RGBA()
			logo[(y+pad)*w+x+pad] = a >= 0x8000
		}
	}
	black := RGBA(0, 0, 0)
	fore := func(x, y int) (uint32, bool) {
		i := y*w + x
		if logo[i] {
			return canvasWhite, true
		}
		if x > 0 && y > 0 && x < w-1 && y < w-1 {
			for dy := -1; dy <= 1; dy++ {
				for dx := -1; dx <= 1; dx++ {
					if logo[i+dy*w+dx] {
						return black, true
					}
				}
			}
		}
		return 0, false
	}
	return BuildLayeredTarget(w, w, fore, func(x, y int) (uint32, bool) {
		_, fg := fore(x, y)
		return black, !fg && x >= pad && y >= pad && x < pad+side && y < pad+side
	})
}

type simChange struct {
	idx uint32
	c   uint32
	at  int
}

type schedulerSimResult struct {
	fg90, fg99, all90, all99, all100, bg99, post99     int
	badArea, bgArea, paints, travel, sameColor, shifts int
	postFG, postBG                                     int
}

func runSchedulerSim(t *testing.T, n int, tgt *Target, mode string, seed int64) schedulerSimResult {
	t.Helper()
	const (
		sec     = uint64(1_000_000)
		horizon = 2400
	)
	b := NewBoard(tgt.W, tgt.H)
	colors := make([]uint32, tgt.W*tgt.H)
	for i := range colors {
		colors[i] = canvasWhite
		b.applyObs(uint32(i), canvasWhite, 1)
	}
	churn := mode == "churn" || mode == "churn-fast"
	fast := mode == "fast-hot" || mode == "fast-scatter" || mode == "fast-mixed"

	slots := n
	if mode == "outage" || mode == "warm-outage" || churn {
		slots += n / 3
	}
	tokens := make([]*Token, slots)
	for i := range tokens {
		tokens[i] = &Token{Slot: uint16(i), Bound: i < n}
	}
	baseCooldown := 10 * sec
	if mode == "churn-fast" {
		baseCooldown = 5 * sec
	}
	e := NewEngine(tgt, b, tokens, &Rules{W: tgt.W, H: tgt.H, C0Us: baseCooldown, KUs: sec})
	fg := tgt.ForegroundCount()
	result := schedulerSimResult{fg90: -1, fg99: -1, all90: -1, all99: -1, all100: -1, bg99: -1, post99: -1}
	// The public feed replays old writes at their original tick. Sonar reveals
	// only a Manhattan-radius-2 window around a successful local stroke.
	delay := 600
	if mode == "churn-fast" || fast {
		delay = 45
	}
	if mode == "fast-scatter" {
		delay = 10
	}
	if mode == "fast-mixed" {
		delay = 60
	}
	e.Rules.PublicDelayMs = uint64(delay) * 1000
	public := make([][]simChange, horizon+delay+2)
	offsets := DiamondOffsets(2)
	rng := rand.New(rand.NewSource(seed))
	badColor := RGBA(180, 20, 20)
	offAt, onAt := 180, 540
	if mode == "warm-outage" {
		offAt, onAt = 820, 1300
	}
	for s := 1; s <= horizon; s++ {
		if churn && s >= 180 && s <= 980 && (s-180)%80 == 0 {
			round := (s - 180) / 80
			start := (round / 2) * (n / 5) % n
			for i, tk := range tokens {
				tk.Bound = i < n
			}
			if round%2 == 0 {
				for i := 0; i < slots-n; i++ {
					tokens[(start+i)%n].Bound = false
					tokens[n+i].Bound = true
				}
			}
		}
		if (mode == "outage" || mode == "warm-outage") && (s == offAt || s == onAt) {
			// Replace the lowest-index owners with already available spare
			// slots. Keep the real budget at n; roles must follow the brushes.
			for i := 0; i < slots-n; i++ {
				tokens[i].Bound = s == onAt
				tokens[n+i].Bound = s == offAt
			}
		}
		for _, c := range public[s] {
			b.applyObs(c.idx, c.c, uint64(c.at+1))
		}
		// Deterministic overwrites from an external source. Replay the same
		// positions and timestamps in both baseline and patched runs.
		normalPressure := (mode == "scatter" || mode == "hotspot" || churn) && s >= 540 && s <= 1140
		outagePressure := mode == "warm-outage" && s >= 840 && s <= 1080
		if (normalPressure || outagePressure || fast && s >= 840 && s <= 1140) && s%5 == 0 {
			for i := 0; i < 4; i++ {
				p := rng.Intn(fg)
				if mode == "hotspot" || mode == "warm-outage" || mode == "churn" || mode == "fast-hot" || mode == "fast-mixed" {
					for j := 0; j < 8; j++ {
						idx := int(tgt.Idx[p])
						if mode == "fast-mixed" && s >= 990 {
							if idx%tgt.W >= tgt.W/2 && idx/tgt.W >= tgt.H/2 {
								break
							}
						} else if idx%tgt.W < tgt.W/2 && idx/tgt.W < tgt.H/2 {
							break
						}
						p = rng.Intn(fg)
					}
				}
				idx := tgt.Idx[p]
				colors[idx] = badColor
				public[s+delay] = append(public[s+delay], simChange{idx, badColor, s})
			}
			if mode == "fast-mixed" {
				for i := 0; i < 4; i++ {
					idx := tgt.Idx[fg+rng.Intn(tgt.Len()-fg)]
					colors[idx] = badColor
					public[s+delay] = append(public[s+delay], simChange{idx, badColor, s})
				}
			}
		}
		now := uint64(s) * sec
		oldFG := e.fgTokens
		out := e.stepAt(now, int64(now)*1000)
		if oldFG != e.fgTokens {
			result.shifts++
		}
		for _, p := range out {
			tk := tokens[p.Slot]
			if tk.HasBrush {
				d := manhattan(tk.BrushIdx, p.Idx, tgt.W)
				if now < tk.BrushT+e.Rules.C0Us+uint64(d)*e.Rules.KUs {
					t.Fatalf("slot %d sent before its cooldown at %ds", p.Slot, s)
				}
				result.travel += d
			}
			result.paints++
			if colors[p.Idx] == p.Color {
				result.sameColor++
			}
			e.OnResult(tk, p.Idx, StatusOK, 0, now)
			tk.HasBrush, tk.BrushIdx, tk.BrushT = true, p.Idx, now
			colors[p.Idx] = p.Color
			b.applyObs(p.Idx, p.Color, uint64(s+1))
			public[s+delay] = append(public[s+delay], simChange{p.Idx, p.Color, s})
		}
		for _, p := range out {
			x, y := int(p.Idx)%tgt.W, int(p.Idx)/tgt.W
			z := make([]uint32, len(offsets))
			for i, d := range offsets {
				yy, xx := y+d[0], x+d[1]
				if xx >= 0 && xx < tgt.W && yy >= 0 && yy < tgt.H {
					z[i] = colors[yy*tgt.W+xx]
				}
			}
			msg := &Tick{TickNo: uint64(s + 1), R: 2, Sonars: []Sonar{{Center: p.Idx, Colors: z}}}
			e.ObserveSonar(msg)
			b.ApplySonar(msg)
		}
		fgBad, allBad := 0, 0
		for i, idx := range tgt.Idx {
			if colors[idx] != tgt.Colors[i] {
				allBad++
				if i < fg {
					fgBad++
				}
			}
		}
		if result.fg90 < 0 && fgBad*10 <= fg {
			result.fg90 = s
		}
		if result.fg99 < 0 && fgBad*100 <= fg {
			result.fg99 = s
		}
		if result.all90 < 0 && allBad*10 <= tgt.Len() {
			result.all90 = s
		}
		if result.all99 < 0 && allBad*100 <= tgt.Len() {
			result.all99 = s
		}
		if result.all100 < 0 && allBad == 0 {
			result.all100 = s
		}
		if result.bg99 < 0 && (allBad-fgBad)*100 <= tgt.Len()-fg {
			result.bg99 = s
		}
		if s >= 1141 && result.post99 < 0 && allBad*100 <= tgt.Len() {
			result.post99 = s - 1140
		}
		if s >= 540 {
			result.badArea += fgBad
		}
		result.bgArea += allBad - fgBad
		if s >= 840 {
			result.postFG += fgBad
			result.postBG += allBad - fgBad
		}
		if (mode == "quiet" || mode == "outage") && allBad == 0 {
			break
		}
	}
	return result
}

func TestLowTokenSchedulerSimulation(t *testing.T) {
	if os.Getenv("PAINTBOARD_SIM") != "1" {
		t.Skip("set PAINTBOARD_SIM=1 to run")
	}
	for _, n := range []int{50, 75, 100} {
		tgt := simulationLogo(t, SideForTokens(n))
		for _, mode := range []string{"quiet", "scatter", "hotspot", "outage", "warm-outage", "churn", "churn-fast", "fast-hot", "fast-scatter", "fast-mixed"} {
			for _, seed := range []int64{2027, 15651, 6125, 75032, 97343, 65063} {
				if (mode == "quiet" || mode == "outage") && seed != 2027 {
					continue
				}
				t.Run(fmt.Sprintf("%d/%s/%d", n, mode, seed), func(t *testing.T) {
					t.Parallel()
					r := runSchedulerSim(t, n, tgt, mode, seed)
					t.Logf("SIM n=%d mode=%s seed=%d fg90=%d fg99=%d all90=%d all99=%d all100=%d bg99=%d post99=%d badArea=%d bgArea=%d paints=%d travel=%d sameColor=%d shifts=%d postFG=%d postBG=%d",
						n, mode, seed, r.fg90, r.fg99, r.all90, r.all99, r.all100, r.bg99, r.post99, r.badArea, r.bgArea, r.paints, r.travel, r.sameColor, r.shifts, r.postFG, r.postBG)
				})
			}
		}
	}
}
