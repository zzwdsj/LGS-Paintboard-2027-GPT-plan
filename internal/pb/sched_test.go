package pb

import (
	"io"
	"log"
	"testing"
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
	// Start from a colour that matches neither layer, then paint 16 of the 20
	// logo pixels: 80% done, just past the handoff. The background is still
	// entirely wrong, so the handed-over token has real work to do.
	wrong := RGBA(9, 9, 9)
	for i := uint32(0); i < w*h; i++ {
		b.applyObs(i, wrong, 100)
	}
	for pos := 0; pos < tgt.PhaseEnd; pos++ {
		if pos < 16 {
			b.applyObs(tgt.Idx[pos], fgCol, 200)
		}
	}
	rules := &Rules{W: w, H: h, C0Us: 1000, KUs: 100}
	var toks []*Token
	for i := 0; i < 10; i++ {
		toks = append(toks, &Token{Slot: uint16(i), Bound: true})
	}
	e := NewEngine(tgt, b, toks, rules)
	if got := e.Phase(); got != 1 {
		t.Fatalf("phase = %d, want 1 once the logo is mostly done", got)
	}
	if e.fgTokens != 9 {
		t.Fatalf("fgTokens = %d, want 9 of 10", e.fgTokens)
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
		t.Fatal("no background paint while only four logo repairs remain")
	}
}
