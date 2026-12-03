// Package pb implements the ikapb 2027 protocol (see docs/protocol.md).
package pb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// Message types.
const (
	MsgBatch    = 0x01
	MsgTick     = 0x81
	MsgPublic   = 0x82
	MsgSnapshot = 0x83
	MsgRules    = 0x84
)

// Result codes.
const (
	StatusOK       = 0
	StatusCooling  = 1
	StatusNoToken  = 2
	StatusBadToken = 3
	StatusBanned   = 4
	StatusClosed   = 5
	StatusIPLimit  = 6
)

// StatusName returns a human readable result code.
func StatusName(s uint8) string {
	switch s {
	case StatusOK:
		return "OK"
	case StatusCooling:
		return "COOLING"
	case StatusNoToken:
		return "NO_PAINT_TOKEN"
	case StatusBadToken:
		return "BAD_PAINT_TOKEN"
	case StatusBanned:
		return "BANNED"
	case StatusClosed:
		return "CLOSED"
	case StatusIPLimit:
		return "IP_LIMIT"
	}
	return fmt.Sprintf("STATUS_%d", s)
}

// RGBA builds a protocol colour (memory order R, G, B, A) from 8-bit components.
func RGBA(r, g, b uint8) uint32 {
	return uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xFF000000
}

// PackedRGB converts a "#rrggbb" packed value to a protocol colour.
func PackedRGB(v uint32) uint32 {
	return (v>>16)&0xFF | ((v>>8)&0xFF)<<8 | (v&0xFF)<<16 | 0xFF000000
}

func pad4(n int) int { return (n + 3) &^ 3 }

var (
	encOnce sync.Once
	encoder *zstd.Encoder
	decOnce sync.Once
	decoder *zstd.Decoder
)

func zstdEncoder() *zstd.Encoder {
	encOnce.Do(func() {
		// Fastest keeps the CPU cost low on a small VPS; frames stay well below
		// the 8 MiB window limit for our payload sizes.
		encoder, _ = zstd.NewWriter(nil,
			zstd.WithEncoderLevel(zstd.SpeedFastest),
			zstd.WithEncoderConcurrency(1),
			zstd.WithWindowSize(1<<23),
		)
	})
	return encoder
}

func zstdDecoder() *zstd.Decoder {
	decOnce.Do(func() {
		decoder, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	})
	return decoder
}

// Compress wraps a payload in exactly one zstd frame.
func Compress(payload []byte) []byte {
	return zstdEncoder().EncodeAll(payload, nil)
}

// Decompress expands exactly one zstd frame.
func Decompress(frame []byte) ([]byte, error) {
	if len(frame) == 0 {
		return nil, errors.New("empty frame")
	}
	out, err := zstdDecoder().DecodeAll(frame, nil)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("empty payload")
	}
	return out, nil
}

// Bind binds a paint token to a slot.
type Bind struct {
	Slot  uint16
	Token [16]byte
}

// Paint is one painting request.
type Paint struct {
	Slot  uint16
	Idx   uint32
	Color uint32
}

// EncodeBatch builds the binary BATCH payload, then compresses it.
func EncodeBatch(binds []Bind, paints []Paint) []byte {
	nb, np := len(binds), len(paints)
	buf := make([]byte, 0, 16+pad4(2*nb)+16*nb+pad4(2*np)+8*np)
	buf = append(buf, MsgBatch, 1, 0, 0)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(nb))
	buf = binary.LittleEndian.AppendUint32(buf, uint32(np))
	buf = binary.LittleEndian.AppendUint32(buf, 0)
	for _, b := range binds {
		buf = binary.LittleEndian.AppendUint16(buf, b.Slot)
	}
	buf = padColumn(buf, 2*nb)
	for _, b := range binds {
		buf = append(buf, b.Token[:]...)
	}
	for _, p := range paints {
		buf = binary.LittleEndian.AppendUint16(buf, p.Slot)
	}
	buf = padColumn(buf, 2*np)
	for _, p := range paints {
		buf = binary.LittleEndian.AppendUint32(buf, p.Idx)
	}
	for _, p := range paints {
		buf = binary.LittleEndian.AppendUint32(buf, p.Color)
	}
	return Compress(buf)
}

// padColumn appends zero bytes so a column of colLen bytes becomes 4-aligned.
func padColumn(buf []byte, colLen int) []byte {
	for i := colLen; i < pad4(colLen); i++ {
		buf = append(buf, 0)
	}
	return buf
}

// Rules mirrors the RULES payload.
type Rules struct {
	W, H            int
	R               int
	TPS             uint32
	C0Us            uint64
	KUs             uint64
	PublicDelayMs   uint64
	PublicPeriodMs  uint64
	EventStartMs    uint64
	EventEndMs      uint64
	MaxSlots        uint32
	MaxPaints       uint32
	MsgRate         uint32
	MsgBurst        uint32
	MaxMessageBytes uint32
	MaxPayloadBytes uint32
	ServerUs        uint64
}

// Strict reports whether the server runs the official 2027 rules: a 10 s base
// cooldown, 1 s per pixel of brush travel and a 10 minute public delay. The
// test server uses much faster values, so the two regimes need different
// strategy pacing.
func (r *Rules) Strict() bool {
	return r.C0Us >= 5_000_000 || r.PublicDelayMs >= 300_000
}

// PixelsPerToken rescales a test-regime token capacity for this server. One
// paint at adjacent distance takes 1.1 s on the test server and 11 s with the
// official rules, so the same number of tokens covers about a tenth of the
// pixels during the event.
func (r *Rules) PixelsPerToken(base int) int {
	if base <= 0 {
		return base
	}
	den := r.C0Us + r.KUs
	if den == 0 {
		return base
	}
	v := float64(base) * 1_100_000 / float64(den)
	if v < 4 {
		return 4
	}
	return int(v + 0.5)
}

// ParseRules decodes a RULES payload.
func ParseRules(p []byte) (*Rules, error) {
	if len(p) < 96 || p[0] != MsgRules {
		return nil, fmt.Errorf("bad RULES payload (%d bytes)", len(p))
	}
	le := binary.LittleEndian
	return &Rules{
		W:               int(le.Uint16(p[4:])),
		H:               int(le.Uint16(p[6:])),
		R:               int(le.Uint16(p[8:])),
		TPS:             le.Uint32(p[12:]),
		C0Us:            le.Uint64(p[16:]),
		KUs:             le.Uint64(p[24:]),
		PublicDelayMs:   le.Uint64(p[32:]),
		PublicPeriodMs:  le.Uint64(p[40:]),
		EventStartMs:    le.Uint64(p[48:]),
		EventEndMs:      le.Uint64(p[56:]),
		MaxSlots:        le.Uint32(p[64:]),
		MaxPaints:       le.Uint32(p[68:]),
		MsgRate:         le.Uint32(p[72:]),
		MsgBurst:        le.Uint32(p[76:]),
		MaxMessageBytes: le.Uint32(p[80:]),
		MaxPayloadBytes: le.Uint32(p[84:]),
		ServerUs:        le.Uint64(p[88:]),
	}, nil
}

// Snapshot is a full public board image.
type Snapshot struct {
	W, H    int
	Version uint64
	Colors  []uint32
	L1, L2  []uint32
}

// ParseSnapshot decodes codec 0 and codec 1 SNAPSHOT payloads.
func ParseSnapshot(p []byte) (*Snapshot, error) {
	if len(p) < 16 || p[0] != MsgSnapshot {
		return nil, fmt.Errorf("bad SNAPSHOT payload")
	}
	codec := p[2]
	le := binary.LittleEndian
	w := int(le.Uint16(p[4:]))
	h := int(le.Uint16(p[6:]))
	n := w * h
	ver := le.Uint64(p[8:])
	if n <= 0 || w > 65535 || h > 65535 {
		return nil, fmt.Errorf("bad SNAPSHOT size %dx%d", w, h)
	}
	var need int
	switch codec {
	case 0:
		need = 16 + 4*n
	case 1:
		need = 16 + 12*n
	default:
		return nil, fmt.Errorf("unknown SNAPSHOT codec %d", codec)
	}
	if len(p) < need {
		return nil, fmt.Errorf("short SNAPSHOT: %d < %d", len(p), need)
	}
	colors := make([]uint32, n)
	copy(colors, u32s(p[16:], n))
	s := &Snapshot{W: w, H: h, Version: ver, Colors: colors}
	if codec == 1 {
		s.L1 = append([]uint32(nil), u32s(p[16+4*n:], n)...)
		s.L2 = append([]uint32(nil), u32s(p[16+8*n:], n)...)
	}
	return s, nil
}

func u32s(p []byte, n int) []uint32 {
	out := make([]uint32, n)
	for i := 0; i < n; i++ {
		out[i] = binary.LittleEndian.Uint32(p[4*i:])
	}
	return out
}

// Public is one PUBLIC increment message.
type Public struct {
	P        uint16
	N        uint32
	From, To uint64
	SegTick  []uint32
	SegN     []uint32
	DSmall   []uint8
	DBig     []uint32
	Colors   []uint32
	Order    uint32
}

// ParsePublic decodes a PUBLIC payload.
func ParsePublic(p []byte) (*Public, error) {
	if len(p) < 36 || p[0] != MsgPublic {
		return nil, fmt.Errorf("bad PUBLIC payload")
	}
	le := binary.LittleEndian
	m := le.Uint32(p[24:])
	e := le.Uint32(p[28:])
	n := le.Uint32(p[4:])
	need := 36 + 8*int(m) + pad4(int(n)) + 4*int(e) + 4*int(n)
	if len(p) < need {
		return nil, fmt.Errorf("short PUBLIC: %d < %d", len(p), need)
	}
	pub := &Public{
		P:       le.Uint16(p[2:]),
		N:       n,
		From:    le.Uint64(p[8:]),
		To:      le.Uint64(p[16:]),
		Order:   le.Uint32(p[32:]),
		SegTick: make([]uint32, m),
		SegN:    make([]uint32, m),
		DSmall:  make([]uint8, n),
		DBig:    make([]uint32, e),
		Colors:  make([]uint32, n),
	}
	off := 36
	for i := range pub.SegTick {
		pub.SegTick[i] = le.Uint32(p[off:])
		off += 4
	}
	for i := range pub.SegN {
		pub.SegN[i] = le.Uint32(p[off:])
		off += 4
	}
	copy(pub.DSmall, p[off:])
	off += pad4(int(n))
	for i := range pub.DBig {
		pub.DBig[i] = le.Uint32(p[off:])
		off += 4
	}
	for i := range pub.Colors {
		pub.Colors[i] = le.Uint32(p[off:])
		off += 4
	}
	return pub, nil
}

// Result is one TICK result entry.
type Result struct {
	Status uint8
	Value  uint32
}

// BrushEntry is the authoritative brush of a bound slot.
type BrushEntry struct {
	Slot   uint16
	Idx    uint32
	T      uint64
	HasOne bool
}

// Sonar is one sonar snapshot around a painted pixel.
type Sonar struct {
	Center uint32
	Colors []uint32
}

// Tick is a decoded TICK message.
type Tick struct {
	R       int
	TickNo  uint64
	Results []Result
	Brushes []BrushEntry
	Sonars  []Sonar
	Lost    []uint16
}

// ParseTick decodes a TICK payload.
func ParseTick(p []byte) (*Tick, error) {
	if len(p) < 32 || p[0] != MsgTick {
		return nil, fmt.Errorf("bad TICK payload")
	}
	le := binary.LittleEndian
	r := int(le.Uint16(p[2:]))
	nr := int(le.Uint32(p[4:]))
	nb := int(le.Uint32(p[16:]))
	nk := int(le.Uint32(p[20:]))
	ns := int(le.Uint32(p[24:]))
	a := 2*r*r + 2*r + 1
	need := 32 + 12*nb + pad4(2*nb) + pad4(nr) + 4*nr + 4*nk + 4*nk*a + pad4(2*ns)
	if len(p) < need {
		return nil, fmt.Errorf("short TICK: %d < %d", len(p), need)
	}
	t := &Tick{R: r, TickNo: le.Uint64(p[8:])}
	brushT := p[32:]
	off := 32 + 8*nb
	brushIdx := p[off:]
	off += 4 * nb
	brushSlot := p[off:]
	off += pad4(2 * nb)
	status := p[off:]
	off += pad4(nr)
	value := p[off:]
	off += 4 * nr
	sonarIdx := p[off:]
	off += 4 * nk
	sonarColor := p[off:]
	off += 4 * nk * a
	lost := p[off:]

	t.Results = make([]Result, nr)
	for i := 0; i < nr; i++ {
		t.Results[i] = Result{Status: status[i], Value: le.Uint32(value[4*i:])}
	}
	t.Brushes = make([]BrushEntry, nb)
	for i := 0; i < nb; i++ {
		tt := le.Uint64(brushT[8*i:])
		t.Brushes[i] = BrushEntry{
			Slot:   le.Uint16(brushSlot[2*i:]),
			Idx:    le.Uint32(brushIdx[4*i:]),
			T:      tt,
			HasOne: tt != 0,
		}
	}
	t.Sonars = make([]Sonar, nk)
	for i := 0; i < nk; i++ {
		colors := make([]uint32, a)
		copy(colors, u32s(sonarColor[4*a*i:], a))
		t.Sonars[i] = Sonar{Center: le.Uint32(sonarIdx[4*i:]), Colors: colors}
	}
	t.Lost = make([]uint16, ns)
	for i := 0; i < ns; i++ {
		t.Lost[i] = le.Uint16(lost[2*i:])
	}
	return t, nil
}

// DiamondOffsets returns the sonar cell offsets (dy, dx) in wire order.
// Results are cached per radius: TICK arrives up to tps times a second and the
// offsets only depend on the radius.
func DiamondOffsets(r int) [][2]int {
	if r < 0 {
		r = 0
	}
	sonarOffsetsMu.Lock()
	defer sonarOffsetsMu.Unlock()
	if sonarOffsets == nil {
		sonarOffsets = make(map[int][][2]int, 8)
	}
	if off, ok := sonarOffsets[r]; ok {
		return off
	}
	out := make([][2]int, 0, 2*r*r+2*r+1)
	for dy := -r; dy <= r; dy++ {
		span := r - abs(dy)
		for dx := -span; dx <= span; dx++ {
			out = append(out, [2]int{dy, dx})
		}
	}
	sonarOffsets[r] = out
	return out
}

var (
	sonarOffsetsMu sync.Mutex
	sonarOffsets   map[int][][2]int
)

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
