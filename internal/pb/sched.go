package pb

import (
	"math"
	"sort"
)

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

	// CaptionCrew marks a token reserved for the caption line under the figure.
	// A dedicated crew keeps the text readable while the rest of the tokens move
	// on to other work.
	CaptionCrew bool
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

// A region is a small tile of the logo. The picture is judged tile by tile
// instead of pixel by pixel: a tile that lost a large share of its pixels drags
// the whole picture down, while a single missing pixel in a big flat area is
// barely noticeable. Tiles are weighted by how much of the silhouette they carry
// (stroke pixels outweigh flat interior), which is what makes the drawing read
// as the GPT mark at a glance.
const (
	regionBadPct  = 20 // a tile counts as damaged when this share is wrong
	regionBadMin  = 3  // ... and at least this many of its pixels are wrong
	regionGridMax = 10 // at most this many tiles per axis
)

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
// The foreground is additionally split into weighted tiles. Instead of counting
// pixels only, the scheduler scores the picture as "how much does it still look
// like the logo": the pixel completeness minus the weight share of tiles whose
// pixels were taken over beyond a threshold. Repairs go to the heaviest damaged
// tile first, so outline and stroke damage is restored before scattered holes in
// flat areas.
//
// A layered target is painted with a moving split: the logo owns every token
// until most of it is covered, then tokens hand over to the background one by
// one while a small crew keeps repairing the logo. The split is recomputed from
// the visual score, so an overwritten logo pulls tokens back automatically.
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

	regStart []int   // offset of every tile inside regPos
	regN     []int   // foreground pixels per tile
	regW     []int   // visual weight per tile
	regBad   []int   // wrong pixels per tile, refreshed by refreshDamage
	regPos   []int32 // foreground positions grouped by tile
	regOrder []int   // tile indices, heaviest first
	posReg   []int16 // foreground position -> tile index
	damaged  []bool  // tile lost enough pixels to hurt the picture
	score    float64 // visual score cached by refreshDamage

	capList []int32 // foreground positions that belong to the caption line
	capMark []bool  // foreground position -> belongs to the caption
}

// NewEngine assigns equal chunks to the tokens.
func NewEngine(t *Target, b *Board, tokens []*Token, rules *Rules) *Engine {
	e := &Engine{T: t, B: b, Tokens: tokens, Rules: rules}
	e.pendingUntil = make([]uint64, t.W*t.H)
	e.attempted = make([]bool, len(t.Idx))
	e.fgTokens = len(tokens)
	e.lastN = len(tokens)
	e.buildRegions()
	e.Repartition()
	return e
}

// buildRegions splits the foreground bounding box into tiles and records each
// tile's pixel count and visual weight. Weight is not a per-pixel multiplier: it
// ranks whole tiles by how much structure they hold, so a stroke-dense tile
// outranks a flat one of the same size.
func (e *Engine) buildRegions() {
	e.regStart, e.regN, e.regW, e.regBad = nil, nil, nil, nil
	e.regPos, e.regOrder, e.posReg, e.damaged = nil, nil, nil, nil
	e.capList, e.capMark = nil, nil
	fgN := e.T.ForegroundCount()
	if fgN == 0 {
		return
	}
	x0, y0, x1, y1, ok := e.T.ForegroundBounds()
	if !ok {
		return
	}
	span := maxInt(x1-x0, y1-y0)
	tile := (span + regionGridMax - 1) / regionGridMax
	if tile < 4 {
		tile = 4
	}
	// Record which foreground pixels form the caption before grouping tiles, so
	// the caption crew can work on exactly those cells and everyone else can skip
	// them.
	e.capMark = make([]bool, fgN)
	if e.T.HasCaption() {
		for pos := 0; pos < fgN; pos++ {
			idx := e.T.Idx[pos]
			x, y := int(idx)%e.T.W, int(idx)/e.T.W
			if e.T.InCaption(x, y) {
				e.capMark[pos] = true
				e.capList = append(e.capList, int32(pos))
			}
		}
	}
	cols := (x1 - x0 + tile - 1) / tile
	rows := (y1 - y0 + tile - 1) / tile
	if cols < 1 {
		cols = 1
	}
	if rows < 1 {
		rows = 1
	}
	e.regN = make([]int, cols*rows)
	e.regW = make([]int, cols*rows)
	e.posReg = make([]int16, fgN)
	for pos := 0; pos < fgN; pos++ {
		idx := e.T.Idx[pos]
		x, y := int(idx)%e.T.W, int(idx)/e.T.W
		r := ((y - y0) / tile) * cols
		c := (x - x0) / tile
		if c >= cols {
			c = cols - 1
		}
		if r >= len(e.regN) {
			r = len(e.regN) - cols
		}
		e.posReg[pos] = int16(r + c)
		e.regN[r+c]++
		e.regW[r+c]++
		if e.isStrokeEdge(pos, fgN) {
			e.regW[r+c] += 2
		}
	}
	e.regStart = make([]int, len(e.regN))
	total := 0
	for r, n := range e.regN {
		e.regStart[r] = total
		total += n
	}
	e.regPos = make([]int32, total)
	fill := make([]int, len(e.regN))
	for pos := 0; pos < fgN; pos++ {
		r := int(e.posReg[pos])
		e.regPos[e.regStart[r]+fill[r]] = int32(pos)
		fill[r]++
	}
	e.regBad = make([]int, len(e.regN))
	e.damaged = make([]bool, len(e.regN))
	e.regOrder = make([]int, len(e.regN))
	for r := range e.regOrder {
		e.regOrder[r] = r
	}
	sort.SliceStable(e.regOrder, func(i, j int) bool {
		a, b := e.regOrder[i], e.regOrder[j]
		if e.regW[a] != e.regW[b] {
			return e.regW[a] > e.regW[b]
		}
		return e.regN[a] > e.regN[b]
	})
}

// isStrokeEdge reports whether a foreground pixel sits on the silhouette or on a
// colour boundary. Those pixels carry the shape; the flat inside of a stroke
// carries almost nothing.
func (e *Engine) isStrokeEdge(pos, fgN int) bool {
	return targetEdge(e.T, pos, fgN)
}

// targetEdge reports whether a foreground pixel sits on the silhouette or on a
// colour boundary of t. Placement scoring uses the same definition as the
// scheduler so both agree on which pixels carry the shape.
func targetEdge(t *Target, pos, fgN int) bool {
	idx := t.Idx[pos]
	x, y := int(idx)%t.W, int(idx)/t.W
	want := t.Colors[pos]
	for _, d := range [4][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
		nx, ny := x+d[0], y+d[1]
		if nx < 0 || ny < 0 || nx >= t.W || ny >= t.H {
			return true
		}
		np := int(t.Pos[ny*t.W+nx])
		if np < 0 || np >= fgN || t.Colors[np] != want {
			return true
		}
	}
	return false
}

// regionDamaged reports whether a tile lost enough pixels to be noticed.
func regionDamaged(n, bad int) bool {
	return bad >= regionBadMin && bad*100 >= n*regionBadPct
}

// refreshDamage recounts every tile and caches the visual score.
//
// A tile is "damaged" when pixels we painted there are wrong again and the loss
// is big enough to change what the picture reads as. Pixels that were never
// painted are incompleteness rather than damage, so the first sweep keeps its
// compact Hilbert order instead of everyone rushing to one tile.
func (e *Engine) refreshDamage() {
	totalPx, totalW := 0, 0
	for r, n := range e.regN {
		totalPx += n
		totalW += e.regW[r]
	}
	missing, damagedW := 0, 0
	for r, n := range e.regN {
		overrun := 0
		for _, p := range e.regPos[e.regStart[r] : e.regStart[r]+n] {
			pos := int(p)
			if !e.needsPixel(pos) {
				continue
			}
			missing++
			if e.attempted[pos] {
				overrun++
			}
		}
		e.regBad[r] = overrun
		e.damaged[r] = regionDamaged(n, overrun)
		if e.damaged[r] {
			damagedW += e.regW[r]
		}
	}
	if totalPx == 0 || totalW == 0 {
		e.score = 1
		return
	}
	score := float64(totalPx-missing)/float64(totalPx) - float64(damagedW)/float64(totalW)
	if score < 0 {
		score = 0
	}
	if score > 1 {
		score = 1
	}
	e.score = score
}

// VisualScore estimates how much the board still looks like the target: the
// pixel completeness minus the weight share of damaged tiles. It is 1 when the
// logo is intact and drops faster when tiles that carry the silhouette are
// overrun.
func (e *Engine) VisualScore() float64 {
	if len(e.regN) == 0 {
		return 1
	}
	e.refreshDamage()
	return e.score
}

// repairDamaged picks a wrong pixel inside the heaviest damaged tile. Calling it
// only after the token's own chunk is clean keeps the initial sweep compact;
// afterwards the picture-level damage drives the repair order.
func (e *Engine) repairDamaged(tk *Token, nowUs uint64) (int32, bool) {
	bestPos := int32(-1)
	bestCost := uint64(math.MaxUint64)
	for _, r := range e.regOrder {
		if !e.damaged[r] {
			continue
		}
		n := e.regN[r]
		for _, p := range e.regPos[e.regStart[r] : e.regStart[r]+n] {
			pos := int(p)
			if e.inCaption(pos) {
				continue // left to the caption crew
			}
			idx := e.T.Idx[pos]
			if e.pendingUntil[idx] > nowUs {
				continue
			}
			if !e.needsPixel(pos) {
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
		if bestPos >= 0 {
			return bestPos, true
		}
	}
	return -1, false
}

// layered reports whether the target has a distinct background layer.
func (e *Engine) layered() bool {
	return e.T.PhaseEnd > 0 && e.T.PhaseEnd < e.T.Len()
}

// captionCrewSize returns how many tokens are reserved for the caption line.
// The crew stays small so the figure and background keep almost every token.
func (e *Engine) captionCrewSize(n int) int {
	if n < 2 || e.T == nil || !e.T.HasCaption() || len(e.capList) == 0 {
		return 0
	}
	fgN := e.T.ForegroundCount()
	if fgN <= 0 {
		return 0
	}
	// The four caption lines plus their halos are a large share of the
	// foreground, so the crew has to be a matching share of the tokens. A fixed
	// crew of a token or two paints the text orders of magnitude slower than the
	// figure, and a contested board never lets the line finish.
	c := (n*len(e.capList) + fgN - 1) / fgN
	if c < 1 {
		c = 1
	}
	if c > n/3 {
		c = n / 3
	}
	if c > n-1 {
		c = n - 1
	}
	return c
}

// Repartition slices both layers across the tokens: the first fgTokens work on
// the logo, the rest on the background. A few of the foreground tokens are
// reserved for the caption line when the target has one.
func (e *Engine) Repartition() {
	n := len(e.Tokens)
	if n == 0 {
		return
	}
	for _, tk := range e.Tokens {
		tk.CaptionCrew = false
	}
	fgN := e.T.ForegroundCount()
	crew := e.captionCrewSize(n)
	if !e.layered() {
		e.fgTokens = n
		conv := n - crew
		for i, tk := range e.Tokens {
			if i < crew {
				tk.CaptionCrew = true
				// Crew tokens split the caption list, which follows the same
				// Hilbert order as the foreground, so each slice stays spatially
				// compact and brush travel stays short.
				tk.ChunkStart = i * len(e.capList) / crew
				tk.ChunkEnd = (i + 1) * len(e.capList) / crew
				tk.ChunkBlock, tk.ChunkStride = 0, 0
				tk.LayerStart, tk.LayerEnd = 0, fgN
				continue
			}
			k := i - crew
			tk.ChunkStart = k * fgN / conv
			tk.ChunkEnd = (k + 1) * fgN / conv
			tk.ChunkBlock, tk.ChunkStride = 0, 0
			tk.LayerStart, tk.LayerEnd = 0, fgN
		}
		return
	}
	fq := e.fgTokens
	if fq < 0 {
		fq = 0
	}
	if crew > 0 && fq < crew+1 && fq < n {
		fq = crew + 1 // the figure always keeps at least one token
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
	conv := fq - crew
	for i, tk := range e.Tokens {
		if i < crew {
			tk.CaptionCrew = true
			tk.ChunkStart = i * len(e.capList) / crew
			tk.ChunkEnd = (i + 1) * len(e.capList) / crew
			tk.ChunkBlock, tk.ChunkStride = 0, 0
			tk.LayerStart, tk.LayerEnd = 0, fgN
			continue
		}
		if i < fq {
			k := i - crew
			if conv < 1 {
				conv = 1
			}
			tk.ChunkStart = k * fgN / conv
			tk.ChunkEnd = (k + 1) * fgN / conv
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
	e.buildRegions()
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
// them, then hands tokens to the background as the logo looks more and more
// complete. A small crew always stays behind to repair overwrites.
func (e *Engine) desiredFGTokens() int {
	p := e.score
	n := len(e.Tokens)
	if n == 0 || !e.layered() {
		return n
	}
	const handoff = 0.9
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
	fg := n - int(math.Round(frac*float64(n-minFg)))
	if fg < minFg {
		fg = minFg
	}
	if fg > n {
		fg = n
	}
	return fg
}

// refreshQuota recomputes the layer split and repartitions when it changes. The
// visual score (and the per-tile damage it produces) is refreshed first, so the
// handoff and the repair order both see the current picture.
func (e *Engine) refreshQuota() {
	e.refreshDamage()
	q := e.desiredFGTokens()
	if crew := e.captionCrewSize(len(e.Tokens)); crew > 0 && q < len(e.Tokens) && q <= crew {
		q = crew + 1 // never starve the figure for the caption
	}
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
	if tk.CaptionCrew {
		return e.chooseCaption(tk, nowUs)
	}
	it := tk.chunkIter()
	if tk.HasBrush {
		bestPos := int32(-1)
		bestDist := 0
		for pos, ok := it.next(); ok; pos, ok = it.next() {
			if e.inCaption(pos) {
				continue
			}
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
			if e.inCaption(pos) {
				continue
			}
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
	// A token whose own chunk is clean first restores the heaviest tile that
	// already looks broken: holes in the outline destroy the silhouette, while
	// stray wrong pixels in flat areas barely change what the picture reads as.
	if start < e.T.ForegroundCount() {
		if pos, ok := e.repairDamaged(tk, nowUs); ok {
			return pos, true
		}
	}
	for pos := start; pos < end; pos++ {
		if e.inCaption(pos) {
			continue // the caption crew owns these cells
		}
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

// inCaption reports whether a foreground position belongs to the caption line.
// Positions past the foreground (background layer) are never caption cells.
func (e *Engine) inCaption(pos int) bool {
	return pos >= 0 && pos < len(e.capMark) && e.capMark[pos]
}

// chooseCaption picks the closest caption cell that still needs a stroke. The
// crew never wanders into the logo or background, so the line stays readable
// while the other tokens are busy elsewhere.
func (e *Engine) chooseCaption(tk *Token, nowUs uint64) (int32, bool) {
	start, end := tk.ChunkStart, tk.ChunkEnd
	if start < 0 {
		start = 0
	}
	if start > len(e.capList) {
		start = len(e.capList)
	}
	if end < start || end > len(e.capList) {
		end = len(e.capList)
	}
	bestPos := int32(-1)
	bestDist := 0
	for _, p := range e.capList[start:end] {
		pos := int(p)
		if pos < 0 || pos >= len(e.T.Idx) {
			continue
		}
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
	return bestPos, bestPos >= 0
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
