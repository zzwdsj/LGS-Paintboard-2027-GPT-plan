package pb

import "testing"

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
