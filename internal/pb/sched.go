package pb

import "math"

// Token is one paint token bound to a slot.
type Token struct {
	Slot        uint16
	Secret      [16]byte
	UID         uint32
	FromKey     bool // obtained by exchanging a Luogu access key
	Bound       bool
	BindPending bool
	NextBind    uint64 // server time of the next bind retry
	HasBrush    bool
	BrushIdx    uint32
	BrushT      uint64 // server UNIX microseconds of the last accepted paint
	NotBefore   uint64 // server time before which any paint is pointless (COOLING)
	Pending     int    // outstanding paint records

	ChunkStart, ChunkEnd int
	// Background work is dealt round-robin in fixed blocks of ChunkBlock
	// entries, ChunkStride apart, so every token takes part in darkening the
	// ring right around the logo instead of a single token owning it.
	ChunkBlock, ChunkStride int
	LayerStart, LayerEnd    int // the layer this token is allowed to repair globally
}

// chunkIter walks a token's chunk. A contiguous chunk is one range; a block
// chunk skips the entries owned by the other background tokens.
type chunkIter struct {
	pos               int
	blockStart, limit int
	blockLen, stride  int
	blocked           bool
}

func (tk *Token) chunkIter() chunkIter {
	it := chunkIter{pos: tk.ChunkStart, blockStart: tk.ChunkStart, limit: tk.ChunkEnd}
	if tk.ChunkStride > 0 && tk.ChunkBlock > 0 {
		it.blocked = true
		it.blockLen = tk.ChunkBlock
		it.stride = tk.ChunkStride
	}
	return it
}

func (it *chunkIter) next() (int, bool) {
	if it.blocked {
		for {
			if it.pos < it.blockStart+it.blockLen && it.pos < it.limit {
				p := it.pos
				it.pos++
				return p, true
			}
			it.blockStart += it.stride
			if it.blockStart >= it.limit {
				return 0, false
			}
			it.pos = it.blockStart
		}
	}
	if it.pos >= it.limit {
		return 0, false
	}
	p := it.pos
	it.pos++
	return p, true
}

// Engine schedules near-optimal paints for a set of tokens.
//
// The foreground layer is ordered along a Hilbert curve and cut into one
// contiguous chunk per token, so every token works in a compact area and rarely
// pays the distance penalty. The background layer is ordered in rings around
// the foreground and dealt out in round-robin blocks, so all tokens share the
// work of darkening the silhouette's surroundings. Once a chunk is clean a
// token joins an auction that repairs known-wrong pixels inside its own layer,
// choosing the cheapest one (base cooldown + distance) first.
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
			tk.ChunkBlock, tk.ChunkStride = 0, 0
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
	bc := n - fq
	// 128-entry blocks stay a compact arc of one ring, yet are small enough
	// that every background token owns a piece of the rings right around the
	// logo. With contiguous slices a single token would own that whole area and
	// the silhouette would creep in at one token's pace. Very small backgrounds
	// shrink the block so every token still gets a share.
	const maxBgBlock = 128
	bgN := e.T.Len() - fgN
	bgBlock := maxBgBlock
	if bc > 0 && bgN < bc*maxBgBlock {
		bgBlock = (bgN + bc - 1) / bc
		if bgBlock < 1 {
			bgBlock = 1
		}
	}
	for i, tk := range e.Tokens {
		if i < fq {
			tk.ChunkStart = i * fgN / fq
			tk.ChunkEnd = (i + 1) * fgN / fq
			tk.ChunkBlock, tk.ChunkStride = 0, 0
			tk.LayerStart, tk.LayerEnd = 0, fgN
			continue
		}
		k := i - fq
		tk.ChunkStart = fgN + k*bgBlock
		tk.ChunkEnd = e.T.Len()
		tk.ChunkBlock, tk.ChunkStride = bgBlock, bc*bgBlock
		tk.LayerStart, tk.LayerEnd = fgN, e.T.Len()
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
// bot) and repartitions the target. A changed set may keep the same length, so
// force the quota check instead of relying on the count.
func (e *Engine) SetTokens(tokens []*Token) {
	e.Tokens = tokens
	e.lastN = -1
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
	it := tk.chunkIter()
	if tk.HasBrush {
		bestPos := int32(-1)
		bestDist := 0
		for pos, ok := it.next(); ok; pos, ok = it.next() {
			idx := e.T.Idx[pos]
			if e.pendingUntil[idx] > nowUs {
				continue
			}
			if !e.needsPixel(pos) {
				continue
			}
			d := manhattan(tk.BrushIdx, idx, e.T.W)
			if bestPos < 0 || d < bestDist {
				bestPos, bestDist = int32(pos), d
			}
		}
		if bestPos >= 0 {
			return bestPos, true
		}
	} else {
		for pos, ok := it.next(); ok; pos, ok = it.next() {
			idx := e.T.Idx[pos]
			if e.pendingUntil[idx] > nowUs {
				continue
			}
			if !e.needsPixel(pos) {
				continue
			}
			return int32(pos), true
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

// needsPixel reports whether pos still needs a stroke. A pixel that already
// shows the wanted colour is considered done even on the foreground layer: on
// a white canvas the white pattern is already visible, so repainting it only
// wastes tokens. The black halo built around the pattern is what keeps that
// canvas-provided pattern from bleeding into the background.
func (e *Engine) needsPixel(pos int) bool {
	idx := e.T.Idx[pos]
	want := e.T.Colors[pos]
	c, known := e.B.Belief(idx)
	return !known || c != want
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
