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
		e.OnResult(tk, StatusOK, 0, now)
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
		e.OnResult(tk, StatusOK, 0, now)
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

func TestLayeredTargetSkipsCleanForeground(t *testing.T) {
	const w, h = 4, 4
	fgCol, bgCol := RGBA(1, 2, 3), RGBA(4, 5, 6)
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return fgCol, x < w/2 },
		func(x, y int) (uint32, bool) { return bgCol, x >= w/2 },
	)
	b := NewBoard(w, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w/2; x++ {
			b.applyObs(uint32(y*w+x), fgCol, 100)
		}
	}
	rules := &Rules{W: w, H: h, C0Us: 1000, KUs: 100}
	tk := &Token{Slot: 0, Bound: true}
	e := NewEngine(tgt, b, []*Token{tk}, rules)
	paints := e.Step(5000)
	if len(paints) != 1 || int(paints[0].Idx)%w < w/2 || paints[0].Color != bgCol {
		t.Fatalf("expected background paint, got %+v", paints)
	}
}
