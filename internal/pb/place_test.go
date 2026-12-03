package pb

import "testing"

func TestSnapshotHeatIgnoresOwnPalette(t *testing.T) {
	const w, h = 4, 4
	white := RGBA(255, 255, 255)
	red := RGBA(255, 0, 0)
	b := NewBoard(w, h)
	b.SetIgnoreColors([]uint32{white})
	colors := make([]uint32, w*h)
	colors[0] = red
	colors[1] = white
	b.ApplySnapshot(&Snapshot{W: w, H: h, Version: 1, Colors: colors})
	if heat, _, _ := b.RegionScore(0, 0, 2, 2); heat != 1 {
		t.Fatalf("heat = %d, want 1 (only the foreign colour counts)", heat)
	}
}

func TestBestPlacementPrefersQuietArea(t *testing.T) {
	const w, h = 40, 40
	b := NewBoard(w, h)
	// Make the top-left tile hot with foreign changes.
	colors := make([]uint32, w*h)
	for y := 0; y < heatTile; y++ {
		for x := 0; x < heatTile; x++ {
			colors[y*w+x] = RGBA(1, 2, 3)
		}
	}
	b.ApplySnapshot(&Snapshot{W: w, H: h, Version: 1, Colors: colors})
	p := BestPlacement(b, PlacementOptions{
		BoardW: w, BoardH: h, ImgW: 10, ImgH: 10,
		Step: 10, Margin: 0, CurrentX: 0, CurrentY: 0,
	})
	if p.X < 20 || p.Y < 20 {
		t.Fatalf("picked hot area (%d,%d)", p.X, p.Y)
	}
	if heat, _, _ := b.RegionScore(p.X, p.Y, 10, 10); heat != 0 {
		t.Fatalf("picked placement has heat %d", heat)
	}
}

func TestEngineSetTargetRestartsForeground(t *testing.T) {
	const w, h = 4, 4
	fg, bg := RGBA(1, 2, 3), RGBA(4, 5, 6)
	// The two layers are disjoint, as in a real logo: the foreground is the
	// left half, the background fills the rest.
	fgKeep := func(x, y int) (uint32, bool) { return fg, x < w/2 }
	bgKeep := func(x, y int) (uint32, bool) { return bg, x >= w/2 }
	tgt := BuildLayeredTarget(w, h, fgKeep, bgKeep)
	if tgt.PhaseEnd != w*h/2 || tgt.Len() != w*h {
		t.Fatalf("phaseEnd=%d len=%d", tgt.PhaseEnd, tgt.Len())
	}
	b := NewBoard(w, h)
	for i := uint32(0); i < w*h; i++ {
		b.applyObs(i, bg, 100)
	}
	eng := NewEngine(tgt, b, []*Token{{Slot: 0, Bound: true}}, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	if eng.Phase() != 0 {
		t.Fatalf("phase = %d, want 0", eng.Phase())
	}
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], fg, 200)
	}
	if eng.Phase() != 1 {
		t.Fatalf("phase = %d, want 1 after the logo is painted", eng.Phase())
	}
	// A new target whose logo colour no longer matches the canvas sends the
	// engine back to the foreground layer.
	newFg := RGBA(7, 8, 9)
	fresh := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return newFg, x < w/2 }, bgKeep,
	)
	eng.SetTarget(fresh)
	if eng.Phase() != 0 {
		t.Fatalf("phase = %d, want 0 after SetTarget", eng.Phase())
	}
}

func TestObserveSonarCountsOverwrites(t *testing.T) {
	const w, h = 4, 4
	white := RGBA(255, 255, 255)
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) { return white, true })
	b := NewBoard(w, h)
	// Pixel 5 was painted by us and is believed correct.
	b.applyObs(5, white, 100)
	eng := NewEngine(tgt, b, []*Token{{Slot: 0, Bound: true}}, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	// Only pixels we actually painted count as "our work" in the survey; mark
	// pixel 5 as painted so the overwrite is attributed to us.
	eng.attempted[tgt.Pos[5]] = true
	tick := &Tick{R: 0, TickNo: 101, Sonars: []Sonar{{Center: 5, Colors: []uint32{RGBA(9, 9, 9)}}}}
	eng.ObserveSonar(tick)
	if _, bad, ok := b.RegionScore(0, 0, w, h); bad != 1 || ok != 0 {
		t.Fatalf("bad=%d ok=%d, want 1/0", bad, ok)
	}
	// A sonar that still shows our colour is a confirmation.
	tick = &Tick{R: 0, TickNo: 102, Sonars: []Sonar{{Center: 5, Colors: []uint32{white}}}}
	eng.ObserveSonar(tick)
	if _, bad, ok := b.RegionScore(0, 0, w, h); bad != 1 || ok != 1 {
		t.Fatalf("bad=%d ok=%d, want 1/1", bad, ok)
	}
}

func TestForegroundBounds(t *testing.T) {
	const w, h = 10, 10
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) { return 1, x >= 2 && x < 5 && y >= 3 && y < 7 })
	x0, y0, x1, y1, ok := tgt.ForegroundBounds()
	if !ok || x0 != 2 || y0 != 3 || x1 != 5 || y1 != 7 {
		t.Fatalf("bounds = %d,%d,%d,%d ok=%v", x0, y0, x1, y1, ok)
	}
}

func TestBestPlacementStaysNearWithMaxDist(t *testing.T) {
	const w, h = 60, 60
	b := NewBoard(w, h)
	p := BestPlacement(b, PlacementOptions{
		BoardW: w, BoardH: h, ImgW: 10, ImgH: 10,
		Step: 10, Margin: 0, CurrentX: 10, CurrentY: 10,
		AvoidCurrent: true, MaxDist: 20, PrefNear: true,
	})
	dist := absInt(p.X-10) + absInt(p.Y-10)
	if dist == 0 || dist > 20 {
		t.Fatalf("placement (%d,%d) is %d px away, want 1..20", p.X, p.Y, dist)
	}
}

func TestRulesRegimeAndCapacity(t *testing.T) {
	test := &Rules{W: 1000, H: 600, C0Us: 1_000_000, KUs: 100_000, PublicDelayMs: 60_000}
	if test.Strict() {
		t.Fatal("test server classified as strict")
	}
	if got := test.PixelsPerToken(85); got != 85 {
		t.Fatalf("test capacity = %d, want 85", got)
	}
	official := &Rules{W: 1000, H: 600, C0Us: 10_000_000, KUs: 1_000_000, PublicDelayMs: 600_000}
	if !official.Strict() {
		t.Fatal("official server not classified as strict")
	}
	if got := official.PixelsPerToken(85); got != 9 {
		t.Fatalf("official capacity = %d, want 9", got)
	}
}

func TestPickScaleMatchesTokenCount(t *testing.T) {
	const base = 9002 // foreground pixels of the logo at scale 1
	cases := []struct {
		tokens int
		want   int
	}{
		{50, 1},  // far too few tokens for a bigger logo
		{106, 1}, // exactly the current setup
		{300, 2}, // twice the pixels hold twice the tokens
		{1200, 3},
		{2500, 4}, // capped by maxScale
	}
	for _, c := range cases {
		got := pickScale(base, float64(c.tokens*85), 4)
		if got != c.want {
			t.Errorf("%d tokens: scale = %d, want %d", c.tokens, got, c.want)
		}
	}
}
