package pb

import "math"

const (
	// chunkWindow bounds how many target positions one token inspects per tick.
	// The window advances every tick, so the whole chunk is still swept quickly;
	// only the per-tick cost is capped.
	chunkWindow = 256
)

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
	repairTile           int // cached nearest tile with missing pixels, -1 unknown
	chunkID              int // index into Engine.missChunk
	cursor               int // rotating scan position inside the chunk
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

	// Exact per-layer "missing" counters, maintained through Board.onChange.
	// A pixel counts as missing while it is unknown or shows a different colour,
	// which is exactly what needsPixel reports. They make the steady-state
	// "everything is already correct" check O(1) instead of rescanning the whole
	// canvas for every token.
	wrongFG, knownFG int32
	wrongBG, knownBG int32

	// Per-tile missing counts split by layer, parallel to Board.heat. A token
	// whose chunk is clean falls back to repairing its layer; without a spatial
	// index that means scanning up to 600k pixels per token per tick, so the
	// fallback instead jumps to the nearest tile with missing pixels and scans
	// only that 20x20 block.
	missTileFG []int32
	missTileBG []int32

	// Per-chunk missing counts. posOwner maps a target position to the token
	// that owns it, so a finished chunk can be skipped without scanning it.
	// Together with missTile* this keeps the steady state (picture complete,
	// only stray overwrites left) at a few hundred reads per tick instead of
	// millions.
	missChunk []int32
	posOwner  []uint16
}

// NewEngine assigns equal chunks to the tokens.
func NewEngine(t *Target, b *Board, tokens []*Token, rules *Rules) *Engine {
	e := &Engine{T: t, B: b, Tokens: tokens, Rules: rules}
	// pendingUntil is indexed by target position rather than board pixel: only
	// target pixels can ever be pending, so this spends a fifth of the memory a
	// full-canvas array would while keeping the same O(1) lookup.
	e.pendingUntil = make([]uint64, t.Len())
	e.attempted = make([]bool, len(t.Idx))
	e.fgTokens = len(tokens)
	e.lastN = len(tokens)
	e.Repartition()
	e.Recount()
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
			tk.chunkID = i
			tk.ChunkStart = i * fgN / n
			tk.ChunkEnd = (i + 1) * fgN / n
			tk.LayerStart, tk.LayerEnd = 0, fgN
		}
		e.rebuildChunkIndex()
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
		tk.chunkID = i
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
	e.rebuildChunkIndex()
}

// rebuildChunkIndex maps every target position to the token that owns it and
// recomputes the per-chunk missing counts in a single pass. It runs only when
// the chunks change (a token was added or the layer split moved), never per
// tick.
func (e *Engine) rebuildChunkIndex() {
	n := len(e.Tokens)
	if cap(e.posOwner) < e.T.Len() {
		e.posOwner = make([]uint16, e.T.Len())
	} else {
		e.posOwner = e.posOwner[:e.T.Len()]
	}
	if cap(e.missChunk) < n {
		e.missChunk = make([]int32, n)
	} else {
		e.missChunk = e.missChunk[:n]
	}
	for i := range e.missChunk {
		e.missChunk[i] = 0
	}
	for i, tk := range e.Tokens {
		for pos := tk.ChunkStart; pos < tk.ChunkEnd && pos < len(e.posOwner); pos++ {
			e.posOwner[pos] = uint16(i)
			if e.needsPixel(pos) {
				e.missChunk[i]++
			}
		}
	}
}

// SetTarget swaps in a target placed at a new offset and restarts from the
// foreground layer.
func (e *Engine) SetTarget(t *Target) {
	e.T = t
	e.pendingUntil = make([]uint64, t.Len())
	e.attempted = make([]bool, len(t.Idx))
	e.fgTokens = len(e.Tokens)
	e.lastN = len(e.Tokens)
	e.Repartition()
	e.Recount()
}

// Recount recomputes the wrong-pixel counters and (re)attaches the board hook.
// Call it after a bulk belief replacement such as ApplySnapshot.
func (e *Engine) Recount() {
	if e.T == nil || e.B == nil {
		return
	}
	e.B.onChange = e.onBoardChange
	tw := e.B.heatW
	th := e.B.heatH
	if cap(e.missTileFG) < tw*th {
		e.missTileFG = make([]int32, tw*th)
		e.missTileBG = make([]int32, tw*th)
	} else {
		e.missTileFG = e.missTileFG[:tw*th]
		e.missTileBG = e.missTileBG[:tw*th]
		for i := range e.missTileFG {
			e.missTileFG[i], e.missTileBG[i] = 0, 0
		}
	}
	fgN := e.T.ForegroundCount()
	var kfg, kbg, wfg, wbg int32
	for pos := 0; pos < e.T.Len(); pos++ {
		idx := e.T.Idx[pos]
		ok := e.B.known[idx] && e.B.bel[idx] == e.T.Colors[pos]
		tile := e.B.heatIdx(idx)
		if pos < fgN {
			if e.B.known[idx] {
				kfg++
			}
			if !ok {
				wfg++
				e.missTileFG[tile]++
			}
		} else {
			if e.B.known[idx] {
				kbg++
			}
			if !ok {
				wbg++
				e.missTileBG[tile]++
			}
		}
	}
	e.knownFG, e.knownBG = kfg, kbg
	e.wrongFG, e.wrongBG = wfg, wbg
	// A snapshot replaces every belief at once, so the per-chunk index has to be
	// rebuilt as well.
	e.rebuildChunkIndex()
}

// onBoardChange keeps the wrong-pixel counters in sync with belief updates.
func (e *Engine) onBoardChange(idx uint32, before uint32, beforeKnown bool, after uint32, afterKnown bool) {
	if e.T == nil || int(idx) >= len(e.T.Pos) {
		return
	}
	pos := int(e.T.Pos[idx])
	if pos < 0 {
		return
	}
	fgN := e.T.ForegroundCount()
	if !beforeKnown {
		if pos < fgN {
			e.knownFG++
		} else {
			e.knownBG++
		}
	}
	want := e.T.Colors[pos]
	was := beforeKnown && before == want
	now := afterKnown && after == want
	if was == now {
		return
	}
	if len(e.missTileFG) == 0 {
		return
	}
	tile := e.B.heatIdx(idx)
	if pos < fgN {
		if now {
			e.wrongFG--
			e.missTileFG[tile]--
		} else {
			e.wrongFG++
			e.missTileFG[tile]++
		}
	} else {
		if now {
			e.wrongBG--
			e.missTileBG[tile]--
		} else {
			e.wrongBG++
			e.missTileBG[tile]++
		}
	}
	if len(e.missChunk) > 0 && pos < len(e.posOwner) {
		c := int(e.posOwner[pos])
		if c < len(e.missChunk) {
			if now {
				e.missChunk[c]--
			} else {
				e.missChunk[c]++
			}
		}
	}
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
	done = int(e.knownFG - e.wrongFG)
	if done < 0 {
		done = 0
	}
	if done > total {
		done = total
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
	done := int(e.knownFG - e.wrongFG)
	if done < 0 {
		done = 0
	}
	if done > fgN {
		done = fgN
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
	q := e.quantizeQuota(e.desiredFGTokens())
	if q == e.fgTokens && len(e.Tokens) == e.lastN {
		return
	}
	e.fgTokens = q
	e.lastN = len(e.Tokens)
	e.Repartition()
}

// quantizeQuota snaps the token split to coarse steps. Repartitioning costs a
// full pass over the target and re-cuts every chunk, so following the smooth
// hand-off curve exactly would rebuild the index every few dozen pixels painted
// while shuffling chunks (and their scan cursors) underneath the tokens.
func (e *Engine) quantizeQuota(q int) int {
	n := len(e.Tokens)
	if q <= 0 || q >= n || n < 2 {
		return q
	}
	step := n / 20
	if step < 1 {
		step = 1
	}
	q = (q + step/2) / step * step
	if q < 1 {
		q = 1
	}
	if q > n {
		q = n
	}
	return q
}

// ObserveSonar feeds live token observations into the board before they are
// applied. A pixel we actually painted that the sonar now reports as a
// different colour has been overwritten by somebody else; that is the token
// "field survey" signal used for placement decisions.
func (e *Engine) ObserveSonar(t *Tick) {
	if e.T == nil || e.B == nil || e.T.Len() == 0 {
		return
	}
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
			if !e.attempted[pos] {
				// Never painted by us, so a different colour here is not an
				// overwrite of our work and must not inflate the survey signal.
				continue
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
		e.pendingUntil[pos] = nowUs + e.Rules.C0Us
	}
	return out
}

// choose picks the next pixel for a token: the closest missing pixel in its own
// chunk, then the cheapest known-wrong pixel in its layer.
func (e *Engine) choose(tk *Token, nowUs uint64) (int32, bool) {
	fg, own := e.ownLayer(tk)
	if own == 0 {
		// This token's layer is complete. The moving split deliberately keeps a
		// small logo repair crew, so those tokens would idle while the background
		// still needs thousands of strokes. Let them help the other layer.
		if !e.layered() {
			return -1, false
		}
		fg = !fg
		if fg {
			if e.wrongFG == 0 {
				return -1, false
			}
		} else if e.wrongBG == 0 {
			return -1, false
		}
		return e.repairLayer(tk, fg, nowUs)
	}
	if tk.ChunkStart < tk.ChunkEnd && e.chunkInLayer(tk, fg) {
		c := tk.chunkID
		if c >= 0 && c < len(e.missChunk) && e.missChunk[c] == 0 {
			// Chunk fully painted: skip straight to the layer-wide repair path
			// instead of rescanning it on every tick.
		} else {
			// Walk the chunk through a small rotating window rather than in full.
			// A chunk holds thousands of pixels and a token is consulted on every
			// tick, so a full scan would read tens of millions of pixels a second.
			// The window still sweeps the whole chunk within a fraction of a second
			// and returns as soon as it finds a missing pixel.
			span := tk.ChunkEnd - tk.ChunkStart
			win := chunkWindow
			if win > span {
				win = span
			}
			if tk.cursor < tk.ChunkStart || tk.cursor >= tk.ChunkEnd {
				tk.cursor = tk.ChunkStart
			}
			bestPos := int32(-1)
			bestDist := 0
			for k := 0; k < win; k++ {
				pos := tk.cursor + k
				if pos >= tk.ChunkEnd {
					pos -= span
				}
				idx := e.T.Idx[pos]
				if e.pendingUntil[pos] > nowUs {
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
			tk.cursor += win
			if tk.cursor >= tk.ChunkEnd {
				tk.cursor = tk.ChunkStart
			}
			if bestPos >= 0 {
				return bestPos, true
			}
		}
	}
	return e.repairLayer(tk, fg, nowUs)
}

// ownLayer reports whether tk is assigned to the foreground layer and how many
// pixels of that layer are still missing.
func (e *Engine) ownLayer(tk *Token) (fg bool, missing int32) {
	if e.layered() && tk.LayerStart > 0 {
		return false, e.wrongBG
	}
	return true, e.wrongFG
}

// chunkInLayer reports whether tk's assigned chunk lies inside the given layer:
// background chunks are cut from the tail of the target order.
func (e *Engine) chunkInLayer(tk *Token, fg bool) bool {
	if !e.layered() {
		return fg
	}
	if fg {
		return tk.ChunkEnd <= e.T.ForegroundCount()
	}
	return tk.ChunkStart >= e.T.ForegroundCount()
}

// repairLayer finds the cheapest known-wrong pixel in one layer. Scanning a
// whole layer (up to 600k pixels) for every token every tick would dominate the
// CPU, so it jumps to a tile that still has missing pixels and scans only that
// 20x20 block.
func (e *Engine) repairLayer(tk *Token, fg bool, nowUs uint64) (int32, bool) {
	start, end := 0, e.T.ForegroundCount()
	if !fg {
		start, end = e.T.ForegroundCount(), e.T.Len()
	}
	if start >= end {
		return -1, false
	}
	tiles := e.missTileFG
	if !fg {
		tiles = e.missTileBG
	}
	if len(tiles) == 0 {
		return -1, false
	}
	bestPos := int32(-1)
	bestCost := uint64(math.MaxUint64)
	scanTile := func(tile int) int32 {
		ty, tx := tile/e.B.heatW, tile%e.B.heatW
		y0, x0 := ty*heatTile, tx*heatTile
		y1, x1 := y0+heatTile, x0+heatTile
		if y1 > e.T.H {
			y1 = e.T.H
		}
		if x1 > e.T.W {
			x1 = e.T.W
		}
		best := int32(-1)
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				idx := uint32(y*e.T.W + x)
				pos := int(e.T.Pos[idx])
				if pos < start || pos >= end {
					continue
				}
				if e.pendingUntil[pos] > nowUs {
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
					best = int32(pos)
				}
			}
		}
		return best
	}
	// Reuse the tile we repaired last time for as long as it still has work;
	// that keeps a token parked in one area instead of sweeping the canvas.
	if tk.repairTile >= 0 && tk.repairTile < len(tiles) && tiles[tk.repairTile] > 0 {
		if p := scanTile(tk.repairTile); p >= 0 {
			return p, true
		}
	}
	// Otherwise pick the nearest tile that still needs work. Walking the tile
	// grid (about 1.5k entries for the largest board) is trivial next to the
	// pixel scan it replaces.
	bestTile, bestTileCost := -1, uint64(math.MaxUint64)
	for t, n := range tiles {
		if n <= 0 {
			continue
		}
		cost := uint64(0)
		if tk.HasBrush {
			ty, tx := t/e.B.heatW, t%e.B.heatW
			cx, cy := tx*heatTile+heatTile/2, ty*heatTile+heatTile/2
			cost = uint64(manhattan(tk.BrushIdx, uint32(cy*e.T.W+cx), e.T.W))
		}
		if cost < bestTileCost {
			bestTileCost, bestTile = cost, t
		}
	}
	if bestTile < 0 {
		return -1, false
	}
	tk.repairTile = bestTile
	if bestPos = scanTile(bestTile); bestPos < 0 {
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
