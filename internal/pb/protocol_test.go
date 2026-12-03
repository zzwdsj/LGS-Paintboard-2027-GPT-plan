package pb

import (
	"encoding/binary"
	"testing"
)

func TestEncodeBatch(t *testing.T) {
	var tok [16]byte
	for i := range tok {
		tok[i] = byte(i + 1)
	}
	binds := []Bind{{Slot: 2, Token: tok}}
	paints := []Paint{{Slot: 2, Idx: 12345, Color: RGBA(1, 2, 3)}}
	payload, err := Decompress(EncodeBatch(binds, paints))
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	if payload[0] != MsgBatch || payload[1] != 1 {
		t.Fatalf("header %x", payload[:4])
	}
	if got := le.Uint32(payload[4:]); got != 1 {
		t.Fatalf("nb = %d", got)
	}
	if got := le.Uint32(payload[8:]); got != 1 {
		t.Fatalf("np = %d", got)
	}
	want := 16 + pad4(2) + 16 + pad4(2) + 8
	if len(payload) != want {
		t.Fatalf("len = %d, want %d", len(payload), want)
	}
	if got := le.Uint16(payload[16:]); got != 2 {
		t.Fatalf("bind slot = %d", got)
	}
	if payload[20] != 1 || payload[35] != 16 {
		t.Fatalf("token bytes: %x", payload[20:36])
	}
	if got := le.Uint16(payload[36:]); got != 2 {
		t.Fatalf("paint slot = %d", got)
	}
	if got := le.Uint32(payload[40:]); got != 12345 {
		t.Fatalf("paint idx = %d", got)
	}
	if got := le.Uint32(payload[44:]); got != RGBA(1, 2, 3) {
		t.Fatalf("paint color = %x", got)
	}
}

func TestPackedRGB(t *testing.T) {
	cases := []struct {
		in   uint32
		want uint32
	}{
		{0xFF0000, RGBA(255, 0, 0)},
		{0x00FF00, RGBA(0, 255, 0)},
		{0x0000FF, RGBA(0, 0, 255)},
		{0x123456, RGBA(0x12, 0x34, 0x56)},
	}
	for _, c := range cases {
		if got := PackedRGB(c.in); got != c.want {
			t.Fatalf("PackedRGB(%06x) = %08x, want %08x", c.in, got, c.want)
		}
	}
}

func TestParseTick(t *testing.T) {
	const r = 1
	const a = 2*r*r + 2*r + 1
	nb, nr, nk, ns := 1, 2, 1, 1
	payload := make([]byte, 0, 256)
	hdr := make([]byte, 32)
	hdr[0], hdr[1] = MsgTick, 1
	binary.LittleEndian.PutUint16(hdr[2:], r)
	binary.LittleEndian.PutUint32(hdr[4:], uint32(nr))
	binary.LittleEndian.PutUint64(hdr[8:], 77)
	binary.LittleEndian.PutUint32(hdr[16:], uint32(nb))
	binary.LittleEndian.PutUint32(hdr[20:], uint32(nk))
	binary.LittleEndian.PutUint32(hdr[24:], uint32(ns))
	payload = append(payload, hdr...)
	payload = binary.LittleEndian.AppendUint64(payload, 1234)
	payload = binary.LittleEndian.AppendUint32(payload, 42)
	payload = binary.LittleEndian.AppendUint16(payload, 3)
	payload = append(payload, 0, 0)
	payload = append(payload, StatusOK, StatusCooling, 0, 0)
	payload = binary.LittleEndian.AppendUint32(payload, 0)
	payload = binary.LittleEndian.AppendUint32(payload, 5000)
	payload = binary.LittleEndian.AppendUint32(payload, 42)
	for i := 0; i < a; i++ {
		payload = binary.LittleEndian.AppendUint32(payload, uint32(100+i))
	}
	payload = binary.LittleEndian.AppendUint16(payload, 7)
	payload = append(payload, 0, 0)

	tick, err := ParseTick(payload)
	if err != nil {
		t.Fatal(err)
	}
	if tick.TickNo != 77 || tick.R != r {
		t.Fatalf("tick=%d r=%d", tick.TickNo, tick.R)
	}
	if len(tick.Results) != 2 || tick.Results[0].Status != StatusOK || tick.Results[1].Value != 5000 {
		t.Fatalf("results %+v", tick.Results)
	}
	if len(tick.Brushes) != 1 || tick.Brushes[0].Slot != 3 || tick.Brushes[0].Idx != 42 || !tick.Brushes[0].HasOne {
		t.Fatalf("brushes %+v", tick.Brushes)
	}
	if len(tick.Sonars) != 1 || tick.Sonars[0].Center != 42 || len(tick.Sonars[0].Colors) != a {
		t.Fatalf("sonars %+v", tick.Sonars)
	}
	if len(tick.Lost) != 1 || tick.Lost[0] != 7 {
		t.Fatalf("lost %+v", tick.Lost)
	}
}

func TestParseSnapshotAndPublic(t *testing.T) {
	// 2x2 snapshot, codec 1.
	w, h := 2, 2
	n := w * h
	colors := []uint32{RGBA(255, 0, 0), RGBA(0, 255, 0), RGBA(0, 0, 255), RGBA(9, 9, 9)}
	l1 := []uint32{0, RGBA(1, 1, 1), 0, 0}
	l2 := []uint32{0, 0, RGBA(2, 2, 2), 0}
	p := make([]byte, 16)
	p[0], p[1], p[2] = MsgSnapshot, 1, 1
	binary.LittleEndian.PutUint16(p[4:], uint16(w))
	binary.LittleEndian.PutUint16(p[6:], uint16(h))
	binary.LittleEndian.PutUint64(p[8:], 50)
	for _, c := range colors {
		p = binary.LittleEndian.AppendUint32(p, c)
	}
	for _, c := range l1 {
		p = binary.LittleEndian.AppendUint32(p, c)
	}
	for _, c := range l2 {
		p = binary.LittleEndian.AppendUint32(p, c)
	}
	snap, err := ParseSnapshot(p)
	if err != nil {
		t.Fatal(err)
	}
	if snap.W != w || snap.Version != 50 || len(snap.Colors) != n || len(snap.L1) != n {
		t.Fatalf("snapshot %+v", snap)
	}
	b := NewBoard(w, h)
	b.ApplySnapshot(snap)
	if c, ok := b.Belief(0); !ok || c != colors[0] {
		t.Fatalf("belief0 %x %v", c, ok)
	}

	// Public with one segment: keys 0,1,2 (all pixels) at tick 55.
	// pixel0 -> new colour C, pixel1 -> l1 (which is colour[1]? set explicitly), pixel2 -> unchanged.
	newC := RGBA(200, 100, 50)
	pp := make([]byte, 36)
	pp[0], pp[1] = MsgPublic, 1
	binary.LittleEndian.PutUint16(pp[2:], 32)
	binary.LittleEndian.PutUint32(pp[4:], 3) // n
	binary.LittleEndian.PutUint64(pp[8:], 50)
	binary.LittleEndian.PutUint64(pp[16:], 55)
	binary.LittleEndian.PutUint32(pp[24:], 1) // m
	binary.LittleEndian.PutUint32(pp[28:], 0) // e
	binary.LittleEndian.PutUint32(pp[32:], 0) // order
	pp = binary.LittleEndian.AppendUint32(pp, 5)
	pp = binary.LittleEndian.AppendUint32(pp, 3)
	pp = append(pp, 0, 1, 1, 0) // deltas 0,1,1 padded
	for _, c := range []uint32{newC, 0, 2} {
		pp = binary.LittleEndian.AppendUint32(pp, c)
	}
	pub, err := ParsePublic(pp)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.ApplyPublic(pub); err != nil {
		t.Fatal(err)
	}
	if b.Version != 55 {
		t.Fatalf("version %d", b.Version)
	}
	if got := b.pub[0]; got != newC {
		t.Fatalf("pub0 %x", got)
	}
	if got := b.pub[1]; got != l1[1] {
		t.Fatalf("pub1 %x want l1 %x", got, l1[1])
	}
	if got := b.pub[2]; got != colors[2] {
		t.Fatalf("pub2 %x", got)
	}
}

func TestObservationMonotonic(t *testing.T) {
	b := NewBoard(2, 2)
	snap := &Snapshot{W: 2, H: 2, Version: 10, Colors: []uint32{RGBA(1, 1, 1), RGBA(1, 1, 1), RGBA(1, 1, 1), RGBA(1, 1, 1)}}
	b.ApplySnapshot(snap)
	// Fresh sonar at tick 20 wins.
	b.ApplySonar(&Tick{TickNo: 20, R: 0, Sonars: []Sonar{{Center: 0, Colors: []uint32{RGBA(9, 9, 9)}}}})
	// Older public data must not overwrite it.
	b.applyObs(0, RGBA(1, 1, 1), 15)
	if c, _ := b.Belief(0); c != RGBA(9, 9, 9) {
		t.Fatalf("belief0 %x", c)
	}
	// Newer public data wins.
	b.applyObs(0, RGBA(3, 3, 3), 30)
	if c, _ := b.Belief(0); c != RGBA(3, 3, 3) {
		t.Fatalf("belief0 %x", c)
	}
}

func TestHilbert(t *testing.T) {
	pow := 2
	want := [4][4]uint32{
		{0, 1, 14, 15},
		{3, 2, 13, 12},
		{4, 7, 8, 11},
		{5, 6, 9, 10},
	}
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			if got := hilbertXY(uint32(x), uint32(y), pow); got != want[y][x] {
				t.Fatalf("hilbert(%d,%d) = %d, want %d", x, y, got, want[y][x])
			}
		}
	}
}

func TestBuildTargetOrdering(t *testing.T) {
	tgt := BuildTarget(8, 8, func(x, y int) (uint32, bool) {
		return RGBA(uint8(x), uint8(y), 0), x < 4 && y < 4
	})
	if tgt.Len() != 16 {
		t.Fatalf("len %d", tgt.Len())
	}
	seen := map[uint32]bool{}
	for _, idx := range tgt.Idx {
		if seen[idx] {
			t.Fatalf("duplicate %d", idx)
		}
		seen[idx] = true
	}
	// Adjacent Hilbert positions of the 4x4 block must be adjacent pixels
	// (Manhattan distance 1) for all but the chunk boundaries.
	for i := 1; i < tgt.Len(); i++ {
		if manhattan(tgt.Idx[i-1], tgt.Idx[i], 8) != 1 {
			t.Fatalf("jump at %d: %d -> %d", i, tgt.Idx[i-1], tgt.Idx[i])
		}
	}
}
