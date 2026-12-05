package pb

import (
	"math"
	"sort"
	"time"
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

	// Region is the work region this token owns inside the figure. The figure is
	// cut into six lines and every line into regions, so a token normally stays
	// in one small area instead of crossing the whole picture. -1 means none.
	Region int
	// AidRegion, when >= 0, is a neighbouring region this token temporarily
	// reinforces because it is being fought over. It is recomputed every step.
	AidRegion int
	// Scout marks a token that does not own a region: it surveys contested spots
	// and reveals the canvas around them through its sonar.
	Scout bool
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
	rolePool     []*Token // nil uses the existing full-pool policy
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

	// The figure is split into six lines (one per stroke of the mark) and every
	// line is cut into compact work regions, one per token. lineOf maps a
	// foreground position to its line; linePos lists the positions of a line in
	// Hilbert order so a split stays spatially contiguous.
	lineOf  []int8
	linePos [6][]int32

	// Work regions are the areas a token owns. workPos holds their pixels and
	// posWork maps a foreground position back to its region. workAdj is the
	// region adjacency graph used to pull help from nearby areas.
	workQuota int // regional count used to build the current layout
	workStart []int
	workN     []int
	workPos   []int32
	posWork   []int16
	workLine  []int8
	workAdj   [][]int
	workFast  []bool // work region is being reverted faster than it can be painted
	workLost  []int  // work region pixels we painted that are wrong again
	// workLoseSince is when a work region first lost pixels in its current
	// sustained fight; workLoseAt is the last refresh that still saw a loss.
	// Together they tell a long fight apart from a single noisy survey, which is
	// what relocation asks for.
	workLoseSince []int64
	workLoseAt    []int64

	// Duty tracking for foreground pixels we actually painted: how long each
	// one spends showing the target colour versus anything else, over a decaying
	// window. A pixel only counts as lost when the first is clearly shorter than
	// the second, so a busy pixel that we still hold is not mistaken for a
	// fight.
	dutyGood  []float64 // decayed nanoseconds spent showing the target colour
	dutyBad   []float64 // decayed nanoseconds spent showing another colour
	dutyMatch []bool    // last sampled state
	dutyAt    []int64   // last sample time

	surveyLoanAt  uint64 // last successful dispatch of a spare survey brush
	surveyMature  bool   // most of the background has been built for this target
	surveyCheckAt uint64 // next time to check that first-build milestone
}

// The contest signal is a duty cycle, not a count: a pixel is judged lost when
// the time it spends in the target colour is clearly shorter than the time it
// spends in somebody else's. Both times decay, so a pixel that stops being
// fought over stops counting as lost.
const (
	// dutyHalfLife is the window over which painted time is weighed.
	dutyHalfLife = 2 * time.Minute
	// dutyLoseRatio is target-time / other-time below which a pixel counts as
	// lost: 0.5 means it spends at least twice as long wrong as right.
	dutyLoseRatio = 0.5
	// dutyMinBad keeps a fresh pixel from being judged lost after one wrong
	// sample.
	dutyMinBad = 5 * time.Second
	// dutyMaxStep clamps one sampling gap, so a pause or a reconnect does not
	// dump minutes of unknown state onto one side.
	dutyMaxStep = 10 * time.Second
	// aidMaxDepth bounds how far the search for a free neighbour token goes,
	// so a region surrounded by busy ones still finds help a few rings out.
	aidMaxDepth = 3
	// aidPerRegion is how many neighbours join one contested region. The
	// inverted owner keeps painting it as well.
	aidPerRegion = 2
	// loseGrace keeps a fight alive across a short lull. A region only leaves
	// its losing streak once no lost pixel was seen there for this long, so one
	// clean survey in the middle of a fight does not restart the clock.
	loseGrace = 30 * time.Second
)

// NewEngine assigns equal chunks to the tokens.
func NewEngine(t *Target, b *Board, tokens []*Token, rules *Rules) *Engine {
	e := &Engine{T: t, B: b, Tokens: tokens, Rules: rules}
	e.pendingUntil = make([]uint64, t.W*t.H)
	e.attempted = make([]bool, len(t.Idx))
	e.dutyGood = make([]float64, len(t.Idx))
	e.dutyBad = make([]float64, len(t.Idx))
	e.dutyMatch = make([]bool, len(t.Idx))
	e.dutyAt = make([]int64, len(t.Idx))
	e.updateRolePool()
	e.fgTokens = len(e.roleTokens())
	e.lastN = e.fgTokens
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
	e.lineOf = nil
	e.linePos = [6][]int32{}
	e.workStart, e.workN, e.workPos, e.posWork = nil, nil, nil, nil
	e.workLine, e.workAdj, e.workFast, e.workLost = nil, nil, nil, nil
	e.workLoseSince, e.workLoseAt = nil, nil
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
	// The tile grid above scores damage. Tokens work on the six-line partition
	// instead, so that every token owns one compact stroke area.
	e.partitionLines(fgN, x0, y0, x1, y1)
}

// partitionLines splits the figure into six parts, one per stroke of the mark.
// It clusters the foreground around six seeds placed evenly on a circle, which
// follows the mark's six-fold symmetry without hard-coding coordinates; if a
// cluster comes out empty it falls back to equal angular sectors. The caption is
// left out because its own crew owns those cells.
func (e *Engine) partitionLines(fgN, x0, y0, x1, y1 int) {
	e.lineOf = make([]int8, fgN)
	for i := range e.lineOf {
		e.lineOf[i] = -1
	}
	type pt struct{ pos, x, y int }
	var pts []pt
	var sx, sy int
	for pos := 0; pos < fgN; pos++ {
		if e.inCaption(pos) {
			continue
		}
		idx := e.T.Idx[pos]
		x, y := int(idx)%e.T.W, int(idx)/e.T.W
		pts = append(pts, pt{pos, x, y})
		sx += x
		sy += y
	}
	if len(pts) == 0 {
		return
	}
	cx := float64(sx) / float64(len(pts))
	cy := float64(sy) / float64(len(pts))
	span := float64(maxInt(x1-x0, y1-y0))
	if span < 1 {
		span = 1
	}
	var ccx, ccy [6]float64
	for i := 0; i < 6; i++ {
		a := 2 * math.Pi * float64(i) / 6
		ccx[i] = cx + span*0.32*math.Cos(a)
		ccy[i] = cy + span*0.32*math.Sin(a)
	}
	assign := make([]int8, len(pts))
	for iter := 0; iter < 12; iter++ {
		var sumX, sumY [6]float64
		var cnt [6]int
		for i, p := range pts {
			best, bestD := 0, math.MaxFloat64
			for l := 0; l < 6; l++ {
				dx, dy := float64(p.x)-ccx[l], float64(p.y)-ccy[l]
				if d := dx*dx + dy*dy; d < bestD {
					best, bestD = l, d
				}
			}
			assign[i] = int8(best)
			sumX[best] += float64(p.x)
			sumY[best] += float64(p.y)
			cnt[best]++
		}
		empty := false
		for l := 0; l < 6; l++ {
			if cnt[l] == 0 {
				empty = true
				break
			}
			ccx[l] = sumX[l] / float64(cnt[l])
			ccy[l] = sumY[l] / float64(cnt[l])
		}
		if empty {
			break
		}
	}
	empty := false
	var cnt [6]int
	for _, l := range assign {
		cnt[l]++
	}
	for l := 0; l < 6; l++ {
		if cnt[l] == 0 {
			empty = true
		}
	}
	if empty {
		// Even angular sectors around the centroid: always six non-empty parts
		// as long as there are at least six pixels.
		for i, p := range pts {
			a := math.Atan2(float64(p.y)-cy, float64(p.x)-cx) + math.Pi
			l := int(a / (2 * math.Pi / 6))
			if l >= 6 {
				l = 5
			}
			assign[i] = int8(l)
		}
	}
	e.linePos = [6][]int32{}
	for i, p := range pts {
		e.lineOf[p.pos] = assign[i]
		e.linePos[assign[i]] = append(e.linePos[assign[i]], int32(p.pos))
	}
	// Order every line along its own Hilbert curve. The target is stored in one
	// global Hilbert order, so a line's subsequence re-enters the same petal
	// several times; slicing that directly would scatter a region over the whole
	// figure and make neighbouring regions meaningless. A local curve keeps
	// every equal-count slice a compact area.
	for l := 0; l < 6; l++ {
		e.sortLineHilbert(l)
	}
}

// sortLineHilbert orders one line's pixels along a Hilbert curve over the
// line's own bounding box, so consecutive entries are spatially close.
func (e *Engine) sortLineHilbert(l int) {
	ps := e.linePos[l]
	if len(ps) < 2 {
		return
	}
	minX, minY := math.MaxInt32, math.MaxInt32
	maxX, maxY := 0, 0
	for _, p := range ps {
		idx := e.T.Idx[p]
		x, y := int(idx)%e.T.W, int(idx)/e.T.W
		if x < minX {
			minX = x
		}
		if x > maxX {
			maxX = x
		}
		if y < minY {
			minY = y
		}
		if y > maxY {
			maxY = y
		}
	}
	pow := 0
	for 1<<pow < maxInt(maxX-minX+1, maxY-minY+1) {
		pow++
	}
	key := make(map[int32]uint32, len(ps))
	for _, p := range ps {
		idx := e.T.Idx[p]
		x, y := int(idx)%e.T.W-minX, int(idx)/e.T.W-minY
		key[p] = hilbertXY(uint32(x), uint32(y), pow)
	}
	sort.SliceStable(ps, func(a, b int) bool {
		if key[ps[a]] != key[ps[b]] {
			return key[ps[a]] < key[ps[b]]
		}
		return ps[a] < ps[b]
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
	e.refreshDamageAt(time.Now().UnixNano())
}

func (e *Engine) refreshDamageAt(now int64) {
	e.sampleDuty(now)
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
	e.refreshWorkFast(now)
	e.rebuildAid()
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

// sampleDuty credits the time since the previous sample to the colour each
// painted foreground pixel has been showing. A pixel we never painted is
// ignored: before the first stroke "wrong" just means untouched canvas. Both
// totals decay, so old fights fade out of the judgement.
func (e *Engine) sampleDuty(now int64) {
	fgN := e.T.ForegroundCount()
	if fgN > len(e.dutyAt) {
		fgN = len(e.dutyAt)
	}
	for pos := 0; pos < fgN; pos++ {
		if !e.attempted[pos] {
			continue
		}
		cur := !e.needsPixel(pos)
		at := e.dutyAt[pos]
		if at == 0 {
			e.dutyAt[pos], e.dutyMatch[pos] = now, cur
			continue
		}
		dt := now - at
		if dt <= 0 {
			continue
		}
		if dt > int64(dutyMaxStep) {
			dt = int64(dutyMaxStep)
		}
		f := math.Exp2(-float64(dt) / float64(dutyHalfLife))
		e.dutyGood[pos] *= f
		e.dutyBad[pos] *= f
		if e.dutyMatch[pos] {
			e.dutyGood[pos] += float64(dt)
		} else {
			e.dutyBad[pos] += float64(dt)
		}
		e.dutyAt[pos] = now
		e.dutyMatch[pos] = cur
	}
}

// pxLost reports whether a pixel we painted is losing its fight: it is wrong
// right now and has spent clearly more time in somebody else's colour than in
// the target colour. A pixel that is touched often but still held most of the
// time is not lost.
func (e *Engine) pxLost(pos int) bool {
	if pos < 0 || pos >= len(e.dutyBad) || !e.attempted[pos] || !e.needsPixel(pos) {
		return false
	}
	return e.dutyBad[pos] >= float64(dutyMinBad) && e.dutyGood[pos] < dutyLoseRatio*e.dutyBad[pos]
}

// refreshWorkFast marks the work regions that contain pixels losing their duty
// fight. workLost counts those pixels, so aid only follows an actual loss
// instead of a whole tile that merely overlaps a fight. It also times how long
// each region has been losing, which is what relocation uses to tell a
// sustained fight from a single survey.
func (e *Engine) refreshWorkFast(now int64) {
	for r := range e.workFast {
		e.workFast[r] = false
	}
	for r := range e.workLost {
		e.workLost[r] = 0
	}
	if len(e.posWork) == 0 {
		return
	}
	fgN := e.T.ForegroundCount()
	if fgN > len(e.posWork) {
		fgN = len(e.posWork)
	}
	for pos := 0; pos < fgN; pos++ {
		r := int(e.posWork[pos])
		if r < 0 || r >= len(e.workFast) {
			continue
		}
		if e.pxLost(pos) {
			e.workFast[r] = true
			e.workLost[r]++
		}
	}
	for r := range e.workFast {
		if e.workFast[r] && e.workLost[r] > 0 {
			if e.workLoseSince[r] == 0 {
				e.workLoseSince[r] = now
			}
			e.workLoseAt[r] = now
			continue
		}
		// Stay in the fight across a short lull: only forget it once the region
		// has been clean for loseGrace, so the survey that happens to see it
		// repainted does not restart a long fight.
		if e.workLoseSince[r] != 0 && now-e.workLoseAt[r] > int64(loseGrace) {
			e.workLoseSince[r], e.workLoseAt[r] = 0, 0
		}
	}
}

// LongLosingRegions reports how many work regions have been losing pixels to
// somebody else continuously for at least forDur, and how many work regions
// there are in total. Relocation uses it: abandoning the picture only pays off
// when most of it is being held down, not when one spot flares up.
func (e *Engine) LongLosingRegions(forDur time.Duration) (losing, total int) {
	now := time.Now().UnixNano()
	cutoff := now - int64(forDur)
	for r := range e.workN {
		total++
		if e.workLoseSince[r] != 0 && e.workLoseSince[r] <= cutoff {
			losing++
		}
	}
	return
}

// rebuildAid pulls help into contested regions from their neighbours and keeps
// refilling the areas those helpers came from, so a fight drags in a chain: a
// neighbour covers the hotspot, the neighbour's neighbour covers the area the
// neighbour left, and so on outward. A donor may still have strokes left in its
// own area — during the first sweep almost every region does — because that is
// exactly what the backfill chain is for. Donors are never taken from a region
// that is itself being fought over.
func (e *Engine) rebuildAid() {
	n := len(e.workN)
	for _, tk := range e.Tokens {
		if tk.Region >= 0 {
			tk.AidRegion = -1
		}
	}
	if n == 0 || len(e.workAdj) != n {
		return
	}
	// One token normally owns one region; remember which token sits where.
	tokOf := make([]int, n)
	for i := range tokOf {
		tokOf[i] = -1
	}
	for i, tk := range e.Tokens {
		if tk.Region >= 0 && tk.Region < n && tokOf[tk.Region] < 0 {
			tokOf[tk.Region] = i
		}
	}
	// Only regions that actually lost pixels we painted are helped, and the
	// worst fight is served first: workFast alone also marks the neighbouring
	// regions that merely share a tile with the reverted pixels, so using it to
	// spend the budget would starve the real hotspot.
	var contested []int
	for c := 0; c < n; c++ {
		if e.workFast[c] && e.workLost[c] > 0 {
			contested = append(contested, c)
		}
	}
	if len(contested) == 0 {
		return
	}
	sort.SliceStable(contested, func(i, j int) bool {
		a, b := contested[i], contested[j]
		if e.workLost[a] != e.workLost[b] {
			return e.workLost[a] > e.workLost[b]
		}
		return a < b
	})
	busy := make([]bool, n)
	for r := 0; r < n; r++ {
		busy[r] = e.regionNeedsWork(r)
	}
	budget := n / 3
	if budget < 1 {
		budget = 1
	}
	type regionAt struct {
		region int
		depth  int
	}
	// neighbourhood lists the regions around from, nearest ring first.
	neighbourhood := func(from, maxDepth int) []regionAt {
		var out []regionAt
		seen := make([]bool, n)
		seen[from] = true
		frontier := []int{from}
		for depth := 1; depth <= maxDepth && len(frontier) > 0; depth++ {
			var next []int
			for _, v := range frontier {
				for _, u := range e.workAdj[v] {
					if seen[u] {
						continue
					}
					seen[u] = true
					out = append(out, regionAt{region: u, depth: depth})
					next = append(next, u)
				}
			}
			frontier = next
		}
		return out
	}
	used := make([]bool, len(e.Tokens))
	// pick takes the nearest region whose token is free, preferring one that is
	// already clean so a fight uncovers as little half-painted area as possible.
	pick := func(cands []regionAt) (regionAt, bool) {
		for pass := 0; pass < 2; pass++ {
			for _, c := range cands {
				if e.workFast[c.region] {
					continue
				}
				ti := tokOf[c.region]
				if ti < 0 || used[ti] {
					continue
				}
				if pass == 0 && busy[c.region] {
					continue
				}
				used[ti] = true
				return c, true
			}
		}
		return regionAt{}, false
	}
	// Phase one: every fight gets a helper before any fight gets a second one, so
	// a tight budget (few regions left at the end of the picture) still covers
	// every contested area instead of feeding only the lowest index.
	var holes []regionAt
	got := make([]int, n)
	for round := 0; round < aidPerRegion && budget > 0; round++ {
		for _, c := range contested {
			if budget <= 0 {
				break
			}
			if got[c] != round {
				continue
			}
			cands := neighbourhood(c, aidMaxDepth)
			d, ok := pick(cands)
			if !ok {
				continue
			}
			e.Tokens[tokOf[d.region]].AidRegion = c
			budget--
			got[c]++
			holes = append(holes, d)
		}
	}
	// Phase two: every area a helper left asks its own neighbours for a
	// replacement, and their neighbours do the same, ring by ring, until the
	// budget runs out. This is the cascade the picture backfills itself with.
	for i := 0; i < len(holes); i++ {
		if budget <= 0 {
			break
		}
		h := holes[i]
		if h.depth >= aidMaxDepth {
			continue
		}
		rep, ok := pick(neighbourhood(h.region, aidMaxDepth-h.depth))
		if !ok {
			continue
		}
		e.Tokens[tokOf[rep.region]].AidRegion = h.region
		budget--
		holes = append(holes, regionAt{region: rep.region, depth: h.depth + rep.depth})
	}
}

// regionNeedsWork reports whether a work region still has an unpainted pixel.
func (e *Engine) regionNeedsWork(r int) bool {
	if r < 0 || r >= len(e.workN) {
		return false
	}
	start, n := e.workStart[r], e.workN[r]
	for _, p := range e.workPos[start : start+n] {
		if e.needsPixel(int(p)) {
			return true
		}
	}
	return false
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
	pool := e.roleTokens()
	n := len(pool)
	if n == 0 {
		return
	}
	for _, tk := range e.Tokens {
		tk.CaptionCrew = false
		tk.Region = -1
		tk.AidRegion = -1
		tk.Scout = false
	}
	fgN := e.T.ForegroundCount()
	crew := e.captionCrewSize(n)
	if !e.layered() {
		e.fgTokens = n
		conv := n - crew
		for i, tk := range pool {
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
	if conv < 0 {
		conv = 0
	}
	// A small scout crew roams the whole figure and patrols whatever is being
	// reverted, instead of owning a region. Everyone left owns one region.
	scouts := e.scoutCrewSize(n)
	if scouts > conv-1 {
		scouts = conv - 1
	}
	if scouts < 0 {
		scouts = 0
	}
	workN := conv - scouts
	if workN < 1 && conv >= 1 {
		workN = 1
		scouts = conv - 1
	}
	// A roster-only change does not erase evidence about the same regions.
	if workN != e.workQuota || !e.lowTokenPool() {
		e.layoutWork(workN)
	}
	regions := len(e.workN)
	for i, tk := range pool {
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
			if k < scouts {
				tk.Scout = true
				tk.ChunkStart, tk.ChunkEnd = 0, 0
				tk.ChunkBlock, tk.ChunkStride = 0, 0
				tk.LayerStart, tk.LayerEnd = 0, fgN
				continue
			}
			r := k - scouts
			if regions > 0 {
				r %= regions
				tk.Region = r
				tk.ChunkStart = e.workStart[r]
				tk.ChunkEnd = e.workStart[r] + e.workN[r]
			} else {
				tk.ChunkStart, tk.ChunkEnd = 0, 0
			}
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

// scoutCrewSize is the number of tokens taken out of the region rotation to
// survey contested spots. A couple of them is enough to notice a fight early
// without starving the picture.
func (e *Engine) scoutCrewSize(n int) int {
	if n < 8 {
		return 0
	}
	s := n / 16
	if s < 1 {
		s = 1
	}
	if s > 4 {
		s = 4
	}
	return s
}

// layoutWork cuts the non-caption foreground into conv compact regions grouped
// by the six lines. Every region is a contiguous run of one line's Hilbert
// order, so a token stays on a single stroke and in a small area.
func (e *Engine) layoutWork(conv int) {
	e.workQuota = conv
	e.workStart, e.workN, e.workPos, e.posWork = nil, nil, nil, nil
	e.workLine, e.workAdj, e.workFast, e.workLost = nil, nil, nil, nil
	e.workLoseSince, e.workLoseAt = nil, nil
	fgN := e.T.ForegroundCount()
	if conv <= 0 || fgN == 0 {
		return
	}
	var count [6]int
	total := 0
	var nonEmpty []int
	for l := 0; l < 6; l++ {
		count[l] = len(e.linePos[l])
		total += count[l]
		if count[l] > 0 {
			nonEmpty = append(nonEmpty, l)
		}
	}
	if total == 0 {
		return
	}
	if conv > total {
		conv = total
	}
	var regs [6]int
	splitWhole := conv < len(nonEmpty)
	if splitWhole {
		// Fewer tokens than lines: splitting by line would leave whole lines
		// unowned and unfillable, so cut the whole figure into conv contiguous
		// regions instead. The token may cross lines here, which is unavoidable.
	} else {
		for _, l := range nonEmpty {
			regs[l] = 1
		}
		rem := conv - len(nonEmpty)
		type share struct {
			l    int
			num  int
			frac float64
		}
		shares := make([]share, 0, len(nonEmpty))
		used := 0
		for _, l := range nonEmpty {
			num := rem * count[l]
			add := num / total
			regs[l] += add
			used += add
			shares = append(shares, share{l, num, float64(num)/float64(total) - float64(add)})
		}
		sort.SliceStable(shares, func(i, j int) bool { return shares[i].frac > shares[j].frac })
		for i := 0; i < rem-used && i < len(shares); i++ {
			regs[shares[i].l]++
		}
	}
	e.posWork = make([]int16, fgN)
	for i := range e.posWork {
		e.posWork[i] = -1
	}
	if splitWhole {
		var all []int32
		for l := 0; l < 6; l++ {
			all = append(all, e.linePos[l]...)
		}
		for k := 0; k < conv; k++ {
			s := k * len(all) / conv
			end := (k + 1) * len(all) / conv
			if end <= s {
				continue
			}
			r := len(e.workN)
			e.workStart = append(e.workStart, len(e.workPos))
			e.workN = append(e.workN, end-s)
			e.workLine = append(e.workLine, -1)
			for _, p := range all[s:end] {
				e.posWork[p] = int16(r)
			}
			e.workPos = append(e.workPos, all[s:end]...)
		}
		e.workFast = make([]bool, len(e.workN))
		e.workLost = make([]int, len(e.workN))
		e.workLoseSince = make([]int64, len(e.workN))
		e.workLoseAt = make([]int64, len(e.workN))
		e.buildWorkAdjacency(fgN)
		return
	}
	for l := 0; l < 6; l++ {
		if regs[l] <= 0 || len(e.linePos[l]) == 0 {
			continue
		}
		list := e.linePos[l]
		for k := 0; k < regs[l]; k++ {
			s := k * len(list) / regs[l]
			end := (k + 1) * len(list) / regs[l]
			if end <= s {
				continue
			}
			r := len(e.workN)
			e.workStart = append(e.workStart, len(e.workPos))
			e.workN = append(e.workN, end-s)
			e.workLine = append(e.workLine, int8(l))
			for _, p := range list[s:end] {
				e.posWork[p] = int16(r)
			}
			e.workPos = append(e.workPos, list[s:end]...)
		}
	}
	e.workFast = make([]bool, len(e.workN))
	e.workLost = make([]int, len(e.workN))
	e.workLoseSince = make([]int64, len(e.workN))
	e.workLoseAt = make([]int64, len(e.workN))
	e.buildWorkAdjacency(fgN)
}

// buildWorkAdjacency links regions whose pixels touch on the canvas (4-neighbour
// graph). The scheduler pulls help along these links, so a fight spreads to the
// surrounding areas instead of only the region itself.
func (e *Engine) buildWorkAdjacency(fgN int) {
	n := len(e.workN)
	e.workAdj = make([][]int, n)
	if n == 0 {
		return
	}
	seen := make(map[[2]int]bool, n*4)
	link := func(a, b int) {
		if a < 0 || b < 0 || a >= n || b >= n || a == b {
			return
		}
		if a > b {
			a, b = b, a
		}
		k := [2]int{a, b}
		if seen[k] {
			return
		}
		seen[k] = true
		e.workAdj[a] = append(e.workAdj[a], b)
		e.workAdj[b] = append(e.workAdj[b], a)
	}
	for pos := 0; pos < fgN; pos++ {
		r := int(e.posWork[pos])
		if r < 0 {
			continue
		}
		idx := e.T.Idx[pos]
		x, y := int(idx)%e.T.W, int(idx)/e.T.W
		for _, d := range [4][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
			nx, ny := x+d[0], y+d[1]
			if nx < 0 || ny < 0 || nx >= e.T.W || ny >= e.T.H {
				continue
			}
			np := int(e.T.Pos[ny*e.T.W+nx])
			if np < 0 || np >= fgN || e.inCaption(np) {
				continue
			}
			link(r, int(e.posWork[np]))
		}
	}
}

// SetTarget swaps in a target placed at a new offset and restarts from the
// foreground layer.
func (e *Engine) SetTarget(t *Target) {
	e.T = t
	e.surveyMature, e.surveyCheckAt, e.surveyLoanAt = false, 0, 0
	e.workQuota = -1
	e.pendingUntil = make([]uint64, t.W*t.H)
	e.attempted = make([]bool, len(t.Idx))
	e.dutyGood = make([]float64, len(t.Idx))
	e.dutyBad = make([]float64, len(t.Idx))
	e.dutyMatch = make([]bool, len(t.Idx))
	e.dutyAt = make([]int64, len(t.Idx))
	e.updateRolePool()
	e.fgTokens = len(e.roleTokens())
	e.lastN = e.fgTokens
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
	if e.fgTokens < len(e.roleTokens()) {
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
	n := len(e.roleTokens())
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
	e.refreshQuotaAt(time.Now().UnixNano())
}

func (e *Engine) refreshQuotaAt(now int64) {
	rolesChanged := e.updateRolePool()
	e.refreshDamageAt(now)
	n := len(e.roleTokens())
	q := e.desiredFGTokens()
	if crew := e.captionCrewSize(n); crew > 0 && q < n && q <= crew {
		q = crew + 1 // never starve the figure for the caption
	}
	if !rolesChanged && q == e.fgTokens && n == e.lastN {
		return
	}
	e.fgTokens = q
	e.lastN = n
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
	return e.stepAt(nowUs, time.Now().UnixNano())
}

func (e *Engine) stepAt(nowUs uint64, observedAt int64) []Paint {
	e.refreshQuotaAt(observedAt)
	lowPool := e.lowTokenPool()
	shortAssist := lowPool && e.surveyMature && e.Rules.PublicDelayMs > 0 && e.Rules.PublicDelayMs <= 60_000 && e.score < 1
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
		if !ok && lowPool && tk.Scout {
			pos, ok = e.chooseSurvey(tk, nowUs)
		}
		if !ok && shortAssist && tk.HasBrush && tk.LayerStart >= e.T.ForegroundCount() {
			pos, ok = e.readyVisibleForeground(tk, nowUs)
		}
		// Let an otherwise idle, positioned background brush take a bounded
		// share of fog-of-war surveys. Its role stays assigned to the
		// background, and regular missing background pixels come first.
		if !ok && lowPool && e.surveyMature && e.Rules.PublicDelayMs >= 300_000 && e.scoutCrewSize(len(e.roleTokens())) <= 3 &&
			tk.HasBrush && tk.LayerStart >= e.T.ForegroundCount() &&
			(e.surveyLoanAt == 0 || nowUs >= e.surveyLoanAt && nowUs-e.surveyLoanAt >= 9_000_000) {
			pos, ok = e.chooseSurvey(tk, nowUs)
			if ok {
				e.surveyLoanAt = nowUs
			}
		}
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
				if lowPool && !tk.CaptionCrew && !tk.Scout && ready-nowUs >= 2*e.Rules.KUs {
					pos, ok = e.readyNearby(tk, nowUs)
				} else {
					ok = false
				}
				if !ok {
					continue
				}
				idx = e.T.Idx[pos]
			}
		}
		out = append(out, Paint{Slot: tk.Slot, Idx: idx, Color: e.T.Colors[pos]})
		tk.Pending++
		e.pendingUntil[idx] = nowUs + e.Rules.C0Us
	}
	return out
}

// roleTokens returns the eligible painting roster for partitioning. Pending
// binds still live in Tokens so the client can recover them normally.
func (e *Engine) roleTokens() []*Token {
	if e.rolePool != nil {
		return e.rolePool
	}
	return e.Tokens
}

// updateRolePool keeps scarce roles from being assigned to disconnected slots.
// Even a same-size replacement must repartition; check roster identity as well
// as count. The usual all-bound and out-of-range schedules are unchanged.
func (e *Engine) updateRolePool() bool {
	if !e.layered() || len(e.Tokens) < 50 {
		changed := e.rolePool != nil
		e.rolePool = nil
		return changed
	}
	n := 0
	same := e.rolePool != nil
	for _, tk := range e.Tokens {
		if !tk.Bound {
			continue
		}
		if same && (n >= len(e.rolePool) || tk != e.rolePool[n]) {
			same = false
		}
		n++
	}
	if n < 50 || n > 100 || n == len(e.Tokens) {
		changed := e.rolePool != nil
		e.rolePool = nil
		return changed
	}
	if same && n == len(e.rolePool) {
		return false
	}
	e.rolePool = make([]*Token, 0, n)
	for _, tk := range e.Tokens {
		if tk.Bound {
			e.rolePool = append(e.rolePool, tk)
		}
	}
	return true
}

// lowTokenPool uses the number of usable brushes, not queued credentials.
func (e *Engine) lowTokenPool() bool {
	if !e.layered() || len(e.Tokens) < 50 {
		return false
	}
	n := 0
	for _, tk := range e.Tokens {
		if tk.Bound {
			n++
			if n > 100 {
				return false
			}
		}
	}
	return n >= 50
}

// readyNearby spends an otherwise idle turn on a reachable pixel of the
// same layer. Bound the search to two cells so spare work cannot pull a
// region owner across the board or stall a nearly ready primary stroke.
func (e *Engine) readyNearby(tk *Token, nowUs uint64) (int32, bool) {
	if e.Rules.KUs == 0 {
		return -1, false
	}
	w, h := e.T.W, e.T.H
	cx, cy := int(tk.BrushIdx)%w, int(tk.BrushIdx)/w
	if nowUs < tk.BrushT+e.Rules.C0Us {
		return -1, false
	}
	reach := (nowUs - tk.BrushT - e.Rules.C0Us) / e.Rules.KUs
	if reach > 2 {
		reach = 2
	}
	for d := 0; d <= int(reach); d++ {
		for dy := -d; dy <= d; dy++ {
			y := cy + dy
			if y < 0 || y >= h {
				continue
			}
			dx := d - dy
			if dy < 0 {
				dx = d + dy
			}
			for _, x := range [...]int{cx - dx, cx + dx} {
				if x < 0 || x >= w {
					continue
				}
				idx := uint32(y*w + x)
				pos := int(e.T.Pos[idx])
				if pos < tk.LayerStart || pos >= tk.LayerEnd || e.inCaption(pos) || e.pendingUntil[idx] > nowUs {
					continue
				}
				if e.needsPixel(pos) {
					return int32(pos), true
				}
			}
		}
	}
	return -1, false
}

// readyVisibleForeground lends one already-cooled stroke without changing
// the brush's layer. Its own real background work has strict priority.
func (e *Engine) readyVisibleForeground(tk *Token, now uint64) (int32, bool) {
	w, h := e.T.W, e.T.H
	fg := e.T.ForegroundCount()
	cx, cy := int(tk.BrushIdx)%w, int(tk.BrushIdx)/w
	reach := 8
	if e.Rules.KUs > 0 {
		reach = int(min(8, (now-tk.BrushT-e.Rules.C0Us)/e.Rules.KUs))
	}
	for d := 0; d <= reach; d++ {
		for dy := -d; dy <= d; dy++ {
			y := cy + dy
			if y < 0 || y >= h {
				continue
			}
			dx := d - abs(dy)
			for _, x := range [2]int{cx - dx, cx + dx} {
				if x < 0 || x >= w {
					continue
				}
				idx := uint32(y*w + x)
				pos := int(e.T.Pos[idx])
				if pos < 0 || pos >= fg || e.inCaption(pos) || e.pendingUntil[idx] > now {
					continue
				}
				if c, known := e.B.Belief(idx); known && c != e.T.Colors[pos] {
					return int32(pos), true
				}
			}
		}
	}
	return -1, false
}

// choose picks the next pixel for a token. A scout patrols contested spots; a
// region token first reinforces the region it was pulled to, then its own area;
// only when both are clean does it join the global repair auction.
func (e *Engine) choose(tk *Token, nowUs uint64) (int32, bool) {
	if tk.CaptionCrew {
		return e.chooseCaption(tk, nowUs)
	}
	if tk.Scout {
		return e.chooseScout(tk, nowUs)
	}
	if tk.Region >= 0 {
		if tk.AidRegion >= 0 && tk.AidRegion != tk.Region {
			if pos, ok := e.chooseRegion(tk.AidRegion, tk, nowUs); ok {
				return pos, true
			}
		}
		if pos, ok := e.chooseRegion(tk.Region, tk, nowUs); ok {
			return pos, true
		}
		if pos, ok := e.repairDamaged(tk, nowUs); ok {
			return pos, true
		}
		return e.chooseLayer(tk, nowUs)
	}
	// Legacy contiguous chunk (non-layered targets).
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
	// A token whose own chunk is clean first restores the heaviest tile that
	// already looks broken: holes in the outline destroy the silhouette, while
	// stray wrong pixels in flat areas barely change what the picture reads as.
	if tk.LayerStart < e.T.ForegroundCount() {
		if pos, ok := e.repairDamaged(tk, nowUs); ok {
			return pos, true
		}
	}
	return e.chooseLayer(tk, nowUs)
}

// chooseRegion picks the closest missing pixel inside one work region.
func (e *Engine) chooseRegion(r int, tk *Token, nowUs uint64) (int32, bool) {
	if r < 0 || r >= len(e.workN) {
		return -1, false
	}
	start, n := e.workStart[r], e.workN[r]
	bestPos := int32(-1)
	bestDist := 0
	for _, p := range e.workPos[start : start+n] {
		pos := int(p)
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

// chooseScout patrols the regions that are being reverted fastest, then sweeps
// the rest of the figure. Painting a probe also makes the server report a sonar
// diamond around it, which is how a disputed spot is surveyed.
func (e *Engine) chooseScout(tk *Token, nowUs uint64) (int32, bool) {
	bestPos := int32(-1)
	bestDist := 0
	scan := func(r int) bool {
		start, n := e.workStart[r], e.workN[r]
		for _, p := range e.workPos[start : start+n] {
			pos := int(p)
			idx := e.T.Idx[pos]
			if e.pendingUntil[idx] > nowUs || !e.needsPixel(pos) {
				continue
			}
			if !tk.HasBrush {
				bestPos = int32(pos)
				return true
			}
			d := manhattan(tk.BrushIdx, idx, e.T.W)
			if bestPos < 0 || d < bestDist {
				bestPos, bestDist = int32(pos), d
			}
		}
		return false
	}
	for r := range e.workN {
		if e.workFast[r] && scan(r) {
			return bestPos, true
		}
	}
	if bestPos >= 0 {
		return bestPos, true
	}
	for r := range e.workN {
		if !e.workFast[r] && scan(r) {
			return bestPos, true
		}
	}
	return bestPos, bestPos >= 0
}

// chooseSurvey turns an idle scout into a low-rate sensor: a correct-colour
// stroke still returns fresh sonar before the delayed public view sees a loss.
func (e *Engine) chooseSurvey(tk *Token, nowUs uint64) (int32, bool) {
	const minIntervalUs = 30_000_000
	if len(e.workPos) == 0 || (tk.HasBrush && (nowUs < tk.BrushT || nowUs-tk.BrushT < minIntervalUs)) {
		return -1, false
	}
	// Keep probes out of the initial build. Latch once the background is
	// 95% correct so a later overwrite does not turn surveying off.
	if !e.surveyMature {
		if nowUs < e.surveyCheckAt {
			return -1, false
		}
		e.surveyCheckAt = nowUs + 1_000_000
		fg := e.T.ForegroundCount()
		missingMax, missing := (e.T.Len()-fg)/20, 0
		for pos := fg; pos < e.T.Len(); pos++ {
			if e.needsPixel(pos) {
				missing++
				if missing > missingMax {
					return -1, false
				}
			}
		}
		e.surveyMature = true
	}
	best := int32(-1)
	var oldest uint64
	bestDist := 0
	start := 0
	if !tk.HasBrush {
		// Avoid making freshly bound scouts all survey the same stroke.
		start = int(tk.Slot) * 997 % len(e.workPos)
	}
	for i := 0; i < len(e.workPos); i++ {
		p := e.workPos[(start+i)%len(e.workPos)]
		pos := int(p)
		idx := e.T.Idx[pos]
		if e.pendingUntil[idx] > nowUs || e.needsPixel(pos) {
			continue
		}
		d := 0
		if tk.HasBrush {
			d = manhattan(tk.BrushIdx, idx, e.T.W)
			if d > 14 || nowUs < tk.BrushT+e.Rules.C0Us+e.Rules.KUs*uint64(d) {
				continue
			}
		}
		seen := e.B.belTick[idx]
		if best < 0 || seen < oldest || (seen == oldest && d < bestDist) {
			best, oldest, bestDist = p, seen, d
		}
	}
	return best, best >= 0
}

// chooseLayer is the cheapest absent pixel of the token's layer. It is the last
// resort after the owned region and the damage auction are clean.
func (e *Engine) chooseLayer(tk *Token, nowUs uint64) (int32, bool) {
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
