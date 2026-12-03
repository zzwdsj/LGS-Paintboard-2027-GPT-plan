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

func TestWrongCountersFollowBelief(t *testing.T) {
	const w, h = 8, 8
	col := RGBA(7, 7, 7)
	tgt := BuildTarget(w, h, func(x, y int) (uint32, bool) { return col, true })
	b := NewBoard(w, h)
	tk := &Token{Slot: 0, Bound: true, HasBrush: true}
	e := NewEngine(tgt, b, []*Token{tk}, &Rules{W: w, H: h, C0Us: 1000, KUs: 100})
	if e.wrongFG != w*h {
		t.Fatalf("initial wrong = %d, want %d", e.wrongFG, w*h)
	}
	for i := uint32(0); i < w*h; i++ {
		b.applyObs(i, col, 100)
	}
	if e.wrongFG != 0 {
		t.Fatalf("wrong after fill = %d, want 0", e.wrongFG)
	}
	b.applyObs(3, RGBA(9, 9, 9), 200)
	if e.wrongFG != 1 {
		t.Fatalf("wrong after overwrite = %d, want 1", e.wrongFG)
	}
	if got := e.Step(5000); len(got) == 0 || got[0].Idx != 3 {
		t.Fatalf("engine did not repair the overwritten pixel: %+v", got)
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
			fgCover += tk.ChunkEnd - tk.ChunkStart
		} else {
			bgCover += tk.ChunkEnd - tk.ChunkStart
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
