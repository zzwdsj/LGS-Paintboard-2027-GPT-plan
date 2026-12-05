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
	// The block at the top-left sits inside our own rectangle: it is our picture.
	self := b.TerrainAt(0, 0, 60, 60, b.OccupancyOutside(0, 0, 60, 60))
	if self.Occupancy() != 0 {
		t.Fatalf("own palette inside the rectangle counted as occupancy: %.2f", self.Occupancy())
	}
	// The same colours outside it belong to another player.
	foreign := b.TerrainAt(0, 0, 60, 60, b.OccupancyOutside(60, 0, 60, 60))
	if foreign.Occupancy() < 0.99 {
		t.Fatalf("same-palette foreign occupancy = %.2f, want the block", foreign.Occupancy())
	}
	if occ := b.Occupancy()[0]; occ != 0 {
		t.Fatalf("global occupancy = %d, want the palette ignored", occ)
	}
}

func TestBestTerrainPlacementAvoidsSamePaletteArt(t *testing.T) {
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
	p := BestTerrainPlacement(b, PlacementOptions{
		BoardW: w, BoardH: h, ImgW: 12, ImgH: 12,
		Step: 8, Margin: 0,
	}, key, 400)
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

func TestPickScaleMatchesTokenCount(t *testing.T) {
	const (
		base = 9002 // logo pixels at scale 1, without the halo
		halo = 1530 // halo pixels at scale 1 (10532 total)
	)
	cases := []struct {
		tokens int
		want   float64
	}{
		{1, 0.1},   // clamped to the minimum scale
		{5, 0.15},  // fewer tokens than source pixels: shrink below 1
		{50, 0.61}, // far too few tokens for the full-size logo
		{106, 0.92},
		{300, 1.6},
		{1200, 3.28},
		{2500, 4}, // capped by maxScale
	}
	for _, c := range cases {
		got := pickScale(base, halo, float64(c.tokens*85), 4)
		if math.Abs(got-c.want) > 0.011 {
			t.Errorf("%d tokens: scale = %.2f, want %.2f", c.tokens, got, c.want)
		}
	}
	// The halo grows linearly, so counting it must size the picture below the
	// pure area estimate at the same capacity.
	if got, plain := pickScale(base, halo, 4250, 4), math.Sqrt(4250.0/base); got >= plain {
		t.Fatalf("halo-aware scale %.2f is not below the area-only %.2f", got, plain)
	}
}

func TestAffordableAreaPenalizesLargePictures(t *testing.T) {
	check := func(budget, want float64) {
		t.Helper()
		got := AffordableArea(budget)
		if math.Abs(got-want) > 1 {
			t.Fatalf("AffordableArea(%.0f) = %.0f, want %.0f", budget, got, want)
		}
		if fits := got * (1 + got/encroachAreaPx); math.Abs(fits-budget) > budget*1e-9 {
			t.Fatalf("affordable area %.0f covers %.0f px, want budget %.0f", got, fits, budget)
		}
	}
	// Small pictures barely notice the competition; at the reference area the
	// cost has already grown by 1.6x; a large pool is compressed to a third.
	check(1000, 916)
	check(encroachAreaPx, 6180)
	check(90000, 25414)

	// 1112 tokens would fill 94k foreground pixels at the raw rate, but the
	// contention-aware size stays around 1.6x instead of 3.1x.
	if s := pickScale(9002, 1530, AffordableArea(1112*85), 4); s < 1.3 || s > 2 {
		t.Fatalf("scale for 1112 tokens = %.2f, want a sub-linear size", s)
	}
	if got := AffordableArea(0); got != 0 {
		t.Fatalf("AffordableArea(0) = %f, want 0", got)
	}
}

func TestTerrainCapacityDropsInOccupiedArea(t *testing.T) {
	const w, h = 200, 200
	b := NewBoard(w, h)
	b.SetIgnoreColors([]uint32{RGBA(255, 255, 255)})
	red := RGBA(255, 0, 0)
	for y := 0; y < 60; y++ {
		for x := 0; x < 60; x++ {
			b.applyObs(uint32(y*w+x), red, 1)
		}
	}
	occ := b.Occupancy()
	busy := b.TerrainAt(0, 0, 40, 40, occ)
	quiet := b.TerrainAt(120, 120, 40, 40, occ)
	if busy.Occupancy() < 0.99 {
		t.Fatalf("busy occupancy = %.2f, want the foreign block", busy.Occupancy())
	}
	if quiet.Occupancy() != 0 {
		t.Fatalf("quiet occupancy = %.2f, want 0", quiet.Occupancy())
	}
	const area = 1000.0
	if got := quiet.Capacity(area); math.Abs(got-area) > 1e-9 {
		t.Fatalf("quiet capacity = %.1f, want %.1f", got, area)
	}
	if got := busy.Capacity(area); got >= quiet.Capacity(area) {
		t.Fatalf("busy capacity = %.1f, want well below quiet", got)
	}
}

func TestBestTerrainPlacementKeepsKeyAreaClear(t *testing.T) {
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
	p := BestTerrainPlacement(b, PlacementOptions{
		BoardW: w, BoardH: h, ImgW: 16, ImgH: 16,
		Step: 8, Margin: 0,
	}, key, 400)
	if p.X < w/2 {
		t.Fatalf("placement (%d,%d) stays in the occupied half", p.X, p.Y)
	}
	if occ := b.TerrainAt(p.X, p.Y, 16, 16, b.Occupancy()).Occupancy(); occ > 0.2 {
		t.Fatalf("placement occupancy = %.2f, want mostly free", occ)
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

func TestMaybeResizeRespectsCrowdedTerrain(t *testing.T) {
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
		Target: mk(), Scale: 3, MaxScale: 4, PxPerToken: 85,
		Rebuild: func(scale float64, x, y int) (*Target, error) {
			rebuilt = scale
			return mk(), nil
		},
	})
	bot.toks = []*Token{{}, {}, {}, {}}
	red := RGBA(255, 0, 0)
	for y := 0; y < 40; y++ {
		for x := 0; x < 40; x++ {
			bot.board.applyObs(uint32(y*w+x), red, 1)
		}
	}
	bot.eng = NewEngine(bot.tgt, bot.board, bot.toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	bot.lastToken = time.Now().Add(-time.Hour)
	bot.nextResize = time.Now().Add(-time.Second)
	bot.maybeResize()
	// Four tokens fit 329 px, but the occupied surroundings only sustain a
	// quarter of that, so the picture shrinks to sqrt(329/4/100) ≈ 0.91.
	if math.Abs(rebuilt-0.91) > 0.011 {
		t.Fatalf("resized to %.2f, want 0.91 on crowded terrain", rebuilt)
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
		Rebuild: func(scale float64, x, y int) (*Target, error) {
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
		Target: tgt, Scale: 1, MaxScale: 4, PxPerToken: 85,
		Rebuild: func(scale float64, x, y int) (*Target, error) {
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
	// Four tokens sustain 329 px on quiet terrain, so the 100 px base picture
	// grows to sqrt(3.29) ≈ 1.81.
	if math.Abs(rebuilt-1.81) > 0.02 {
		t.Fatalf("rebuilt at scale %.2f, want 1.81", rebuilt)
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
	setup := func(crowded bool) (*Bot, *int) {
		moves := 0
		bot := New(Config{
			Target: tgt, Scale: 1, MaxScale: 4, PxPerToken: 85,
			MoveEvery: time.Millisecond, MoveStep: 20, MoveMargin: 8,
			Rebuild: func(scale float64, x, y int) (*Target, error) {
				moves++
				return tgt, nil
			},
		})
		bot.toks = []*Token{{}, {}, {}, {}}
		bot.eng = NewEngine(tgt, bot.board, bot.toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
		bot.initialPos = false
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
		bot, moves := setup(true)
		bot.maybeRelocate(false)
		time.Sleep(2 * time.Millisecond)
		bot.maybeRelocate(false)
		if *moves != 1 {
			t.Fatalf("moves = %d, want 1 when the terrain cannot hold the picture", *moves)
		}
	})
	t.Run("quiet terrain stays", func(t *testing.T) {
		bot, moves := setup(false)
		bot.maybeRelocate(false)
		time.Sleep(2 * time.Millisecond)
		bot.maybeRelocate(false)
		if *moves != 0 {
			t.Fatalf("moves = %d, want 0 while the terrain can still hold the picture", *moves)
		}
	})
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
		Target: tgt, Scale: 1, MaxScale: 4, PxPerToken: 85,
		MoveEvery: time.Hour, MoveStep: 20, MoveMargin: 8,
		Rebuild: func(scale float64, x, y int) (*Target, error) {
			rebuilt = scale
			return tgt, nil
		},
	})
	bot.toks = []*Token{{}, {}, {}, {}}
	bot.eng = NewEngine(tgt, bot.board, bot.toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	bot.board.ApplySnapshot(&Snapshot{W: w, H: h, Version: 1, Colors: colors})
	bot.maybeRelocate(true)
	// Four tokens sustain 329 px; the chosen free spot can hold all of it, so
	// the initial picture grows from 100 px to sqrt(3.29) ≈ 1.81.
	if math.Abs(rebuilt-1.81) > 0.011 {
		t.Fatalf("initial scale = %.2f, want 1.81", rebuilt)
	}
	if bot.sizePending {
		t.Fatal("initial placement should settle sizing")
	}
}

func TestMaybeResizeMovesBothWays(t *testing.T) {
	const w, h = 1000, 600
	mk := func() *Target {
		tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) {
			if x < 10 && y < 10 {
				return RGBA(255, 255, 255), true
			}
			return 0, false
		})
		// Pretend the source image is 100x100 at scale 1 with 100 pattern cells.
		tgt.SrcW, tgt.SrcH, tgt.BasePx = 100, 100, 100
		return tgt
	}
	cases := []struct {
		name   string
		start  float64
		done   int // foreground pixels already painted
		want   float64
		resize bool
	}{
		{"grow", 1, 0, 1.81, true},
		{"shrink", 3, 0, 1.81, true},
		{"deadband", 1.8, 0, 0, false},
		{"nearly done", 3, 70, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tgt := mk()
			rebuilt := 0.0
			rebuild := func(scale float64, x, y int) (*Target, error) {
				rebuilt = scale
				return mk(), nil
			}
			bot := New(Config{Target: tgt, Scale: c.start, MaxScale: 4, PxPerToken: 85, Rebuild: rebuild})
			bot.toks = []*Token{{}, {}, {}, {}}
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
