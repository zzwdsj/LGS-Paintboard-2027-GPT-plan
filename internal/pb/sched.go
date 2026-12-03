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
	LayerStart, LayerEnd int // the layer this token is allowed to repair globally
}

// Engine schedules near-optimal paints for a set of tokens.
//
// The target pixels are ordered along a Hilbert curve and cut into one
// contiguous chunk per token, so every token works in a compact area and rarely
// pays the distance penalty. Once a chunk is clean a token joins an auction
// that repairs known-wrong pixels inside its own layer, choosing the cheapest
// one (base cooldown + distance) first.
//
// A layered target is painted with a moving split: the logo owns every token
// until most of it is covered, then tokens hand over to the background one by
// one while a small crew keeps repairing the logo. The split is recomputed from
// the real progress, so an overwritten logo pulls tokens back automatically.
type Engine struct {
	T      *Target
	B      *Board
	Tokens []*Token
	Rules  *Rules

	pendingUntil []uint64
	attempted    []bool // foreground pixels we actually painted successfully
	fgTokens     int    // tokens currently assigned to the foreground layer
	lastN        int
	PaintsOK     uint64
	PaintsReject uint64
}

// NewEngine assigns equal chunks to the tokens.
func NewEngine(t *Target, b *Board, tokens []*Token, rules *Rules) *Engine {
	e := &Engine{T: t, B: b, Tokens: tokens, Rules: rules}
	e.pendingUntil = make([]uint64, t.W*t.H)
	e.attempted = make([]bool, len(t.Idx))
	e.fgTokens = len(tokens)
	e.lastN = len(tokens)
	e.Repartition()
	return e
}

// layered reports whether the target has a distinct background layer.
func (e *Engine) layered() bool {
	return e.T.PhaseEnd > 0 && e.T.PhaseEnd < e.T.Len()
}

// Repartition slices both layers across the tokens: the first fgTokens work on
// the logo, the rest on the background.
func (e *Engine) Repartition() {
	n := len(e.Tokens)
	if n == 0 {
		return
	}
	fgN := e.T.ForegroundCount()
	if !e.layered() {
		e.fgTokens = n
		for i, tk := range e.Tokens {
			tk.ChunkStart = i * fgN / n
			tk.ChunkEnd = (i + 1) * fgN / n
			tk.LayerStart, tk.LayerEnd = 0, fgN
		}
		return
	}
	fq := e.fgTokens
	if fq < 0 {
		fq = 0
	}
	if fq > n {
		fq = n
	}
	bgN := e.T.Len() - fgN
	for i, tk := range e.Tokens {
		if i < fq {
			tk.ChunkStart = i * fgN / fq
			tk.ChunkEnd = (i + 1) * fgN / fq
			tk.LayerStart, tk.LayerEnd = 0, fgN
		} else {
			k, bc := i-fq, n-fq
			tk.ChunkStart = fgN + k*bgN/bc
			tk.ChunkEnd = fgN + (k+1)*bgN/bc
			tk.LayerStart, tk.LayerEnd = fgN, e.T.Len()
		}
	}
}

// SetTarget swaps in a target placed at a new offset and restarts from the
// foreground layer.
func (e *Engine) SetTarget(t *Target) {
	e.T = t
	e.pendingUntil = make([]uint64, t.W*t.H)
	e.attempted = make([]bool, len(t.Idx))
	e.fgTokens = len(e.Tokens)
	e.lastN = len(e.Tokens)
	e.Repartition()
}

// Phase reports 0 while the logo still owns every token, 1 once the background
// has started receiving tokens.
func (e *Engine) Phase() int {
	if e.T == nil {
		return 0
	}
	e.refreshQuota()
	if e.fgTokens < len(e.Tokens) {
		return 1
	}
	return 0
}

// ForegroundProgress reports how much of the logo we have actually painted.
// Pixels that merely happen to share the canvas colour do not count.
func (e *Engine) ForegroundProgress() (done, total int) {
	if e.T == nil {
		return 0, 0
	}
	total = e.T.ForegroundCount()
	for pos := 0; pos < total; pos++ {
		if !e.needsPixel(pos) {
			done++
		}
	}
	return done, total
}

// desiredFGTokens decides how many tokens the logo keeps. It starts with all of
// them, then hands tokens to the background as the logo fills in. A small crew
// always stays behind to repair overwrites.
func (e *Engine) desiredFGTokens() int {
	n := len(e.Tokens)
	if n == 0 || !e.layered() {
		return n
	}
	fgN := e.T.PhaseEnd
	done := 0
	for pos := 0; pos < fgN; pos++ {
		if !e.needsPixel(pos) {
			done++
		}
	}
	p := float64(done) / float64(fgN)
	const handoff = 0.75
	if p <= handoff {
		return n
	}
	minFg := n / 10
	if n >= 2 && minFg < 1 {
		minFg = 1
	}
	if n < 2 {
		minFg = 0
	}
	frac := (p - handoff) / (1 - handoff)
	fg := n - int(frac*float64(n-minFg))
	if fg < minFg {
		fg = minFg
	}
	if fg > n {
		fg = n
	}
	return fg
}

// refreshQuota recomputes the layer split and repartitions when it changes.
func (e *Engine) refreshQuota() {
	q := e.desiredFGTokens()
	if q == e.fgTokens && len(e.Tokens) == e.lastN {
		return
	}
	e.fgTokens = q
	e.lastN = len(e.Tokens)
	e.Repartition()
}

// ObserveSonar feeds live token observations into the board before they are
// applied. A pixel we actually painted that the sonar now reports as a
// different colour has been overwritten by somebody else; that is the token
// "field survey" signal used for placement decisions.
func (e *Engine) ObserveSonar(t *Tick) {
	if e.T == nil || e.B == nil || e.T.Len() == 0 {
		return
	}
	fgN := e.T.PhaseEnd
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
			if pos < 0 {
				continue
			}
			if e.layered() && pos < fgN && !e.attempted[pos] {
				continue // never painted by us, so not an overwrite
			}
			col := s.Colors[j]
			if col == 0 {
				continue
			}
			want := e.T.Colors[pos]
			cur, known := e.B.Belief(idx)
			if !known || cur != want {
				continue // currently wrong, not an overwrite of our work
			}
			e.B.noteLive(idx, col == want)
		}
	}
}

// SetTokens replaces the token list (which may have been reallocated by the
// bot) and repartitions the target.
func (e *Engine) SetTokens(tokens []*Token) {
	e.Tokens = tokens
	e.refreshQuota()
}

// Step returns the paints that should be sent right now (server time nowUs).
func (e *Engine) Step(nowUs uint64) []Paint {
	e.refreshQuota()
	var out []Paint
	for _, tk := range e.Tokens {
		if !tk.Bound || tk.Pending > 0 {
			continue
		}
		// Cheap early exit before scanning a chunk: a token that is still in
		// its base cooldown cannot paint regardless of where it would go.
		if nowUs < tk.NotBefore {
			continue
		}
		if tk.HasBrush && nowUs < tk.BrushT+e.Rules.C0Us {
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
// chunk, then the globally cheapest known-wrong pixel in its layer.
func (e *Engine) choose(tk *Token, nowUs uint64) (int32, bool) {
	if tk.ChunkStart < tk.ChunkEnd {
		bestPos := int32(-1)
		bestDist := 0
		for pos := tk.ChunkStart; pos < tk.ChunkEnd; pos++ {
			idx := e.T.Idx[pos]
			if e.pendingUntil[idx] > nowUs {
				continue
			}
			if !e.needsPixel(pos) {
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
	start, end := tk.LayerStart, tk.LayerEnd
	if start < 0 {
		start = 0
	}
	if end > e.T.Len() {
		end = e.T.Len()
	}
	for pos := start; pos < end; pos++ {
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

// needsPixel reports whether pos still needs a stroke. A foreground pixel that
// already shows the right colour only counts when we actually painted it: a
// white logo on a white canvas must still be drawn, otherwise the picture's
// outline would drown in the background.
func (e *Engine) needsPixel(pos int) bool {
	idx := e.T.Idx[pos]
	want := e.T.Colors[pos]
	c, known := e.B.Belief(idx)
	if !known || c != want {
		return true
	}
	if e.layered() && pos < e.T.PhaseEnd && !e.attempted[pos] {
		return true
	}
	return false
}

// OnResult updates counters, pending bookkeeping and the record of foreground
// pixels the server actually accepted.
func (e *Engine) OnResult(tk *Token, idx uint32, status uint8, value uint32, nowUs uint64) {
	switch status {
	case StatusOK:
		e.PaintsOK++
		if e.T != nil {
			if pos := int(e.T.Pos[idx]); pos >= 0 && pos < len(e.attempted) {
				e.attempted[pos] = true
			}
		}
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
