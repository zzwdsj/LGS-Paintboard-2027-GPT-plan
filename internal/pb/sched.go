package pb

import "math"

// Token is one paint token bound to a slot.
type Token struct {
	Slot        uint16
	Secret      [16]byte
	UID         uint32
	Bound       bool
	BindPending bool
	NextBind    uint64 // server time of the next bind retry
	HasBrush    bool
	BrushIdx    uint32
	BrushT      uint64 // server UNIX microseconds of the last accepted paint
	NotBefore   uint64 // server time before which any paint is pointless (COOLING)
	Pending     int    // outstanding paint records

	ChunkStart, ChunkEnd int
}

// Engine schedules near-optimal paints for a set of tokens.
//
// The target pixels are ordered along a Hilbert curve and cut into one
// contiguous chunk per token, so every token works in a compact area and rarely
// pays the distance penalty. Once a chunk is clean a token joins a global
// auction that repairs known-wrong pixels, choosing the cheapest one
// (base cooldown + distance) first.
//
// A layered target is painted in two phases: the foreground logo first, then
// the background once every logo pixel is known to be correct.
type Engine struct {
	T      *Target
	B      *Board
	Tokens []*Token
	Rules  *Rules

	phase        int
	pendingUntil []uint64
	PaintsOK     uint64
	PaintsReject uint64
}

// NewEngine assigns equal chunks to the tokens.
func NewEngine(t *Target, b *Board, tokens []*Token, rules *Rules) *Engine {
	e := &Engine{T: t, B: b, Tokens: tokens, Rules: rules}
	e.pendingUntil = make([]uint64, t.W*t.H)
	e.Repartition()
	return e
}

// Repartition cuts the active phase into one contiguous Hilbert-ordered chunk
// per token. Call it after the token set changes.
func (e *Engine) Repartition() {
	n := e.activeEnd()
	for i, tk := range e.Tokens {
		tk.ChunkStart = i * n / len(e.Tokens)
		tk.ChunkEnd = (i + 1) * n / len(e.Tokens)
	}
}

// SetTarget swaps in a target placed at a new offset and restarts from the
// foreground phase.
func (e *Engine) SetTarget(t *Target) {
	e.T = t
	e.phase = 0
	e.pendingUntil = make([]uint64, t.W*t.H)
	e.Repartition()
}

// Phase reports 0 while the foreground is being painted, 1 for the background.
func (e *Engine) Phase() int { return e.phase }

// ObserveSonar feeds live token observations into the board before they are
// applied. A pixel we believed correct that the sonar now reports as a
// different colour has been overwritten by somebody else; that is the token
// "field survey" signal used for placement decisions.
func (e *Engine) ObserveSonar(t *Tick) {
	if e.T == nil || e.B == nil || e.activeEnd() == 0 {
		return
	}
	end := e.activeEnd()
	off := DiamondOffsets(t.R)
	for _, s := range t.Sonars {
		cx, cy := int(s.Center)%e.T.W, int(s.Center)/e.T.W
		for j, d := range off {
			if j >= len(s.Colors) {
				break
			}
			x, y := cx+d[1], cy+d[0]
			if x < 0 || y < 0 || x >= e.T.W || y >= e.T.H {
				continue
			}
			idx := uint32(y*e.T.W + x)
			pos := int(e.T.Pos[idx])
			if pos < 0 || pos >= end {
				continue
			}
			col := s.Colors[j]
			if col == 0 {
				continue
			}
			want := e.T.Colors[pos]
			cur, known := e.B.Belief(idx)
			if !known || cur != want {
				continue // never painted by us, so not an overwrite
			}
			e.B.noteLive(idx, col == want)
		}
	}
}

// activeEnd is the exclusive end of the phase currently being painted.
func (e *Engine) activeEnd() int {
	if e.phase == 0 && e.T.PhaseEnd > 0 {
		return e.T.PhaseEnd
	}
	return e.T.Len()
}

// advanceIfDone switches from the foreground to the background once every
// foreground pixel is known to be correct.
func (e *Engine) advanceIfDone() {
	if e.phase != 0 || e.T.PhaseEnd <= 0 {
		return
	}
	for pos := 0; pos < e.T.PhaseEnd; pos++ {
		if e.needsPixel(e.T.Idx[pos], e.T.Colors[pos]) {
			return
		}
	}
	e.phase = 1
	e.Repartition()
}

// SetTokens replaces the token list (which may have been reallocated by the
// bot) and repartitions the target.
func (e *Engine) SetTokens(tokens []*Token) {
	e.Tokens = tokens
	e.Repartition()
}

// Step returns the paints that should be sent right now (server time nowUs).
func (e *Engine) Step(nowUs uint64) []Paint {
	e.advanceIfDone()
	var out []Paint
	for _, tk := range e.Tokens {
		if !tk.Bound || tk.Pending > 0 {
			continue
		}
		pos, ok := e.choose(tk, nowUs)
		if !ok {
			continue
		}
		idx := e.T.Idx[pos]
		if tk.HasBrush {
			d := manhattan(tk.BrushIdx, idx, e.T.W)
			ready := tk.BrushT + e.Rules.C0Us + e.Rules.KUs*uint64(d)
			if ready < tk.NotBefore {
				ready = tk.NotBefore
			}
			if nowUs < ready {
				continue
			}
		}
		out = append(out, Paint{Slot: tk.Slot, Idx: idx, Color: e.T.Colors[pos]})
		tk.Pending++
		e.pendingUntil[idx] = nowUs + e.Rules.C0Us
	}
	return out
}

// choose picks the next pixel for a token: the closest missing pixel in its own
// chunk, then the globally cheapest known-wrong pixel.
func (e *Engine) choose(tk *Token, nowUs uint64) (int32, bool) {
	if tk.ChunkStart < tk.ChunkEnd {
		bestPos := int32(-1)
		bestDist := 0
		for pos := tk.ChunkStart; pos < tk.ChunkEnd; pos++ {
			idx := e.T.Idx[pos]
			if e.pendingUntil[idx] > nowUs {
				continue
			}
			if !e.needsPixel(idx, e.T.Colors[pos]) {
				continue
			}
			if !tk.HasBrush {
				return int32(pos), true
			}
			d := manhattan(tk.BrushIdx, idx, e.T.W)
			if bestPos < 0 || d < bestDist {
				bestPos, bestDist = int32(pos), d
			}
		}
		if bestPos >= 0 {
			return bestPos, true
		}
	}
	bestPos := int32(-1)
	bestCost := uint64(math.MaxUint64)
	for pos := 0; pos < e.activeEnd(); pos++ {
		idx := e.T.Idx[pos]
		if e.pendingUntil[idx] > nowUs {
			continue
		}
		c, known := e.B.Belief(idx)
		if !known || c == e.T.Colors[pos] {
			continue
		}
		cost := e.Rules.C0Us
		if tk.HasBrush {
			cost += e.Rules.KUs * uint64(manhattan(tk.BrushIdx, idx, e.T.W))
		}
		if cost < bestCost {
			bestCost = cost
			bestPos = int32(pos)
		}
	}
	if bestPos < 0 {
		return -1, false
	}
	return bestPos, true
}

func (e *Engine) needsPixel(idx, want uint32) bool {
	c, known := e.B.Belief(idx)
	return !known || c != want
}

// OnOK/OnReject update counters and pending bookkeeping.
func (e *Engine) OnResult(tk *Token, status uint8, value uint32, nowUs uint64) {
	switch status {
	case StatusOK:
		e.PaintsOK++
	case StatusCooling:
		e.PaintsReject++
		wake := nowUs + uint64(value)
		if wake > tk.NotBefore {
			tk.NotBefore = wake
		}
	default:
		e.PaintsReject++
	}
	if tk.Pending > 0 {
		tk.Pending--
	}
}

func manhattan(a, b uint32, w int) int {
	ax, ay := int(a)%w, int(a)/w
	bx, by := int(b)%w, int(b)/w
	return abs(ax-bx) + abs(ay-by)
}
