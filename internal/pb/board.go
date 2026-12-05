package pb

import (
	"math"
	"math/bits"
	"sort"
	"time"
)

// Board tracks the public picture plus the freshest observation of every pixel.
//
// Every observation carries the tick number it belongs to. A snapshot of version
// V is the truth at tick V; a sonar delivered with TICK n is the truth at tick n.
// Because tick numbers only grow, applying an observation only when its tick is
// not older than the stored one deduplicates stale data from the delayed public
// stream.
// heatTile is the side of one heat-map cell. Repaint activity is aggregated per
// tile so a single noisy pixel cannot dominate a placement decision.
const heatTile = 20

// activityHalfLife is how quickly a tile's repaint counter forgets old changes.
// Placement follows the current activity, so a region that was busy long ago
// but has been quiet since must look quiet again.
const activityHalfLife = 5 * time.Minute

// activitySaturation normalizes a tile's activity into [0,1). A tile repainted
// once per pixel within a half-life is already at ~63%, so heavy hotspots
// saturate instead of dominating the averaged score.
const activitySaturation = float64(heatTile * heatTile)

// canvasWhite is the colour of an empty canvas. White pixels never count as
// occupied terrain because drawing white on white changes nothing.
const canvasWhite = 0xFFFFFFFF

type Board struct {
	W, H    int
	Version uint64 // last applied public version

	pub []uint32
	l1  []uint32
	l2  []uint32

	bel     []uint32
	belTick []uint64
	known   []bool

	// act counts canvas changes that are not ours, per heat tile, and decays with
	// activityHalfLife. actN is the last bump time in nanoseconds. Occupancy is
	// deliberately not stored here: a long-finished picture is still occupied
	// but no longer repainted, and placement should prefer exactly that.
	act     []float64
	actN    []int64
	heatW   int
	heatH   int
	ignore  map[uint32]bool
	liveBad []uint32 // sonar saw a previously-correct pixel overwritten
	liveOK  []uint32 // sonar confirmed a previously-correct pixel
	seen    bool     // first snapshot was taken as the baseline, not as activity

	// revert measures how fast a foreign change is changed back, per heat tile.
	// chgAt is the last change time per pixel; rev is a decayed EMA of 1/latency
	// and revN its sample count. This is the placement signal: a tile whose
	// changes are undone immediately is contested even if it is not "busy".
	chgAt []int64
	rev   []float64
	revN  []int
	revAt []int64
}

// revertHalfLife is how quickly the revert-speed estimate forgets old fights.
// revertMaxGap ignores a pair of changes that are too far apart to be a revert.
const (
	revertHalfLife = 3 * time.Minute
	revertMaxGap   = 10 * time.Minute
	revertSat      = 1.0 / 20.0 // 1/s that maps to ~63% risk
)

// NewBoard creates an empty board of the given size.
func NewBoard(w, h int) *Board {
	b := &Board{W: w, H: h}
	n := w * h
	b.pub = make([]uint32, n)
	b.l1 = make([]uint32, n)
	b.l2 = make([]uint32, n)
	b.bel = make([]uint32, n)
	b.belTick = make([]uint64, n)
	b.known = make([]bool, n)
	b.heatW = (w + heatTile - 1) / heatTile
	b.heatH = (h + heatTile - 1) / heatTile
	b.act = make([]float64, b.heatW*b.heatH)
	b.actN = make([]int64, b.heatW*b.heatH)
	b.chgAt = make([]int64, n)
	b.rev = make([]float64, b.heatW*b.heatH)
	b.revN = make([]int, b.heatW*b.heatH)
	b.revAt = make([]int64, b.heatW*b.heatH)
	b.liveBad = make([]uint32, b.heatW*b.heatH)
	b.liveOK = make([]uint32, b.heatW*b.heatH)
	return b
}

// SetIgnoreColors marks colours produced by our own target. Changes to those
// colours do not raise the canvas heat, so our own painting never makes a
// region look contested.
func (b *Board) SetIgnoreColors(cols []uint32) {
	m := make(map[uint32]bool, len(cols))
	for _, c := range cols {
		m[c] = true
	}
	b.ignore = m
}

func (b *Board) heatIdx(idx uint32) int {
	x, y := int(idx)%b.W, int(idx)/b.W
	return (y/heatTile)*b.heatW + x/heatTile
}

// bumpHeat records one foreign canvas change at idx. The per-tile counter
// decays first, so a burst of changes after a long quiet period starts from the
// residual activity rather than from the old total.
func (b *Board) bumpHeat(idx uint32, col uint32) {
	if len(b.act) == 0 || b.ignore[col] {
		return
	}
	i := b.heatIdx(idx)
	now := time.Now().UnixNano()
	// A second foreign change at a pixel measures how long the previous change
	// survived. Short gaps mean the area is being changed back immediately, which
	// is what actually makes a spot unwinnable.
	if int(idx) < len(b.chgAt) {
		if prev := b.chgAt[idx]; prev > 0 {
			if dt := now - prev; dt > 0 && dt <= int64(revertMaxGap) {
				sec := float64(dt) / float64(time.Second)
				if sec < 1 {
					sec = 1
				}
				sp := 1 / sec
				if b.revN[i] == 0 {
					b.rev[i] = sp
				} else {
					b.rev[i] = 0.6*b.revertAt(i, now) + 0.4*sp
				}
				b.revN[i]++
				b.revAt[i] = now
			}
		}
		b.chgAt[idx] = now
	}
	b.act[i] = b.activityAt(i, now) + 1
	b.actN[i] = now
}

// revertAt returns the decayed revert speed (1/s) of a heat tile at now.
func (b *Board) revertAt(i int, now int64) float64 {
	if i < 0 || i >= len(b.rev) {
		return 0
	}
	v := b.rev[i]
	if v == 0 {
		return 0
	}
	dt := now - b.revAt[i]
	if dt <= 0 {
		return v
	}
	return v * math.Exp2(-float64(dt)/float64(revertHalfLife))
}

// RevertRisk averages, over a rectangle, how quickly changes there are changed
// back. 0 means changes stick; 1 means every change is undone almost at once.
// Unlike the repaint heat it does not care how many changes happened, only how
// long each one survived.
func (b *Board) RevertRisk(x, y, w, h int) float64 {
	if w <= 0 || h <= 0 || b.heatW == 0 {
		return 0
	}
	tx0, tx1 := x/heatTile, (x+w-1)/heatTile
	ty0, ty1 := y/heatTile, (y+h-1)/heatTile
	clamp := func(v, lo, hi int) int {
		if v < lo {
			return lo
		}
		if v > hi {
			return hi
		}
		return v
	}
	tx0, tx1 = clamp(tx0, 0, b.heatW-1), clamp(tx1, 0, b.heatW-1)
	ty0, ty1 = clamp(ty0, 0, b.heatH-1), clamp(ty1, 0, b.heatH-1)
	now := time.Now().UnixNano()
	sum, n := 0.0, 0
	for ty := ty0; ty <= ty1; ty++ {
		for tx := tx0; tx <= tx1; tx++ {
			i := ty*b.heatW + tx
			if b.revN[i] == 0 {
				n++
				continue
			}
			sum += 1 - math.Exp(-b.revertAt(i, now)/revertSat)
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// RevertSamples reports how much revert evidence a rectangle has.
func (b *Board) RevertSamples(x, y, w, h int) int {
	if w <= 0 || h <= 0 || b.heatW == 0 {
		return 0
	}
	tx0, tx1 := x/heatTile, (x+w-1)/heatTile
	ty0, ty1 := y/heatTile, (y+h-1)/heatTile
	total := 0
	for ty := ty0; ty <= ty1; ty++ {
		if ty < 0 || ty >= b.heatH {
			continue
		}
		for tx := tx0; tx <= tx1; tx++ {
			if tx < 0 || tx >= b.heatW {
				continue
			}
			total += b.revN[ty*b.heatW+tx]
		}
	}
	return total
}

// activityAt returns the time-decayed repaint counter of a heat tile at now.
// The counter halves every activityHalfLife.
func (b *Board) activityAt(i int, now int64) float64 {
	if i < 0 || i >= len(b.act) {
		return 0
	}
	v := b.act[i]
	if v == 0 {
		return 0
	}
	dt := now - b.actN[i]
	if dt <= 0 {
		return v
	}
	return v * math.Exp2(-float64(dt)/float64(activityHalfLife))
}

// noteLive records one sonar observation of a pixel that we believed correct.
func (b *Board) noteLive(idx uint32, ok bool) {
	if len(b.liveBad) == 0 {
		return
	}
	i := b.heatIdx(idx)
	if ok {
		b.liveOK[i]++
	} else {
		b.liveBad[i]++
	}
}

// RegionScore sums the decayed repaint activity, token-observed overwrites and
// confirmations over a rectangle. heat is the "directly fetched canvas" signal;
// bad and ok come from live token sonar surveys.
func (b *Board) RegionScore(x, y, w, h int) (heat, bad, ok uint64) {
	if w <= 0 || h <= 0 || b.heatW == 0 {
		return 0, 0, 0
	}
	tx0, tx1 := x/heatTile, (x+w-1)/heatTile
	ty0, ty1 := y/heatTile, (y+h-1)/heatTile
	if tx0 < 0 {
		tx0 = 0
	}
	if ty0 < 0 {
		ty0 = 0
	}
	if tx1 >= b.heatW {
		tx1 = b.heatW - 1
	}
	if ty1 >= b.heatH {
		ty1 = b.heatH - 1
	}
	now := time.Now().UnixNano()
	for ty := ty0; ty <= ty1; ty++ {
		for tx := tx0; tx <= tx1; tx++ {
			i := ty*b.heatW + tx
			heat += uint64(math.Round(b.activityAt(i, now)))
			bad += uint64(b.liveBad[i])
			ok += uint64(b.liveOK[i])
		}
	}
	return heat, bad, ok
}

// RepaintRisk is the mean, over the heat tiles covering a rectangle, of a
// saturating function of their decayed repaint activity. It answers "how often
// is this area actually being repainted right now", which is the signal that
// matters for choosing a spot: a crowded but stable area is safe, while an
// empty area that other players keep painting is not.
func (b *Board) RepaintRisk(x, y, w, h int) float64 {
	if w <= 0 || h <= 0 || b.heatW == 0 || len(b.act) == 0 {
		return 0
	}
	tx0, tx1 := x/heatTile, (x+w-1)/heatTile
	ty0, ty1 := y/heatTile, (y+h-1)/heatTile
	if tx0 < 0 {
		tx0 = 0
	}
	if ty0 < 0 {
		ty0 = 0
	}
	if tx1 >= b.heatW {
		tx1 = b.heatW - 1
	}
	if ty1 >= b.heatH {
		ty1 = b.heatH - 1
	}
	now := time.Now().UnixNano()
	var sum float64
	n := 0
	for ty := ty0; ty <= ty1; ty++ {
		for tx := tx0; tx <= tx1; tx++ {
			a := b.activityAt(ty*b.heatW+tx, now)
			sum += 1 - math.Exp(-a/activitySaturation)
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// ResetLive clears the token survey counters after a relocation.
func (b *Board) ResetLive() {
	for i := range b.liveBad {
		b.liveBad[i], b.liveOK[i] = 0, 0
	}
}

// Occupancy counts, per heat tile, the known pixels painted in a foreign
// colour. White (the empty canvas) and our own palette do not count, so the
// picture is judged against other players' work rather than the blank board.
func (b *Board) Occupancy() []uint32 {
	return b.occupancy(0, 0, 0, 0, true)
}

// OccupancyOutside is Occupancy that knows where our own picture sits: palette
// pixels inside the rectangle are our work and count as empty, while the same
// colours outside it were drawn by someone else and count as occupied. A global
// ignore list would make every drawing that reuses our logo colours (black in
// particular) look like an empty spot.
func (b *Board) OccupancyOutside(x, y, w, h int) []uint32 {
	return b.occupancy(x, y, w, h, false)
}

func (b *Board) occupancy(x, y, w, h int, globalIgnore bool) []uint32 {
	occ := make([]uint32, b.heatW*b.heatH)
	for i, known := range b.known {
		if !known {
			continue
		}
		c := b.bel[i]
		if c == canvasWhite {
			continue
		}
		if b.ignore[c] {
			if globalIgnore {
				continue
			}
			px, py := i%b.W, i/b.W
			if px >= x && px < x+w && py >= y && py < y+h {
				continue
			}
		}
		occ[b.heatIdx(uint32(i))]++
	}
	return occ
}

// ApplySnapshot replaces the public picture and its history layers.
func (b *Board) ApplySnapshot(s *Snapshot) {
	if b.W != s.W || b.H != s.H {
		ignore := b.ignore
		*b = *NewBoard(s.W, s.H)
		b.ignore = ignore
	}
	// A reconnect snapshot is the only direct look at the canvas. Diff it
	// against what we already know to seed the activity map with areas that
	// changed since the last look. The very first snapshot has nothing to be
	// compared against: treating the whole canvas as freshly painted would mark
	// every long-finished picture as a hotspot, so it only sets the baseline.
	if !b.seen {
		b.seen = true
	} else {
		for i, c := range s.Colors {
			if b.pub[i] != c {
				b.bumpHeat(uint32(i), c)
			}
		}
	}
	copy(b.pub, s.Colors)
	if s.L1 != nil && s.L2 != nil {
		copy(b.l1, s.L1)
		copy(b.l2, s.L2)
	} else {
		for i := range b.l1 {
			b.l1[i], b.l2[i] = 0, 0
		}
	}
	for i, c := range s.Colors {
		b.applyObs(uint32(i), c, s.Version)
	}
	b.Version = s.Version
}

// ApplyPublic applies one public increment.
func (b *Board) ApplyPublic(pub *Public) error {
	if b.W == 0 {
		return nil
	}
	w, h := b.W, b.H
	ds, db := 0, 0
	colorAt := 0
	for seg := range pub.SegTick {
		tick := pub.From + uint64(pub.SegTick[seg])
		var key uint32
		for j := uint32(0); j < pub.SegN[seg]; j++ {
			d := uint32(pub.DSmall[ds])
			ds++
			if d == 255 {
				d = pub.DBig[db]
				db++
			}
			key += d
			var idx uint32
			if pub.Order == 0 {
				idx = key
			} else {
				idx = (key%uint32(h))*uint32(w) + key/uint32(h)
			}
			if int(idx) >= len(b.pub) {
				colorAt++
				continue
			}
			wv := pub.Colors[colorAt]
			colorAt++
			old := b.pub[idx]
			var nw uint32
			switch wv {
			case 0:
				nw = b.l1[idx]
			case 1:
				nw = b.l2[idx]
			case 2:
				nw = old
			default:
				nw = wv
			}
			if nw == old {
				b.applyObs(idx, nw, tick)
				continue
			}
			b.l2[idx] = revisit(b.l1[idx], b.l2[idx], old, nw)
			b.l1[idx] = old
			b.pub[idx] = nw
			b.bumpHeat(idx, nw)
			b.applyObs(idx, nw, tick)
		}
	}
	b.Version = pub.To
	return nil
}

func revisit(l1v, l2v, old, nw uint32) uint32 {
	if l1v != old && l1v != nw {
		return l1v
	}
	if l2v != old && l2v != nw {
		return l2v
	}
	return nw
}

// ApplySonar records the sonar cells of one TICK.
func (b *Board) ApplySonar(t *Tick) {
	if b.W == 0 {
		return
	}
	off := DiamondOffsets(t.R)
	for _, s := range t.Sonars {
		cx, cy := int(s.Center)%b.W, int(s.Center)/b.W
		for j, d := range off {
			if j >= len(s.Colors) {
				break
			}
			x, y := cx+d[1], cy+d[0]
			if x < 0 || y < 0 || x >= b.W || y >= b.H {
				continue
			}
			col := s.Colors[j]
			if col == 0 {
				continue
			}
			b.applyObs(uint32(y*b.W+x), col, t.TickNo)
		}
	}
}

func (b *Board) applyObs(idx uint32, color uint32, tick uint64) {
	i := int(idx)
	if i < 0 || i >= len(b.bel) {
		return
	}
	if tick < b.belTick[i] {
		return
	}
	b.bel[i] = color
	b.belTick[i] = tick
	b.known[i] = true
}

// Belief returns the freshest known colour of a pixel.
func (b *Board) Belief(idx uint32) (uint32, bool) {
	i := int(idx)
	if i < 0 || i >= len(b.known) || !b.known[i] {
		return 0, false
	}
	return b.bel[i], true
}

// Target is the picture we want to draw. The foreground is in Hilbert order;
// the background is ordered in rings expanding away from the foreground.
type Target struct {
	W, H     int
	Idx      []uint32 // pixel index, sorted in paint order
	Colors   []uint32 // desired colour, parallel to Idx
	Pos      []int32  // pixel index -> position in Idx, or -1
	PhaseEnd int      // end of the foreground layer; 0 means single phase

	// SrcW/SrcH are the unscaled source dimensions (image pixels or the solid
	// rectangle size) and OffX/OffY the top-left offset used to build this
	// target. They let the bot rebuild the picture at another scale without
	// guessing where it sits on the board.
	SrcW, SrcH int
	OffX, OffY int
	// BasePx is the number of pattern pixels at scale 1, excluding any halo.
	// Automatic sizing compares it with the token capacity so a thick halo at
	// a small scale cannot skew the estimate.
	BasePx int

	// CaptionRects lists the text boxes of the optional caption drawn around
	// the figure (x0,y0,x1,y1 with exclusive right/bottom edges). Text can sit
	// above, below, left and right of the badge, so one bounding box would also
	// cover the figure; the scheduler tests each box instead. An empty list
	// means the target has no caption. A small crew is reserved for these cells
	// so the text stays readable while most tokens move on to the rest.
	CaptionRects [][4]int
}

// HasCaption reports whether the target carries a caption around the figure.
func (t *Target) HasCaption() bool { return len(t.CaptionRects) > 0 }

// InCaption reports whether a board cell belongs to one of the caption boxes.
func (t *Target) InCaption(x, y int) bool {
	for _, r := range t.CaptionRects {
		if x >= r[0] && x < r[2] && y >= r[1] && y < r[3] {
			return true
		}
	}
	return false
}

// Len returns the number of target pixels.
func (t *Target) Len() int { return len(t.Idx) }

// ForegroundCount returns the number of pixels in the foreground layer.
func (t *Target) ForegroundCount() int {
	end := t.PhaseEnd
	if end <= 0 || end > len(t.Idx) {
		end = len(t.Idx)
	}
	return end
}

// Palette returns the distinct colours used by the target, capped at max.
func (t *Target) Palette(max int) []uint32 {
	seen := make(map[uint32]bool, max)
	out := make([]uint32, 0, max)
	for _, c := range t.Colors {
		if seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
		if len(out) >= max {
			break
		}
	}
	return out
}

// ForegroundBounds returns the bounding box of the foreground layer with an
// exclusive right/bottom edge.
func (t *Target) ForegroundBounds() (x0, y0, x1, y1 int, ok bool) {
	end := t.PhaseEnd
	if end <= 0 || end > len(t.Idx) {
		end = len(t.Idx)
	}
	if end == 0 {
		return 0, 0, 0, 0, false
	}
	x0, y0 = t.W, t.H
	x1, y1 = -1, -1
	for _, idx := range t.Idx[:end] {
		x, y := int(idx)%t.W, int(idx)/t.W
		if x < x0 {
			x0 = x
		}
		if y < y0 {
			y0 = y
		}
		if x > x1 {
			x1 = x
		}
		if y > y1 {
			y1 = y
		}
	}
	if x1 < x0 || y1 < y0 {
		return 0, 0, 0, 0, false
	}
	return x0, y0, x1 + 1, y1 + 1, true
}

type targetEntry struct {
	d   uint32
	idx uint32
	col uint32
}

func collectTarget(w, h int, keep func(x, y int) (uint32, bool)) []targetEntry {
	items := make([]targetEntry, 0, w*h/4)
	n := uint32(1)
	for n < uint32(maxInt(w, h)) {
		n <<= 1
	}
	pow := bits.Len32(n - 1)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			col, ok := keep(x, y)
			if !ok {
				continue
			}
			items = append(items, targetEntry{hilbertXY(uint32(x), uint32(y), pow), uint32(y*w + x), col})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].d < items[j].d })
	return items
}

// BuildTarget collects every pixel accepted by keep and sorts them along a
// Hilbert curve so that consecutive entries are spatially close.
func BuildTarget(w, h int, keep func(x, y int) (uint32, bool)) *Target {
	return BuildLayeredTarget(w, h, keep, nil)
}

// BuildLayeredTarget builds a two-phase target. The foreground is painted
// first; once every foreground pixel is correct the scheduler moves on to the
// background. PhaseEnd records where the foreground ends.
func BuildLayeredTarget(w, h int, fg, bg func(x, y int) (uint32, bool)) *Target {
	fgItems := collectTarget(w, h, fg)
	var bgItems []targetEntry
	if bg != nil {
		bgItems = collectTarget(w, h, bg)
		orderBackgroundByDistance(bgItems, fgItems, w, h)
	}
	t := &Target{W: w, H: h, Pos: make([]int32, w*h), PhaseEnd: 0}
	for i := range t.Pos {
		t.Pos[i] = -1
	}
	items := make([]targetEntry, 0, len(fgItems)+len(bgItems))
	items = append(items, fgItems...)
	items = append(items, bgItems...)
	t.Idx = make([]uint32, len(items))
	t.Colors = make([]uint32, len(items))
	for i, e := range items {
		t.Idx[i] = e.idx
		t.Colors[i] = e.col
		t.Pos[e.idx] = int32(i)
	}
	if bg != nil {
		t.PhaseEnd = len(fgItems)
	}
	return t
}

// orderBackgroundByDistance reorders background pixels so they radiate away
// from the foreground: pixels are grouped by grid distance to the nearest
// foreground cell and kept in Hilbert order inside each ring.
//
// A thin, knot-like logo is mostly white strokes on a white canvas, and its
// negative space (the holes between the strokes) is background. Filling the
// board in plain Hilbert order starts in one corner and only reaches the logo
// much later, so the logo sits on a white island for a long time. Rings invert
// that: the holes enclosed by the strokes are one cell away and get darkened
// first, the black halo grows outward from the silhouette, and all symmetric
// lobes advance together instead of one at a time.
//
// The holes trapped inside the strokes get an extra boost: they cannot be
// reached from the background's outer border without crossing the pattern, so
// they are painted before the surrounding ring. That turns loose strokes into
// part of a solid mark early instead of leaving white gaps inside it.
func orderBackgroundByDistance(items, fg []targetEntry, w, h int) {
	if len(items) == 0 || len(fg) == 0 {
		return
	}
	isBG := make([]bool, w*h)
	for _, e := range items {
		isBG[e.idx] = true
	}
	// Flood the background from its own outer border. Anything the flood cannot
	// reach is a pocket enclosed by the pattern.
	reached := make([]bool, w*h)
	queue := make([]int32, 0, len(items))
	x0, y0, x1, y1 := w, h, -1, -1
	for _, e := range items {
		x, y := int(e.idx)%w, int(e.idx)/w
		if x < x0 {
			x0 = x
		}
		if y < y0 {
			y0 = y
		}
		if x > x1 {
			x1 = x
		}
		if y > y1 {
			y1 = y
		}
	}
	seed := func(idx int32) {
		if !isBG[idx] || reached[idx] {
			return
		}
		reached[idx] = true
		queue = append(queue, idx)
	}
	for x := x0; x <= x1; x++ {
		seed(int32(y0*w + x))
		seed(int32(y1*w + x))
	}
	for y := y0; y <= y1; y++ {
		seed(int32(y*w + x0))
		seed(int32(y*w + x1))
	}
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		x, y := int(cur)%w, int(cur)/w
		for _, d := range [4][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
			nx, ny := x+d[0], y+d[1]
			if nx < 0 || ny < 0 || nx >= w || ny >= h {
				continue
			}
			seed(int32(ny*w + nx))
		}
	}
	pocket := func(idx uint32) bool { return !reached[idx] }

	dist := make([]int32, w*h)
	for i := range dist {
		dist[i] = -1
	}
	queue = queue[:0]
	for _, e := range fg {
		if dist[e.idx] < 0 {
			dist[e.idx] = 0
			queue = append(queue, int32(e.idx))
		}
	}
	// 8-neighbour BFS gives Chebyshev rings, which around a diagonal stroke
	// look rounder than 4-neighbour Manhattan rings.
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		x, y := int(cur)%w, int(cur)/w
		nd := dist[cur] + 1
		for dy := -1; dy <= 1; dy++ {
			ny := y + dy
			if ny < 0 || ny >= h {
				continue
			}
			for dx := -1; dx <= 1; dx++ {
				if dx == 0 && dy == 0 {
					continue
				}
				nx := x + dx
				if nx < 0 || nx >= w {
					continue
				}
				ni := int32(ny*w + nx)
				if dist[ni] < 0 {
					dist[ni] = nd
					queue = append(queue, ni)
				}
			}
		}
	}
	rank := func(e targetEntry) int32 {
		if pocket(e.idx) {
			return -1
		}
		return dist[e.idx]
	}
	sort.Slice(items, func(i, j int) bool {
		ri, rj := rank(items[i]), rank(items[j])
		if ri != rj {
			return ri < rj
		}
		return items[i].d < items[j].d
	})
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// hilbertXY maps (x, y) on a 2^pow square to a Hilbert curve distance.
func hilbertXY(x, y uint32, pow int) uint32 {
	n := uint32(1) << pow
	var d uint32
	for s := n / 2; s > 0; s >>= 1 {
		var rx, ry uint32
		if x&s > 0 {
			rx = 1
		}
		if y&s > 0 {
			ry = 1
		}
		d += s * s * ((3 * rx) ^ ry)
		if ry == 0 {
			if rx == 1 {
				x = n - 1 - x
				y = n - 1 - y
			}
			x, y = y, x
		}
	}
	return d
}
