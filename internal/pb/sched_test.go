package pb

import (
	"image"
	_ "image/png"
	"io"
	"log"
	"os"
	"testing"
	"time"
)

func TestEngineFillsChunk(t *testing.T) {
	const w, h = 8, 8
	col := RGBA(10, 20, 30)
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) { return col, true })
	b := NewBoard(w, h)
	rules := &Rules{W: w, H: h, C0Us: 1000, KUs: 100}
	tk := &Token{Slot: 0, Bound: true, HasBrush: true, BrushT: 0, BrushIdx: 0}
	e := NewEngine(tgt, b, []*Token{tk}, rules)

	now := uint64(10_000)
	painted := map[uint32]bool{}
	for i := 0; i < 1000; i++ {
		paints := e.Step(now)
		if len(paints) == 0 {
			break
		}
		if len(paints) != 1 {
			t.Fatalf("got %d paints for one token", len(paints))
		}
		p := paints[0]
		if p.Color != col {
			t.Fatalf("colour %x", p.Color)
		}
		if painted[p.Idx] {
			t.Fatalf("painted %d twice", p.Idx)
		}
		painted[p.Idx] = true
		// Simulate the server accepting the paint at this instant.
		e.OnResult(tk, p.Idx, StatusOK, 0, now)
		tk.HasBrush = true
		tk.BrushIdx = p.Idx
		tk.BrushT = now
		b.applyObs(p.Idx, col, now)
		now += 10_000
	}
	if len(painted) != w*h {
		t.Fatalf("painted %d, want %d", len(painted), w*h)
	}
	if got := e.Step(now); len(got) != 0 {
		t.Fatalf("engine still wants to paint %d pixels", len(got))
	}
}

func TestEngineRepairsWrongPixels(t *testing.T) {
	const w, h = 4, 4
	want := RGBA(1, 2, 3)
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) { return want, true })
	b := NewBoard(w, h)
	// Everything is believed correct except one pixel.
	for i := uint32(0); i < w*h; i++ {
		b.applyObs(i, want, 100)
	}
	b.applyObs(5, RGBA(9, 9, 9), 100)
	rules := &Rules{W: w, H: h, C0Us: 1000, KUs: 100}
	tk := &Token{Slot: 0, Bound: true, HasBrush: true, BrushT: 0, BrushIdx: 3}
	e := NewEngine(tgt, b, []*Token{tk}, rules)

	paints := e.Step(5000)
	if len(paints) != 1 || paints[0].Idx != 5 || paints[0].Color != want {
		t.Fatalf("paints %+v", paints)
	}
}

func TestAddTokenAfterEngineCreated(t *testing.T) {
	const w, h = 8, 8
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) { return 1, true })
	b := New(Config{Target: tgt, Logger: log.New(io.Discard, "", 0)})
	// Mirrors what happens once RULES arrives with no tokens yet.
	b.eng = NewEngine(tgt, b.board, b.toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})

	var secret [16]byte
	secret[0] = 1
	slot, ok := b.AddToken(secret)
	if !ok {
		t.Fatal("AddToken should accept a new token")
	}
	// b.toks was nil before the append, so the engine must have been handed the
	// reallocated slice; otherwise the token would never be scheduled.
	if len(b.eng.Tokens) != 1 || b.eng.Tokens[0].Slot != slot {
		t.Fatalf("engine tokens = %+v", b.eng.Tokens)
	}
	if got := b.eng.Tokens[0]; got.ChunkStart != 0 || got.ChunkEnd != w*h {
		t.Fatalf("chunk = %d-%d", got.ChunkStart, got.ChunkEnd)
	}
	if _, ok := b.AddToken(secret); ok {
		t.Fatal("duplicate AddToken should return false")
	}
}

func TestEngineAssignsDisjointChunks(t *testing.T) {
	const w, h = 8, 8
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) { return 1, true })
	b := NewBoard(w, h)
	rules := &Rules{W: w, H: h, C0Us: 1000, KUs: 100}
	t1 := &Token{Slot: 0, Bound: true, BrushT: 0}
	t2 := &Token{Slot: 1, Bound: true, BrushT: 0}
	e := NewEngine(tgt, b, []*Token{t1, t2}, rules)
	_ = e
	if t1.ChunkStart != 0 || t1.ChunkEnd != 32 || t2.ChunkStart != 32 || t2.ChunkEnd != 64 {
		t.Fatalf("chunks %d-%d %d-%d", t1.ChunkStart, t1.ChunkEnd, t2.ChunkStart, t2.ChunkEnd)
	}
}

func chunkSize(tk *Token) int {
	n := 0
	it := tk.chunkIter()
	for _, ok := it.next(); ok; _, ok = it.next() {
		n++
	}
	return n
}

func TestLayeredTargetBackgroundRadiatesFromForeground(t *testing.T) {
	const w, h = 11, 11
	fgCol, bgCol := RGBA(255, 255, 255), RGBA(0, 0, 0)
	inFG := func(x, y int) bool { return x >= 4 && x <= 6 && y >= 4 && y <= 6 }
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, inFG(x, y) },
		func(x, y int) (uint32, bool) { return bgCol, !inFG(x, y) },
	)
	// Chebyshev distance from the 3x3 logo block.
	dist := func(idx uint32) int {
		x, y := int(idx)%w, int(idx)/w
		dx, dy := 0, 0
		if x < 4 {
			dx = 4 - x
		} else if x > 6 {
			dx = x - 6
		}
		if y < 4 {
			dy = 4 - y
		} else if y > 6 {
			dy = y - 6
		}
		if dx > dy {
			return dx
		}
		return dy
	}
	if got := dist(tgt.Idx[tgt.PhaseEnd]); got != 1 {
		t.Fatalf("first background pixel is %d cells away, want the adjacent ring", got)
	}
	prev := 1
	for pos := tgt.PhaseEnd; pos < tgt.Len(); pos++ {
		d := dist(tgt.Idx[pos])
		if d < prev {
			t.Fatalf("background jumps back from %d to %d cells at position %d", prev, d, pos)
		}
		prev = d
	}
}

func TestBackgroundTokensShareTheInnerRing(t *testing.T) {
	const w, h = 200, 200
	fgCol, bgCol := RGBA(255, 255, 255), RGBA(0, 0, 0)
	inFG := func(x, y int) bool { return x >= 100 && x <= 102 && y >= 100 && y <= 102 }
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, inFG(x, y) },
		func(x, y int) (uint32, bool) { return bgCol, !inFG(x, y) },
	)
	b := NewBoard(w, h)
	wrong := RGBA(9, 9, 9)
	for i := uint32(0); i < w*h; i++ {
		b.applyObs(i, wrong, 100)
	}
	// The logo is already correct, so the tokens hand the background over.
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], fgCol, 200)
	}
	var toks []*Token
	for i := 0; i < 6; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	e.fgTokens = 1
	e.Repartition()
	if total := chunkSize(toks[0]); total != tgt.PhaseEnd {
		t.Fatalf("foreground chunk = %d, want %d", total, tgt.PhaseEnd)
	}

	paints := e.Step(5000)
	if len(paints) != len(toks)-1 {
		t.Fatalf("got %d paints, want one per background token", len(paints))
	}
	seen := map[uint32]bool{}
	for _, p := range paints {
		if seen[p.Idx] {
			t.Fatalf("two tokens picked the same pixel %d", p.Idx)
		}
		seen[p.Idx] = true
		if p.Color != bgCol {
			t.Fatalf("unexpected colour %x", p.Color)
		}
		x, y := int(p.Idx)%w, int(p.Idx)/w
		dx, dy := 0, 0
		if x < 100 {
			dx = 100 - x
		} else if x > 102 {
			dx = x - 102
		}
		if y < 100 {
			dy = 100 - y
		} else if y > 102 {
			dy = y - 102
		}
		if d := dx + dy; d > 25 {
			t.Fatalf("token %d starts %d cells from the logo, want the ring around it", p.Slot, d)
		}
	}
}

func TestLayeredTargetPaintsForegroundFirst(t *testing.T) {
	const w, h = 4, 4
	fgCol, bgCol := RGBA(1, 2, 3), RGBA(4, 5, 6)
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, x < w/2 },
		func(x, y int) (uint32, bool) { return bgCol, x >= w/2 },
	)
	if tgt.PhaseEnd != w*h/2 || tgt.Len() != w*h {
		t.Fatalf("phaseEnd=%d len=%d", tgt.PhaseEnd, tgt.Len())
	}
	b := NewBoard(w, h)
	rules := &Rules{W: w, H: h, C0Us: 1000, KUs: 100}
	tk := &Token{Slot: 0, Bound: true}
	e := NewEngine(tgt, b, []*Token{tk}, rules)

	now := uint64(10_000)
	for i := 0; i < w*h/2; i++ {
		paints := e.Step(now)
		if len(paints) != 1 {
			t.Fatalf("fg step %d: %d paints", i, len(paints))
		}
		p := paints[0]
		if int(p.Idx)%w >= w/2 || p.Color != fgCol {
			t.Fatalf("painted background early: idx=%d color=%x", p.Idx, p.Color)
		}
		e.OnResult(tk, p.Idx, StatusOK, 0, now)
		tk.HasBrush = true
		tk.BrushIdx = p.Idx
		tk.BrushT = now
		b.applyObs(p.Idx, p.Color, now)
		now += 10_000
	}
	paints := e.Step(now)
	if len(paints) != 1 {
		t.Fatalf("after fg: %d paints", len(paints))
	}
	if int(paints[0].Idx)%w < w/2 || paints[0].Color != bgCol {
		t.Fatalf("expected background paint, got idx=%d color=%x", paints[0].Idx, paints[0].Color)
	}
}

func TestLayeredTargetTreatsMatchingCanvasAsPainted(t *testing.T) {
	const w, h = 4, 4
	fgCol, bgCol := RGBA(1, 2, 3), RGBA(4, 5, 6)
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, x < w/2 },
		func(x, y int) (uint32, bool) { return bgCol, x >= w/2 },
	)
	b := NewBoard(w, h)
	// The canvas already shows the logo colour everywhere, so the logo is
	// already visible and must not be repainted.
	for i := uint32(0); i < w*h; i++ {
		b.applyObs(i, fgCol, 100)
	}
	rules := &Rules{W: w, H: h, C0Us: 1000, KUs: 100}
	tk := &Token{Slot: 0, Bound: true}
	e := NewEngine(tgt, b, []*Token{tk}, rules)
	if done, total := e.ForegroundProgress(); done != w*h/2 || total != w*h/2 {
		t.Fatalf("progress = %d/%d, want %d/%d", done, total, w*h/2, w*h/2)
	}
	for _, p := range e.Step(5000) {
		if p.Color == fgCol {
			t.Fatalf("repainted a logo pixel the canvas already showed: %+v", p)
		}
	}
}

func TestEngineHandsTokensToBackgroundDynamically(t *testing.T) {
	const w, h = 10, 10
	fgCol, bgCol := RGBA(1, 2, 3), RGBA(4, 5, 6)
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, x < 2 },
		func(x, y int) (uint32, bool) { return bgCol, x >= 2 },
	)
	b := NewBoard(w, h)
	// Start from a colour that matches neither layer, then paint every logo row
	// but the bottom two: 80% of the pixels are there, yet a whole weighted tile
	// is still missing, so the picture does not read as complete and the tokens
	// keep working on the logo.
	wrong := RGBA(9, 9, 9)
	for i := uint32(0); i < w*h; i++ {
		b.applyObs(i, wrong, 100)
	}
	paintRows := func(last int) {
		for pos := 0; pos < tgt.PhaseEnd; pos++ {
			if int(tgt.Idx[pos])/w < last {
				b.applyObs(tgt.Idx[pos], fgCol, 200)
			}
		}
	}
	paintRows(8)
	rules := &Rules{W: w, H: h, C0Us: 1000, KUs: 100}
	var toks []*Token
	for i := 0; i < 10; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, toks, rules)
	if got := e.Phase(); got != 0 {
		t.Fatalf("phase = %d, want 0 while a tile is still blank", got)
	}
	if e.fgTokens != 10 {
		t.Fatalf("fgTokens = %d, want all 10 while a tile is missing", e.fgTokens)
	}
	// Finish the last tile: the picture is complete, so tokens trickle over to
	// the background.
	paintRows(10)
	if got := e.Phase(); got != 1 {
		t.Fatalf("phase = %d, want 1 once every tile is complete", got)
	}
	if e.fgTokens != 1 {
		t.Fatalf("fgTokens = %d, want 1 of 10", e.fgTokens)
	}
	fgCover, bgCover := 0, 0
	for _, tk := range toks {
		if tk.LayerStart == 0 {
			fgCover += chunkSize(tk)
		} else {
			bgCover += chunkSize(tk)
		}
	}
	if fgCover != tgt.PhaseEnd || bgCover != tgt.Len()-tgt.PhaseEnd {
		t.Fatalf("coverage fg=%d bg=%d", fgCover, bgCover)
	}
	gotBG := false
	for _, p := range e.Step(10_000) {
		if int(p.Idx)%w >= 2 {
			gotBG = true
			if p.Color != bgCol {
				t.Fatalf("background paint colour %x", p.Color)
			}
		}
	}
	if !gotBG {
		t.Fatal("no background paint once the logo is complete")
	}
}

// TestVisualScoreWeighsTilesNotPixels checks that losing a stroke-dense tile
// costs more than losing a tile of the same size in a flat area.
func TestVisualScoreWeighsTilesNotPixels(t *testing.T) {
	const w, h = 40, 24
	// A checkerboard block (every pixel is a colour boundary) and a solid block
	// whose interior tiles have no edges at all. Both are 16x16 and aligned to the
	// scheduler's 4-cell tiles, so every tile holds exactly 16 pixels.
	inFG := func(x, y int) bool {
		return (x < 16 && y < 16) || (x >= 24 && x < 40 && y >= 4 && y < 20)
	}
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) {
			if !inFG(x, y) {
				return 0, false
			}
			if x < 16 {
				g := uint8(10 + 20*((x+y)%2))
				return RGBA(g, g, g), true
			}
			return RGBA(255, 255, 255), true
		},
		func(x, y int) (uint32, bool) { return RGBA(0, 0, 0), !inFG(x, y) },
	)
	b := NewBoard(w, h)
	toks := []*Token{{Slot: 0, Bound: true}}
	e := NewEngine(tgt, b, toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], tgt.Colors[pos], 100)
		e.attempted[pos] = true
	}
	if got := e.VisualScore(); got < 0.999 {
		t.Fatalf("intact score = %.3f, want 1", got)
	}
	heavy, light := tilesByShape(e, tgt, tgt.PhaseEnd)
	if heavy < 0 || light < 0 {
		t.Fatalf("tiles not found: heavy=%d light=%d", heavy, light)
	}
	if e.regW[heavy] <= e.regW[light] {
		t.Fatalf("stroke tile weight %d is not above flat tile weight %d", e.regW[heavy], e.regW[light])
	}
	if e.regN[heavy] != e.regN[light] {
		t.Fatalf("tiles differ in size: %d vs %d", e.regN[heavy], e.regN[light])
	}
	damageTile := func(r int, tick uint64) {
		for _, p := range e.regPos[e.regStart[r] : e.regStart[r]+e.regN[r]] {
			b.applyObs(tgt.Idx[p], RGBA(9, 9, 9), tick)
		}
	}
	restoreTile := func(r int, tick uint64) {
		for _, p := range e.regPos[e.regStart[r] : e.regStart[r]+e.regN[r]] {
			b.applyObs(tgt.Idx[p], tgt.Colors[p], tick)
		}
	}
	damageTile(light, 300)
	flat := e.VisualScore()
	restoreTile(light, 400)
	damageTile(heavy, 500)
	stroke := e.VisualScore()
	if stroke >= flat {
		t.Fatalf("stroke damage scores %.3f, flat damage %.3f; stroke tiles must weigh more", stroke, flat)
	}
}

// tilesByShape returns one tile made only of stroke pixels and one made only of
// flat pixels, both with the same pixel count when the geometry allows it.
func tilesByShape(e *Engine, tgt *Target, fgN int) (heavy, light int) {
	heavy, light = -1, -1
	for r, n := range e.regN {
		if n == 0 {
			continue
		}
		edges := 0
		for _, p := range e.regPos[e.regStart[r] : e.regStart[r]+n] {
			if e.isStrokeEdge(int(p), fgN) {
				edges++
			}
		}
		if edges == n && heavy < 0 {
			heavy = r
		}
		if edges == 0 && light < 0 {
			light = r
		}
	}
	return
}

// TestRepairPrefersHeavierDamagedRegion checks that a clean token repairs the
// heaviest overrun tile first, even when its brush sits next to a lighter one.
func TestRepairPrefersHeavierDamagedRegion(t *testing.T) {
	const w, h = 40, 24
	inFG := func(x, y int) bool {
		return (x < 16 && y < 16) || (x >= 24 && x < 40 && y >= 4 && y < 20)
	}
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) {
			if !inFG(x, y) {
				return 0, false
			}
			if x < 16 {
				g := uint8(10 + 20*((x+y)%2))
				return RGBA(g, g, g), true
			}
			return RGBA(255, 255, 255), true
		},
		func(x, y int) (uint32, bool) { return RGBA(0, 0, 0), !inFG(x, y) },
	)
	b := NewBoard(w, h)
	tok := &Token{Slot: 0, Bound: true}
	e := NewEngine(tgt, b, []*Token{tok}, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], tgt.Colors[pos], 100)
		e.attempted[pos] = true
	}
	heavy, light := tilesByShape(e, tgt, tgt.PhaseEnd)
	if heavy < 0 || light < 0 {
		t.Fatalf("tiles not found: heavy=%d light=%d", heavy, light)
	}
	if e.regW[heavy] <= e.regW[light] {
		t.Fatalf("stroke tile weight %d is not above flat tile weight %d", e.regW[heavy], e.regW[light])
	}
	stamp := func(r int) {
		for _, p := range e.regPos[e.regStart[r] : e.regStart[r]+e.regN[r]] {
			b.applyObs(tgt.Idx[p], RGBA(9, 9, 9), 300)
		}
	}
	stamp(light)
	stamp(heavy)
	e.refreshQuota()
	if !e.damaged[heavy] || !e.damaged[light] {
		t.Fatalf("damaged flags heavy=%v light=%v", e.damaged[heavy], e.damaged[light])
	}
	// Park the brush next to the light tile so distance cannot decide the pick,
	// and leave the token without a region so only the repair path remains.
	tok.Region, tok.AidRegion = -1, -1
	tok.ChunkStart, tok.ChunkEnd = 0, 0
	tok.LayerStart, tok.LayerEnd = 0, tgt.Len()
	tok.HasBrush = true
	tok.BrushIdx = tgt.Idx[e.regPos[e.regStart[light]]]
	pos, ok := e.choose(tok, 5000)
	if !ok {
		t.Fatal("choose returned no pixel")
	}
	if got := int(e.posReg[pos]); got != heavy {
		t.Fatalf("repaired tile %d (%d weight), want the heavier tile %d (%d weight)",
			got, e.regW[got], heavy, e.regW[heavy])
	}
}

// TestCaptionCrewOwnsCaption checks that a target with a caption under the
// figure keeps a small crew on those cells while the other tokens ignore them.
func TestCaptionCrewOwnsCaption(t *testing.T) {
	const w, h = 16, 12
	col := RGBA(10, 20, 30)
	white := RGBA(255, 255, 255)
	const capY = 9
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) {
			if y < 8 {
				return col, true
			}
			if y == capY && x >= 2 && x < 14 {
				return white, true
			}
			return 0, false
		},
		func(x, y int) (uint32, bool) {
			if y < 8 || (y == capY && x >= 2 && x < 14) {
				return 0, false
			}
			return 0, true
		})
	tgt.CaptionRects = [][4]int{{2, capY, 14, capY + 1}}
	b := NewBoard(w, h)
	var tokens []*Token
	for i := 0; i < 12; i++ {
		tokens = append(tokens, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, tokens, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})

	crew := 0
	for _, tk := range tokens {
		if tk.CaptionCrew {
			crew++
		}
	}
	if crew != 2 {
		t.Fatalf("caption crew = %d, want 2 for 12 tokens (12 caption cells of 140 foreground pixels)", crew)
	}

	// Everything except the caption is already correct.
	for pos := 0; pos < tgt.Len(); pos++ {
		if pos < tgt.PhaseEnd && e.capMark[pos] {
			continue
		}
		b.applyObs(tgt.Idx[pos], tgt.Colors[pos], 100)
	}
	for _, tk := range tokens {
		pos, ok := e.choose(tk, 10_000)
		if !ok {
			if tk.CaptionCrew {
				t.Fatal("caption token found nothing to paint")
			}
			continue
		}
		idx := tgt.Idx[pos]
		if tk.CaptionCrew {
			if !tgt.InCaption(int(idx)%w, int(idx)/w) {
				t.Fatalf("caption token chose idx %d, want a caption cell", idx)
			}
			continue
		}
		if tgt.InCaption(int(idx)%w, int(idx)/w) {
			t.Fatalf("regular token %d trespassed into the caption", tk.Slot)
		}
	}
}

// TestSixLinesAndWorkRegionsCoverForeground checks the six-line partition and
// the per-token work regions: every non-caption foreground pixel belongs to
// exactly one line and one region, a region stays inside its line, and every
// region token owns a distinct region while the scout crew stays free.
func TestSixLinesAndWorkRegionsCoverForeground(t *testing.T) {
	const w, h = 30, 30
	fgCol, bgCol := RGBA(1, 2, 3), RGBA(4, 5, 6)
	inFG := func(x, y int) bool { return x >= 4 && x < 26 && y >= 4 && y < 26 }
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, inFG(x, y) },
		func(x, y int) (uint32, bool) { return bgCol, !inFG(x, y) },
	)
	b := NewBoard(w, h)
	var toks []*Token
	for i := 0; i < 16; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	fgN := tgt.PhaseEnd
	lineSeen := make([]int, fgN)
	for l := 0; l < 6; l++ {
		if len(e.linePos[l]) == 0 {
			t.Fatalf("line %d is empty", l)
		}
		for _, p := range e.linePos[l] {
			if p < 0 || int(p) >= fgN {
				t.Fatalf("line %d has out-of-range pos %d", l, p)
			}
			lineSeen[p]++
			if int(e.lineOf[p]) != l {
				t.Fatalf("pos %d listed under line %d but lineOf=%d", p, l, e.lineOf[p])
			}
		}
	}
	for pos := 0; pos < fgN; pos++ {
		if lineSeen[pos] != 1 {
			t.Fatalf("pos %d belongs to %d lines", pos, lineSeen[pos])
		}
	}
	regions := len(e.workN)
	if regions != 15 {
		t.Fatalf("got %d work regions, want 15 (16 tokens minus one scout)", regions)
	}
	regSeen := make([]int, fgN)
	for r := 0; r < regions; r++ {
		line := int(e.workLine[r])
		for _, p := range e.workPos[e.workStart[r] : e.workStart[r]+e.workN[r]] {
			if int(p) < 0 || int(p) >= fgN {
				t.Fatalf("region %d has out-of-range pos %d", r, p)
			}
			regSeen[p]++
			if line >= 0 && int(e.lineOf[p]) != line {
				t.Fatalf("region %d crosses lines: pos %d is line %d, want %d", r, p, e.lineOf[p], line)
			}
		}
	}
	for pos := 0; pos < fgN; pos++ {
		if regSeen[pos] != 1 {
			t.Fatalf("pos %d belongs to %d regions", pos, regSeen[pos])
		}
	}
	perRegion := make(map[int]int, regions)
	scouts := 0
	for _, tk := range toks {
		if tk.Scout {
			scouts++
			if tk.Region != -1 {
				t.Fatalf("scout owns region %d", tk.Region)
			}
			continue
		}
		if tk.Region >= 0 {
			perRegion[tk.Region]++
		}
	}
	if scouts != 1 {
		t.Fatalf("got %d scouts, want 1", scouts)
	}
	if len(perRegion) != regions {
		t.Fatalf("tokens own %d regions, want %d", len(perRegion), regions)
	}
	for r, c := range perRegion {
		if c != 1 {
			t.Fatalf("region %d owned by %d tokens", r, c)
		}
	}
}

// seedFight drives the duty sampler for one work region: its pixels first hold
// the target colour for hold, then show somebody else's colour for wrongFor.
// Explicit timestamps keep the test from waiting real minutes.
func seedFight(e *Engine, b *Board, region int, wrong uint32, hold, wrongFor time.Duration, base int64) int64 {
	pixels := e.workPos[e.workStart[region] : e.workStart[region]+e.workN[region]]
	for _, p := range pixels {
		e.attempted[int(p)] = true
	}
	e.sampleDuty(base)
	// Sample every few seconds, like the engine does in production, so no single
	// gap is clamped by dutyMaxStep and the ratios reflect real elapsed time.
	cur := base
	advanceTo := func(to int64) {
		for cur < to {
			next := cur + int64(5*time.Second)
			if next > to {
				next = to
			}
			cur = next
			e.sampleDuty(cur)
		}
	}
	advanceTo(base + int64(hold))
	for _, p := range pixels {
		b.applyObs(e.T.Idx[p], wrong, 200)
	}
	end := base + int64(hold+wrongFor)
	advanceTo(end)
	return end
}

// TestSustainedLossPullsNeighbourHelp checks the contest rule: a region counts
// as lost when the time its pixels spend in the target colour is clearly
// shorter than the time they spend in somebody else's, and a token from a
// neighbouring, quiet region is pulled into it.
func TestSustainedLossPullsNeighbourHelp(t *testing.T) {
	const w, h = 30, 30
	fgCol, bgCol := RGBA(1, 2, 3), RGBA(4, 5, 6)
	inFG := func(x, y int) bool { return x >= 4 && x < 26 && y >= 4 && y < 26 }
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, inFG(x, y) },
		func(x, y int) (uint32, bool) { return bgCol, !inFG(x, y) },
	)
	b := NewBoard(w, h)
	var toks []*Token
	for i := 0; i < 16; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], tgt.Colors[pos], 100)
	}
	if n := e.workN[0]; n < 2 {
		t.Fatalf("region 0 only has %d pixels", n)
	}
	// Ten seconds in our colour, then forty in somebody else's: the region is
	// losing the fight, not merely being touched.
	base := time.Now().UnixNano()
	end := seedFight(e, b, 0, RGBA(9, 9, 9), 10*time.Second, 40*time.Second, base)
	e.refreshWorkFast(end)
	e.rebuildAid()
	if !e.workFast[0] {
		t.Fatal("region 0 not marked contested after spending twice as long in the wrong colour")
	}
	owner := -1
	for i, tk := range toks {
		if tk.Region == 0 {
			owner = i
		}
	}
	donors := 0
	for i, tk := range toks {
		if i != owner && tk.Region >= 0 && tk.AidRegion == 0 {
			donors++
		}
	}
	// "pull a few neighbouring regions in": more than the owner fights back.
	if donors < 2 {
		t.Fatalf("only %d neighbouring tokens were pulled into the contested region, want >= 2", donors)
	}
}

// TestBoardMeasuresRevertSpeed checks the placement-side signal: two foreign
// changes at the same pixel close together mean the spot is changed back fast.
func TestBoardMeasuresRevertSpeed(t *testing.T) {
	b := NewBoard(40, 40)
	idx := uint32(5*40 + 5)
	b.bumpHeat(idx, RGBA(1, 2, 3))
	b.bumpHeat(idx, RGBA(4, 5, 6))
	if n := b.RevertSamples(0, 0, 40, 40); n != 1 {
		t.Fatalf("revert samples = %d, want 1", n)
	}
	if risk := b.RevertRisk(0, 0, 40, 40); risk <= 0 {
		t.Fatalf("revert risk = %.3f, want > 0", risk)
	}
}

// TestScoutSurveysContestedRegionFirst checks that the reserved scout token
// probes a region flagged as contested before looking anywhere else.
func TestScoutSurveysContestedRegionFirst(t *testing.T) {
	const w, h = 30, 30
	fgCol, bgCol := RGBA(1, 2, 3), RGBA(4, 5, 6)
	inFG := func(x, y int) bool { return x >= 4 && x < 26 && y >= 4 && y < 26 }
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, inFG(x, y) },
		func(x, y int) (uint32, bool) { return bgCol, !inFG(x, y) },
	)
	b := NewBoard(w, h)
	var toks []*Token
	for i := 0; i < 16; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	// Everything is already correct ...
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], tgt.Colors[pos], 100)
	}
	// ... except one work region that an opponent keeps taking back.
	const hot = 5
	for _, p := range e.workPos[e.workStart[hot] : e.workStart[hot]+e.workN[hot]] {
		b.applyObs(tgt.Idx[p], RGBA(9, 9, 9), 200)
	}
	e.workFast[hot] = true
	var scout *Token
	for _, tk := range toks {
		if tk.Scout {
			scout = tk
		}
	}
	if scout == nil {
		t.Fatal("no scout token was reserved")
	}
	pos, ok := e.choose(scout, 0)
	if !ok {
		t.Fatal("scout found nothing to survey")
	}
	if int(e.posWork[pos]) != hot {
		t.Fatalf("scout picked region %d, want the contested region %d", e.posWork[pos], hot)
	}
}

// TestRealLogoSixLinesStayBalanced checks the six-line split against the actual
// mark used in production. k-means must carve the real strokes into six
// non-empty parts of nearly equal size; otherwise one stroke would get a
// different token share than another and the partition would not be even.
func TestRealLogoSixLinesStayBalanced(t *testing.T) {
	f, err := os.Open("../../assets/logo-white.png")
	if err != nil {
		t.Skipf("logo asset not available: %v", err)
	}
	defer f.Close()
	src, _, err := image.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	const n = 96
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	mask := make([]bool, n*n)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			_, _, _, a := src.At(x*sw/n, y*sh/n).RGBA()
			mask[y*n+x] = a > 0x8000
		}
	}
	tgt := BuildLayeredTarget(n, n,
		func(x, y int) (uint32, bool) { return RGBA(255, 255, 255), mask[y*n+x] },
		func(x, y int) (uint32, bool) { return RGBA(0, 0, 0), !mask[y*n+x] },
	)
	var toks []*Token
	for i := 0; i < 128; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, NewBoard(n, n), toks, &Rules{W: n, H: n, C0Us: 10_000_000, KUs: 1_000_000})

	total, minC, maxC := 0, 1<<30, 0
	sizes := make([]int, 6)
	for l := 0; l < 6; l++ {
		c := len(e.linePos[l])
		sizes[l] = c
		if c == 0 {
			t.Fatalf("line %d of the real logo is empty", l)
		}
		total += c
		if c < minC {
			minC = c
		}
		if c > maxC {
			maxC = c
		}
	}
	if total != tgt.PhaseEnd {
		t.Fatalf("lines cover %d px, foreground has %d", total, tgt.PhaseEnd)
	}
	if float64(maxC) > 1.3*float64(minC) {
		t.Fatalf("real-logo line sizes %d..%d are not balanced", minC, maxC)
	}
	perLine := make([]int, 6)
	for r := range e.workN {
		if l := int(e.workLine[r]); l >= 0 {
			perLine[l]++
		}
	}
	lo, hi := 1<<30, 0
	for l, c := range perLine {
		if c == 0 {
			t.Fatalf("line %d got no work region", l)
		}
		if c < lo {
			lo = c
		}
		if c > hi {
			hi = c
		}
	}
	if hi-lo > 1 {
		t.Fatalf("work regions per line range %d..%d, want an even split", lo, hi)
	}
	t.Logf("real logo: line pixels %v, regions %v", sizes, perLine)
}

// TestDutyRatioDrivesContestedRegion checks the whole contest path: the region
// only counts as lost while its pixels spend clearly more time in somebody
// else's colour than in the target colour, and a neighbouring token is pulled
// in.
func TestDutyRatioDrivesContestedRegion(t *testing.T) {
	const w, h = 30, 30
	fgCol, bgCol := RGBA(1, 2, 3), RGBA(4, 5, 6)
	inFG := func(x, y int) bool { return x >= 4 && x < 26 && y >= 4 && y < 26 }
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, inFG(x, y) },
		func(x, y int) (uint32, bool) { return bgCol, !inFG(x, y) },
	)
	b := NewBoard(w, h)
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], tgt.Colors[pos], 100)
	}
	var toks []*Token
	for i := 0; i < 16; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	const hot = 5
	if n := e.workN[hot]; n < 8 {
		t.Fatalf("hot region has %d px, need at least 8", n)
	}
	base := time.Now().UnixNano()
	end := seedFight(e, b, hot, RGBA(9, 9, 9), 10*time.Second, 40*time.Second, base)
	e.refreshWorkFast(end)
	e.rebuildAid()
	if !e.workFast[hot] {
		t.Fatalf("region %d was not flagged contested after losing the duty cycle", hot)
	}
	donors := 0
	for _, tk := range toks {
		if tk.AidRegion == hot {
			donors++
		}
	}
	if donors != aidPerRegion {
		t.Fatalf("got %d donors for the contested region, want %d", donors, aidPerRegion)
	}
}

// TestDutyRatioDecidesContest pins the judgement itself: a pixel that is
// touched quickly but still holds the target colour most of the time is not
// lost, while one that spends most of the window in another colour is.
func TestDutyRatioDecidesContest(t *testing.T) {
	const w, h = 12, 12
	fgCol := RGBA(1, 2, 3)
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) { return fgCol, true })
	b := NewBoard(w, h)
	var toks []*Token
	for i := 0; i < 4; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	held, fought := 0, 1
	wrong := RGBA(9, 9, 9)
	for _, p := range []int{held, fought} {
		b.applyObs(tgt.Idx[p], fgCol, 100)
		e.attempted[p] = true
	}
	base := time.Now().UnixNano()
	e.sampleDuty(base)
	// Both are taken back briefly ...
	for _, p := range []int{held, fought} {
		b.applyObs(tgt.Idx[p], wrong, 200)
	}
	e.sampleDuty(base + int64(5*time.Second))
	// ... but only one of them is taken back again and again.
	b.applyObs(tgt.Idx[held], fgCol, 300)
	e.sampleDuty(base + int64(15*time.Second))
	e.sampleDuty(base + int64(45*time.Second))
	if e.pxLost(held) {
		t.Fatal("a pixel that was touched once but held afterwards counts as lost")
	}
	if !e.pxLost(fought) {
		t.Fatal("a pixel that spends most of the window in the wrong colour does not count as lost")
	}
}

// TestContestedHotspotCascadesToNeighbourRegions checks the chain reaction from
// the goal: a contested region pulls tokens in from its surroundings, and every
// area those helpers leave gets a replacement of its own, ring by ring, so the
// fight never uncovers a gap somewhere else.
func TestContestedHotspotCascadesToNeighbourRegions(t *testing.T) {
	const w, h = 30, 30
	fgCol, bgCol := RGBA(1, 2, 3), RGBA(4, 5, 6)
	inFG := func(x, y int) bool { return x >= 4 && x < 26 && y >= 4 && y < 26 }
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, inFG(x, y) },
		func(x, y int) (uint32, bool) { return bgCol, !inFG(x, y) },
	)
	b := NewBoard(w, h)
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], tgt.Colors[pos], 100)
	}
	var toks []*Token
	for i := 0; i < 16; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	const hot = 5
	if len(e.workAdj[hot]) == 0 {
		t.Fatalf("region %d has no neighbours", hot)
	}
	// The hotspot spends ten seconds in our colour and then forty in an
	// opponent's: a real, sustained loss.
	base := time.Now().UnixNano()
	end := seedFight(e, b, hot, RGBA(9, 9, 9), 10*time.Second, 40*time.Second, base)
	// Every surrounding region still has unpainted pixels of its own, exactly
	// like the board during the first sweep: help must come anyway, and the
	// holes it leaves must be refilled outward.
	for _, u := range e.workAdj[hot] {
		p := e.workPos[e.workStart[u]]
		b.applyObs(tgt.Idx[p], RGBA(9, 9, 9), 300)
	}
	e.refreshWorkFast(end)
	e.rebuildAid()
	if !e.workFast[hot] || e.workLost[hot] == 0 {
		t.Fatalf("hotspot not measured: fast=%v lost=%d", e.workFast[hot], e.workLost[hot])
	}
	donors := 0
	var donorRegions []int
	for _, tk := range toks {
		if tk.AidRegion == hot {
			donors++
			donorRegions = append(donorRegions, tk.Region)
		}
	}
	if donors != aidPerRegion {
		t.Fatalf("got %d donors for the hotspot, want %d", donors, aidPerRegion)
	}
	// The regions those donors left must have replacements of their own.
	for _, r := range donorRegions {
		refilled := false
		for _, tk := range toks {
			if tk.AidRegion == r {
				refilled = true
			}
		}
		if !refilled {
			t.Fatalf("donor region %d got no replacement; the chain stopped at the hotspot", r)
		}
	}
}

// TestOneFightDoesNotStarveTheNext checks that the aid budget is shared: two
// distant fights each get their full pair of helpers instead of the first one
// consuming everything.
func TestOneFightDoesNotStarveTheNext(t *testing.T) {
	const w, h = 40, 40
	fgCol, bgCol := RGBA(1, 2, 3), RGBA(4, 5, 6)
	inFG := func(x, y int) bool { return x >= 4 && x < 36 && y >= 4 && y < 36 }
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, inFG(x, y) },
		func(x, y int) (uint32, bool) { return bgCol, !inFG(x, y) },
	)
	b := NewBoard(w, h)
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], tgt.Colors[pos], 100)
	}
	var toks []*Token
	for i := 0; i < 32; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	fights := []int{2, len(e.workN) - 3}
	base := time.Now().UnixNano()
	var end int64
	for _, f := range fights {
		end = seedFight(e, b, f, RGBA(9, 9, 9), 10*time.Second, 40*time.Second, base)
	}
	e.refreshWorkFast(end)
	e.rebuildAid()
	perFight := make(map[int]int)
	for _, tk := range toks {
		if tk.AidRegion >= 0 {
			perFight[tk.AidRegion]++
		}
	}
	for _, f := range fights {
		if !e.workFast[f] || e.workLost[f] == 0 {
			t.Fatalf("fight in region %d not measured: fast=%v lost=%d", f, e.workFast[f], e.workLost[f])
		}
		if perFight[f] != aidPerRegion {
			t.Fatalf("region %d got %d helpers, want %d (all assignments %v)", f, perFight[f], aidPerRegion, perFight)
		}
	}
}

// TestLongLosingNeedsSustainedFight checks the engine side of the relocation
// gate: losing pixels once is not enough to count as a long fight, and a short
// clean lull does not restart the clock either.
func TestLongLosingNeedsSustainedFight(t *testing.T) {
	const w, h = 30, 30
	fgCol, bgCol := RGBA(1, 2, 3), RGBA(4, 5, 6)
	inFG := func(x, y int) bool { return x >= 4 && x < 26 && y >= 4 && y < 26 }
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, inFG(x, y) },
		func(x, y int) (uint32, bool) { return bgCol, !inFG(x, y) },
	)
	b := NewBoard(w, h)
	var toks []*Token
	for i := 0; i < 16; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, toks, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	if len(e.workN) == 0 {
		t.Fatal("no work regions")
	}
	base := time.Now().UnixNano()
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], tgt.Colors[pos], 100)
		e.attempted[pos] = true
	}
	// A three-second blip is not a fight yet.
	e.sampleDuty(base)
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], RGBA(9, 9, 9), 200)
	}
	e.sampleDuty(base + int64(3*time.Second))
	if e.pxLost(int(e.workPos[e.workStart[0]])) {
		t.Fatal("a three-second blip already counts as a lost pixel")
	}
	// Keep the wrong colour: after a minute every pixel has lost its duty cycle.
	end := base + int64(63*time.Second)
	e.sampleDuty(end)
	e.refreshWorkFast(end)
	if losing, _ := e.LongLosingRegions(relocateLoseFor); losing != 0 {
		t.Fatalf("a fresh fight reports %d long-losing regions, want 0", losing)
	}
	// Pretend those fights have been going on for minutes.
	old := time.Now().Add(-relocateLoseFor - time.Minute).UnixNano()
	for r := range e.workLoseSince {
		if e.workLoseSince[r] != 0 {
			e.workLoseSince[r] = old
			e.workLoseAt[r] = end
		}
	}
	if losing, total := e.LongLosingRegions(relocateLoseFor); losing != total || total != len(e.workN) {
		t.Fatalf("long fights = %d/%d, want %d/%d", losing, total, len(e.workN), len(e.workN))
	}
	// A short clean lull keeps the fight alive ...
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		b.applyObs(tgt.Idx[pos], tgt.Colors[pos], 300)
	}
	e.sampleDuty(end + int64(10*time.Second))
	e.refreshWorkFast(end + int64(10*time.Second))
	if losing, _ := e.LongLosingRegions(relocateLoseFor); losing != len(e.workN) {
		t.Fatalf("a lull reset the fight too early: %d long-losing regions", losing)
	}
	// ... while a full grace period without losses ends it.
	e.refreshWorkFast(end + int64(10*time.Second+loseGrace+time.Second))
	if losing, _ := e.LongLosingRegions(relocateLoseFor); losing != 0 {
		t.Fatalf("a quiet region still counts as losing: %d regions", losing)
	}
}
