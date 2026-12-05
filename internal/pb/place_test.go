package pb

import (
	"math"
	"testing"
	"time"
)

func TestSnapshotHeatIgnoresOwnPalette(t *testing.T) {
	const w, h = 4, 4
	white := RGBA(255, 255, 255)
	red := RGBA(255, 0, 0)
	b := NewBoard(w, h)
	b.SetIgnoreColors([]uint32{white})
	// The first snapshot only establishes the baseline; a later change is what
	// counts as activity.
	base := make([]uint32, w*h)
	for i := range base {
		base[i] = white
	}
	b.ApplySnapshot(&Snapshot{W: w, H: h, Version: 1, Colors: base})
	colors := make([]uint32, w*h)
	copy(colors, base)
	colors[0] = red
	colors[1] = white
	b.ApplySnapshot(&Snapshot{W: w, H: h, Version: 2, Colors: colors})
	if heat, _, _ := b.RegionScore(0, 0, 2, 2); heat != 1 {
		t.Fatalf("heat = %d, want 1 (only the foreign colour counts)", heat)
	}
}

func TestBestPlacementPrefersQuietArea(t *testing.T) {
	const w, h = 40, 40
	b := NewBoard(w, h)
	// Make the top-left tile hot with foreign changes.
	// The first snapshot is the baseline, so the hot tile has to show up as a
	// later change.
	colors := make([]uint32, w*h)
	for i := range colors {
		colors[i] = RGBA(255, 255, 255)
	}
	b.ApplySnapshot(&Snapshot{W: w, H: h, Version: 1, Colors: colors})
	for y := 0; y < heatTile; y++ {
		for x := 0; x < heatTile; x++ {
			colors[y*w+x] = RGBA(1, 2, 3)
		}
	}
	b.ApplySnapshot(&Snapshot{W: w, H: h, Version: 2, Colors: colors})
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
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fg, true },
		func(x, y int) (uint32, bool) { return bg, true },
	)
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
		func(x, y int) (uint32, bool) { return newFg, true },
		func(x, y int) (uint32, bool) { return bg, true },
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

func TestPlacementWidensSearchPastMaxDist(t *testing.T) {
	const w, h = 120, 120
	b := NewBoard(w, h)
	// The picture is larger than the allowed radius, so the bounded search
	// cannot clear the current rectangle. The placement must widen the search
	// rather than return an overlapping spot in the crowded area.
	p := BestPlacement(b, PlacementOptions{
		BoardW: w, BoardH: h, ImgW: 50, ImgH: 50,
		Step: 10, Margin: 0, CurrentX: 10, CurrentY: 10,
		AvoidCurrent: true, MaxDist: 20, PrefNear: true,
	})
	if rectOverlap(p.X, p.Y, 50, 50, 10, 10) {
		t.Fatalf("placement (%d,%d) overlaps the current picture at (10,10)", p.X, p.Y)
	}
}

func TestOccupancyOutsideCountsSamePaletteArt(t *testing.T) {
	const w, h = 120, 120
	black := RGBA(0, 0, 0)
	b := NewBoard(w, h)
	b.SetIgnoreColors([]uint32{black})
	for y := 0; y < 60; y++ {
		for x := 0; x < 60; x++ {
			b.applyObs(uint32(y*w+x), black, 1)
		}
	}
	blockSum := func(occ []uint32) int {
		total := 0
		for ty := 0; ty < 60; ty += heatTile {
			for tx := 0; tx < 60; tx += heatTile {
				total += int(occ[(ty/heatTile)*b.heatW+tx/heatTile])
			}
		}
		return total
	}
	// The block at the top-left sits inside our own rectangle: it is our picture.
	if n := blockSum(b.OccupancyOutside(0, 0, 60, 60)); n != 0 {
		t.Fatalf("own palette inside the rectangle counted as %d occupied pixels", n)
	}
	// The same colours outside it belong to another player: a full 60x60 block.
	if n := blockSum(b.OccupancyOutside(60, 0, 60, 60)); n != 3600 {
		t.Fatalf("same-palette foreign occupancy = %d, want 3600", n)
	}
	if occ := b.Occupancy()[0]; occ != 0 {
		t.Fatalf("global occupancy = %d, want the palette ignored", occ)
	}
}

func TestBestQuietPlacementAvoidsSamePaletteArt(t *testing.T) {
	const w, h = 120, 120
	black := RGBA(0, 0, 0)
	b := NewBoard(w, h)
	b.SetIgnoreColors([]uint32{black})
	for y := 0; y < 60; y++ {
		for x := 0; x < 60; x++ {
			b.applyObs(uint32(y*w+x), black, 1)
		}
	}
	tgt := BuildTarget(16, 16, func(x, y int) (uint32, bool) {
		return black, x >= 2 && x < 14 && y >= 2 && y < 14
	})
	key := BuildKeyWeights(tgt)
	if key == nil {
		t.Fatal("no key weights for a filled target")
	}
	p := BestQuietPlacement(b, PlacementOptions{
		BoardW: w, BoardH: h, ImgW: 12, ImgH: 12,
		Step: 8, Margin: 0,
	}, key)
	if p.X < 60 && p.Y < 60 {
		t.Fatalf("placement (%d,%d) sits on same-coloured foreign art", p.X, p.Y)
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

func TestSideForTokensSteps(t *testing.T) {
	cases := []struct {
		tokens int
		want   int
	}{
		{0, 56},
		{59, 56},
		{60, 64},
		{239, 80},
		{5336, 200},
		{99999, 200},
	}
	for _, c := range cases {
		if got := SideForTokens(c.tokens); got != c.want {
			t.Errorf("%d tokens: side = %d, want %d", c.tokens, got, c.want)
		}
	}
	if top := sizeSteps[len(sizeSteps)-1]; top.Side != 200 {
		t.Fatalf("largest size tier is %d px, want 200", top.Side)
	}
}

func TestBestQuietPlacementKeepsKeyAreaClear(t *testing.T) {
	const w, h = 120, 120
	b := NewBoard(w, h)
	b.SetIgnoreColors([]uint32{RGBA(255, 255, 255)})
	red := RGBA(255, 0, 0)
	for y := 0; y < h; y++ {
		for x := 0; x < w/2; x++ {
			b.applyObs(uint32(y*w+x), red, 1)
		}
	}
	tgt := BuildTarget(20, 20, func(x, y int) (uint32, bool) {
		return RGBA(255, 255, 255), x >= 2 && x < 18 && y >= 2 && y < 18
	})
	key := BuildKeyWeights(tgt)
	if key == nil {
		t.Fatal("no key weights for a filled target")
	}
	p := BestQuietPlacement(b, PlacementOptions{
		BoardW: w, BoardH: h, ImgW: 16, ImgH: 16,
		Step: 8, Margin: 0,
	}, key)
	if p.X < w/2 {
		t.Fatalf("placement (%d,%d) stays in the occupied half", p.X, p.Y)
	}
	occ := b.Occupancy()
	total, tiles := 0, 0
	for ty := p.Y / heatTile; ty <= (p.Y+15)/heatTile; ty++ {
		for tx := p.X / heatTile; tx <= (p.X+15)/heatTile; tx++ {
			total += int(occ[ty*b.heatW+tx])
			tiles++
		}
	}
	if share := float64(total) / float64(tiles*heatTile*heatTile); share > 0.2 {
		t.Fatalf("placement occupancy = %.2f, want mostly free", share)
	}
}

// The lesson that motivated the rewrite: a crowded but stable area is a better
// spot than an empty area that other players keep repainting.
func TestBestQuietPlacementPrefersOccupiedButQuiet(t *testing.T) {
	const w, h = 160, 160
	red := RGBA(255, 0, 0)
	blue := RGBA(0, 0, 255)
	b := NewBoard(w, h)
	b.SetIgnoreColors([]uint32{RGBA(255, 255, 255)})
	// Left half: covered by a foreign picture that never changes.
	for y := 0; y < h; y++ {
		for x := 0; x < w/2; x++ {
			b.applyObs(uint32(y*w+x), red, 1)
		}
	}
	// Right half: looks empty but is repainted constantly.
	for n := 0; n < 40; n++ {
		for y := 0; y < h; y++ {
			for x := w / 2; x < w; x++ {
				b.bumpHeat(uint32(y*w+x), blue)
			}
		}
	}
	tgt := BuildTarget(20, 20, func(x, y int) (uint32, bool) {
		return RGBA(255, 255, 255), x >= 2 && x < 18 && y >= 2 && y < 18
	})
	key := BuildKeyWeights(tgt)
	if key == nil {
		t.Fatal("no key weights for a filled target")
	}
	p := BestQuietPlacement(b, PlacementOptions{
		BoardW: w, BoardH: h, ImgW: 16, ImgH: 16,
		Step: 8, Margin: 0,
	}, key)
	if p.X >= w/2 {
		t.Fatalf("placement (%d,%d) picked the empty but repainted half", p.X, p.Y)
	}
}

func TestBuildKeyWeightsPrefersEdges(t *testing.T) {
	tgt := BuildTarget(40, 40, func(x, y int) (uint32, bool) { return 1, true })
	kw := BuildKeyWeights(tgt)
	if kw == nil {
		t.Fatal("no key weights")
	}
	corner := kw.W[0]
	center := kw.W[(kw.Rows/2)*kw.Cols+kw.Cols/2]
	if corner <= center {
		t.Fatalf("corner weight %.2f <= center weight %.2f", corner, center)
	}
}

func TestMaybeResizeFollowsTokenLadder(t *testing.T) {
	const w, h = 1000, 600
	mk := func() *Target {
		tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) {
			return RGBA(255, 255, 255), x < 10 && y < 10
		})
		tgt.SrcW, tgt.SrcH, tgt.BasePx = 100, 100, 100
		return tgt
	}
	var rebuilt float64
	bot := New(Config{
		Target: mk(), Scale: 3, MaxScale: 4, PxPerToken: 85, AutoSize: true,
		Rebuild: func(scale float64, x, y, maxFootprint int) (*Target, error) {
			rebuilt = scale
			return mk(), nil
		},
	})
	bot.toks = []*Token{{}, {}, {}, {}}
	bot.eng = NewEngine(bot.tgt, bot.board, bot.toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	bot.lastToken = time.Now().Add(-time.Hour)
	bot.nextResize = time.Now().Add(-time.Second)
	bot.maybeResize()
	// Four tokens map to the 56 px step; the badge uses 92% of it, which is
	// 0.52 of the 100 px source.
	if math.Abs(rebuilt-0.52) > 0.011 {
		t.Fatalf("resized to %.2f, want 0.52 for four tokens", rebuilt)
	}
}

func TestForceRelocateLeavesCurrentSpot(t *testing.T) {
	const w, h = 200, 200
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) {
		return RGBA(255, 255, 255), x < 10 && y < 10
	})
	var gotX, gotY int
	rebuilds := 0
	bot := New(Config{
		Target: tgt, Scale: 1, MaxScale: 4, PxPerToken: 85,
		MoveStep: 20, MoveMargin: 8,
		Rebuild: func(scale float64, x, y, maxFootprint int) (*Target, error) {
			rebuilds++
			gotX, gotY = x, y
			return tgt, nil
		},
	})
	x0, y0, _, _, ok := tgt.ForegroundBounds()
	if !ok {
		t.Fatal("target has no foreground")
	}
	if !bot.ForceRelocate() {
		t.Fatal("force relocate should rebuild the picture")
	}
	if rebuilds != 1 {
		t.Fatalf("rebuilds = %d, want 1", rebuilds)
	}
	if gotX == x0 && gotY == y0 {
		t.Fatalf("force relocate kept the current spot (%d,%d)", gotX, gotY)
	}
}

func TestForceResizeIgnoresThrottleAndBudget(t *testing.T) {
	const w, h = 200, 200
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) {
		return RGBA(255, 255, 255), x < 10 && y < 10
	})
	tgt.SrcW, tgt.SrcH, tgt.BasePx = 100, 100, 100
	rebuilt := -1.0
	bot := New(Config{
		Target: tgt, Scale: 1, MaxScale: 4, PxPerToken: 85, AutoSize: true,
		Rebuild: func(scale float64, x, y, maxFootprint int) (*Target, error) {
			rebuilt = scale
			return tgt, nil
		},
	})
	bot.toks = []*Token{{}, {}, {}, {}}
	// The automatic path would refuse right now: it just resized and already
	// spent the whole budget.
	bot.lastResize = time.Now()
	bot.resizes = maxResizes
	if !bot.ForceResize() {
		t.Fatal("force resize should rebuild the picture")
	}
	// Four tokens map to the 56 px step on the 100 px source; the badge takes
	// 92% of the step, which is 0.52.
	if math.Abs(rebuilt-0.52) > 0.02 {
		t.Fatalf("rebuilt at scale %.2f, want 0.52", rebuilt)
	}
	if math.Abs(bot.scale-rebuilt) > 1e-9 {
		t.Fatalf("bot scale = %.2f, rebuilt at %.2f", bot.scale, rebuilt)
	}
}

func TestRelocateOnlyWhenTerrainCannotContinue(t *testing.T) {
	const w, h = 200, 200
	white := RGBA(255, 255, 255)
	red := RGBA(255, 0, 0)
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) {
		return white, x < 10 && y < 10
	})
	setup := func(crowded bool, longLose int) (*Bot, *int) {
		moves := 0
		bot := New(Config{
			Target: tgt, Scale: 1, MaxScale: 4, PxPerToken: 85,
			MoveEvery: time.Millisecond, MoveStep: 20, MoveMargin: 8,
			Rebuild: func(scale float64, x, y, maxFootprint int) (*Target, error) {
				moves++
				return tgt, nil
			},
		})
		bot.toks = []*Token{{}, {}, {}, {}}
		bot.eng = NewEngine(tgt, bot.board, bot.toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
		// Regions are only laid out for layered targets; a plain target keeps
		// whole chunks. Lay them out here so the relocation gate sees real work
		// regions, as it does in production.
		bot.eng.layoutWork(len(bot.toks))
		bot.initialPos = false
		// longLose < 0 marks every work region as a long fight; a smaller count
		// marks only that many, to model a single hotspot.
		if longLose != 0 {
			n := longLose
			if n < 0 || n > len(bot.eng.workN) {
				n = len(bot.eng.workN)
			}
			for r := 0; r < n; r++ {
				bot.eng.workLoseSince[r] = time.Now().Add(-relocateLoseFor - time.Minute).UnixNano()
				bot.eng.workLoseAt[r] = time.Now().UnixNano()
			}
		}
		if crowded {
			for y := 0; y < 40; y++ {
				for x := 0; x < 40; x++ {
					bot.board.applyObs(uint32(y*w+x), red, 1)
				}
			}
			// Sustained sonar evidence that our pixels in the first tile keep
			// being painted over.
			bot.board.liveBad[0] = moveMinSamples
		}
		return bot, &moves
	}
	t.Run("starved terrain moves", func(t *testing.T) {
		bot, moves := setup(true, -1)
		bot.maybeRelocate(false)
		time.Sleep(2 * time.Millisecond)
		bot.maybeRelocate(false)
		if *moves != 1 {
			t.Fatalf("moves = %d, want 1 when the terrain cannot hold the picture", *moves)
		}
	})
	t.Run("quiet terrain stays", func(t *testing.T) {
		bot, moves := setup(false, 0)
		bot.maybeRelocate(false)
		time.Sleep(2 * time.Millisecond)
		bot.maybeRelocate(false)
		if *moves != 0 {
			t.Fatalf("moves = %d, want 0 while the terrain can still hold the picture", *moves)
		}
	})
	t.Run("one hotspot stays", func(t *testing.T) {
		// A busy spot alone must not abandon the rest of the picture: the aid
		// crew repairs it in place.
		bot, moves := setup(true, 1)
		bot.maybeRelocate(false)
		time.Sleep(2 * time.Millisecond)
		bot.maybeRelocate(false)
		if *moves != 0 {
			t.Fatalf("moves = %d, want 0 while only a few regions are losing", *moves)
		}
	})
}

func TestRelocateLeavesHotSpotDespiteProgress(t *testing.T) {
	const w, h = 200, 200
	white := RGBA(255, 255, 255)
	red := RGBA(255, 0, 0)
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) {
		return white, x < 10 && y < 10
	})
	moves := 0
	bot := New(Config{
		Target: tgt, Scale: 1, MaxScale: 4, PxPerToken: 85,
		MoveEvery: time.Millisecond, MoveStep: 20, MoveMargin: 8,
		Rebuild: func(scale float64, x, y, maxFootprint int) (*Target, error) {
			moves++
			return tgt, nil
		},
	})
	bot.toks = []*Token{{}, {}, {}, {}}
	bot.eng = NewEngine(tgt, bot.board, bot.toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	// Plain targets get whole chunks; lay out the work regions the relocation
	// gate reads, as a layered production target would.
	bot.eng.layoutWork(len(bot.toks))
	bot.initialPos = false
	// The canvas already matches the target, so the picture is "complete" and
	// would normally stay put.
	colors := make([]uint32, w*h)
	for i := range colors {
		colors[i] = white
	}
	bot.board.ApplySnapshot(&Snapshot{W: w, H: h, Version: 1, Colors: colors})
	// But the current spot keeps being repainted by somebody else, and most
	// regions have been losing for a while, so staying would only feed the
	// hotspot.
	for i := 0; i < 200; i++ {
		for y := 0; y < 10; y++ {
			for x := 0; x < 10; x++ {
				bot.board.bumpHeat(uint32(y*w+x), red)
			}
		}
	}
	since := time.Now().Add(-relocateLoseFor - time.Minute).UnixNano()
	for r := range bot.eng.workN {
		bot.eng.workLoseSince[r] = since
		bot.eng.workLoseAt[r] = time.Now().UnixNano()
	}
	bot.maybeRelocate(false)
	if moves != 1 {
		t.Fatalf("moves = %d, want 1 when the completed picture sits on a hotspot", moves)
	}
}

func TestInitialPlacementSizesToTerrain(t *testing.T) {
	const w, h = 200, 200
	white := RGBA(255, 255, 255)
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) {
		return white, x < 10 && y < 10
	})
	tgt.SrcW, tgt.SrcH, tgt.BasePx = 100, 100, 100
	colors := make([]uint32, w*h)
	for i := range colors {
		colors[i] = white
	}
	rebuilt := -1.0
	bot := New(Config{
		Target: tgt, Scale: 1, MaxScale: 4, PxPerToken: 85, AutoSize: true,
		MoveEvery: time.Hour, MoveStep: 20, MoveMargin: 8,
		Rebuild: func(scale float64, x, y, maxFootprint int) (*Target, error) {
			rebuilt = scale
			return tgt, nil
		},
	})
	bot.toks = []*Token{{}, {}, {}, {}}
	bot.eng = NewEngine(tgt, bot.board, bot.toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	bot.board.ApplySnapshot(&Snapshot{W: w, H: h, Version: 1, Colors: colors})
	bot.maybeRelocate(true)
	// Four tokens map to the 56 px step, i.e. 0.52 of the 100 px source once the
	// badge keeps room for the caption ring.
	if math.Abs(rebuilt-0.52) > 0.011 {
		t.Fatalf("initial scale = %.2f, want 0.52", rebuilt)
	}
	if bot.sizePending {
		t.Fatal("initial placement should settle sizing")
	}
}

func TestInitialPlacementResumesSavedSpot(t *testing.T) {
	const w, h = 200, 200
	white := RGBA(255, 255, 255)
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) {
		return white, x < 10 && y < 10
	})
	tgt.SrcW, tgt.SrcH = 50, 50
	colors := make([]uint32, w*h)
	for i := range colors {
		colors[i] = white
	}
	gotX, gotY := -1, -1
	placedX, placedY := -1, -1
	placed := 0
	bot := New(Config{
		Target: tgt, Scale: 1, MaxScale: 4,
		MoveEvery: time.Hour, MoveStep: 20, MoveMargin: 8,
		Resume: true, ResumeX: 120, ResumeY: 80,
		Rebuild: func(scale float64, x, y, maxFootprint int) (*Target, error) {
			gotX, gotY = x, y
			next := *tgt
			next.OffX, next.OffY = x, y
			return &next, nil
		},
		OnPlacement: func(x, y int) {
			placed++
			placedX, placedY = x, y
		},
	})
	bot.toks = []*Token{{}}
	bot.eng = NewEngine(tgt, bot.board, bot.toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	bot.board.ApplySnapshot(&Snapshot{W: w, H: h, Version: 1, Colors: colors})
	bot.maybeRelocate(true)
	if gotX != 120 || gotY != 80 {
		t.Fatalf("rebuilt at (%d,%d), want the saved (120,80)", gotX, gotY)
	}
	if bot.initialPos || bot.sizePending {
		t.Fatalf("initialPos=%v sizePending=%v, want both false", bot.initialPos, bot.sizePending)
	}
	if placed != 1 || placedX != 120 || placedY != 80 {
		t.Fatalf("OnPlacement called %d times at (%d,%d), want once at (120,80)", placed, placedX, placedY)
	}
}

func TestMaybeResizeMovesBothWays(t *testing.T) {
	const w, h = 1000, 600
	// mkAt draws a square badge whose side follows the requested scale, so the
	// rebuild mock behaves like a real image target.
	mkAt := func(scale float64) *Target {
		side := int(math.Round(100 * scale))
		if side < 1 {
			side = 1
		}
		tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) {
			if x < side && y < side {
				return RGBA(255, 255, 255), true
			}
			return 0, false
		})
		tgt.SrcW, tgt.SrcH, tgt.BasePx = 100, 100, 100
		return tgt
	}
	// side is the current size step (the drawing side), -1 when unknown; done
	// counts the foreground pixels already painted.
	cases := []struct {
		name   string
		start  float64
		side   int
		tokens int
		done   int
		want   float64
		resize bool
	}{
		{"grow", 1, -1, 480, 0, 1.10, true},
		{"shrink", 3, 120, 60, 0, 0.59, true},
		{"deadband", 1.10, 120, 480, 0, 0, false},
		{"nearly done", 3, 120, 60, 60000, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tgt := mkAt(c.start)
			rebuilt := 0.0
			rebuild := func(scale float64, x, y, maxFootprint int) (*Target, error) {
				rebuilt = scale
				return mkAt(scale), nil
			}
			bot := New(Config{Target: tgt, Scale: c.start, MaxScale: 4, PxPerToken: 85, AutoSize: true, Rebuild: rebuild})
			bot.sizeTier = c.side
			bot.toks = make([]*Token, c.tokens)
			for i := range bot.toks {
				bot.toks[i] = &Token{}
			}
			for pos := 0; pos < c.done; pos++ {
				bot.board.applyObs(tgt.Idx[pos], tgt.Colors[pos], 100)
			}
			bot.eng = NewEngine(tgt, bot.board, bot.toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
			bot.lastToken = time.Now().Add(-time.Hour)
			bot.nextResize = time.Now().Add(-time.Second)
			bot.maybeResize()
			if !c.resize {
				if rebuilt != 0 {
					t.Fatalf("unexpected resize to %.2f", rebuilt)
				}
				return
			}
			if math.Abs(rebuilt-c.want) > 0.011 {
				t.Fatalf("resized to %.2f, want %.2f", rebuilt, c.want)
			}
			if math.Abs(bot.scale-c.want) > 0.011 {
				t.Fatalf("bot scale = %.2f, want %.2f", bot.scale, c.want)
			}
		})
	}
}
