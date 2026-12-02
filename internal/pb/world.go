package pb

import (
	"math/rand"
)

const (
	W       = 1000
	H       = 600
	TotalPx = W * H

	ColorWhite uint32 = 0xFFFFFFFF
	ColorRed   uint32 = 0xFF2020FF
)

func RGB(r, g, b uint8) uint32 {
	return uint32(r) | uint32(g)<<8 | uint32(b)<<16 | 0xFF000000
}

// Config mirrors the protocol's economics and visibility rules.
type Config struct {
	BaseCostUs    int64 // c0
	PerPxUs       int64 // k per manhattan pixel
	PublicDelayUs int64 // public stream delay
	SonarR        int   // sonar radius (manhattan)
	TileSize      int
}

func ProdConfig() Config {
	return Config{BaseCostUs: 10_000_000, PerPxUs: 1_000_000, PublicDelayUs: 600_000_000, SonarR: 2, TileSize: 32}
}

func TestConfig() Config {
	return Config{BaseCostUs: 1_000_000, PerPxUs: 100_000, PublicDelayUs: 60_000_000, SonarR: 2, TileSize: 32}
}

type feedEvent struct {
	pos   int32
	color uint32
	t     int64
	seq   int64 // global monotonic version of the true-board change
}

// Tile is a coarse spatial bucket used by the scheduler for repair/patrol scan.
type Tile struct {
	ValueSum  int64
	WrongCnt  int32
	WrongVal  int64
	FreshVal  int64 // value of known-wrong pixels that were previously verified correct
	LastSweep int64 // last time a token painted inside this tile
	X0, Y0    int16
	X1, Y1    int16
}

// Painter is one paint token (one brush).
type Painter struct {
	ID       int
	X, Y     int
	Placed   bool
	NextFree int64
	Chunk    int // -1 = roamer
	Cursor   int

	Paints  int64
	JumpPx  int64
	Wasted  int64 // painted a pixel that was already target color in true board
	Repairs int64 // paints that changed true board from wrong -> target
	Fills   int64
	Patrols int64
}

// World is the full simulation state: truth, target, our belief, and stats.
type World struct {
	Cfg     Config
	Initial []uint32
	Target  []uint32
	True    []uint32
	Belief  []uint32
	Value   []uint16 // importance weight (0..1000)
	KnownAt []int64

	// Version stamps give every true-board change a global order so that a
	// delayed public-feed event can never overwrite newer knowledge observed
	// directly (own paint / sonar), even when timestamps tie.
	Seq       int64
	TrueSeq   []int64 // seq of the last change applied to True[pos]
	BeliefSeq []int64 // highest seq already reflected in Belief[pos]

	ChunkOf    []int32
	ChunkPix   [][]int32
	ChunkWrong []int32
	ChunkValue []int64
	WorkTotal  int

	Tiles  []Tile
	TileNX int
	TileNY int

	Tokens    []*Painter
	Attackers []*Attacker

	WrongValTotal int64 // value-weighted known-wrong in belief
	FreshValTotal int64 // subset of WrongValTotal that was previously correct (attack damage)
	Fresh         []bool
	FreshTiles    map[int]struct{}

	feed     []feedEvent
	feedHead int

	// attack discovery counters, 10 x 60s buckets per chunk + global
	atkCnt  []int32
	atkMin  []int64
	atkGCnt [10]int32
	atkGMin [10]int64

	Rng *rand.Rand
	Now int64

	DiscoveredWrong int64 // total pixels discovered wrong (for diagnostics)
	RepairedWrong   int64
}

func NewWorld(cfg Config, target []uint32, value []uint16, nTok int, seed int64) *World {
	w := &World{Cfg: cfg, Target: target, Value: value, Rng: rand.New(rand.NewSource(seed))}
	w.Initial = make([]uint32, TotalPx)
	w.True = make([]uint32, TotalPx)
	w.Belief = make([]uint32, TotalPx)
	w.KnownAt = make([]int64, TotalPx)
	w.TrueSeq = make([]int64, TotalPx)
	w.BeliefSeq = make([]int64, TotalPx)
	w.ChunkOf = make([]int32, TotalPx)
	w.Fresh = make([]bool, TotalPx)
	w.FreshTiles = make(map[int]struct{})
	for i := 0; i < TotalPx; i++ {
		w.Initial[i] = ColorWhite
		w.True[i] = ColorWhite
		w.Belief[i] = ColorWhite
		w.ChunkOf[i] = -1
	}
	w.TileNX = (W + cfg.TileSize - 1) / cfg.TileSize
	w.TileNY = (H + cfg.TileSize - 1) / cfg.TileSize
	w.Tiles = make([]Tile, w.TileNX*w.TileNY)
	for ty := 0; ty < w.TileNY; ty++ {
		for tx := 0; tx < w.TileNX; tx++ {
			ti := ty*w.TileNX + tx
			t := &w.Tiles[ti]
			t.X0 = int16(tx * cfg.TileSize)
			t.Y0 = int16(ty * cfg.TileSize)
			t.X1 = int16(minInt((tx+1)*cfg.TileSize, W) - 1)
			t.Y1 = int16(minInt((ty+1)*cfg.TileSize, H) - 1)
		}
	}
	for p := 0; p < TotalPx; p++ {
		w.Tiles[w.tileOf(p)].ValueSum += int64(w.Value[p])
	}
	w.buildChunks(nTok)
	for i := 0; i < nTok; i++ {
		p := &Painter{ID: i, Chunk: -1}
		if i < len(w.ChunkPix) {
			p.Chunk = i
		}
		w.Tokens = append(w.Tokens, p)
	}
	return w
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func absInt(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

func (w *World) tileOf(p int) int {
	return (p/W)/w.Cfg.TileSize*w.TileNX + (p%W)/w.Cfg.TileSize
}

// buildChunks splits the "work pixels" (target != initial) into n value-balanced
// compact chunks along a Hilbert curve. This is the core N-adaptation: chunk
// area shrinks as token count grows, and each token owns one compact region.
func (w *World) buildChunks(n int) {
	var pix []int32
	const ord = 1024
	for d := 0; d < ord*ord; d++ {
		x, y := hilbertXY(ord, d)
		if x >= W || y >= H {
			continue
		}
		p := y*W + x
		if w.Target[p] != w.Initial[p] {
			pix = append(pix, int32(p))
		}
	}
	m := n
	if len(pix) < m {
		m = len(pix)
	}
	if m < 1 {
		m = 1
	}
	w.WorkTotal = len(pix)
	w.ChunkPix = make([][]int32, m)
	w.ChunkWrong = make([]int32, m)
	w.ChunkValue = make([]int64, m)
	w.atkCnt = make([]int32, m*10)
	w.atkMin = make([]int64, m*10)
	for i := range w.atkMin {
		w.atkMin[i] = -1 << 60
	}
	for i := range w.atkGMin {
		w.atkGMin[i] = -1 << 60
	}
	var total float64
	for _, p := range pix {
		total += float64(w.Value[p])
	}
	per := total / float64(m)
	ci := 0
	var acc float64
	for _, p := range pix {
		for ci < m-1 && acc >= per*float64(ci+1) {
			ci++
		}
		w.ChunkPix[ci] = append(w.ChunkPix[ci], p)
		w.ChunkValue[ci] += int64(w.Value[p])
		w.ChunkOf[p] = int32(ci)
		w.ChunkWrong[ci]++
		val := int64(w.Value[p])
		w.WrongValTotal += val
		tl := &w.Tiles[w.tileOf(int(p))]
		tl.WrongCnt++
		tl.WrongVal += val
		acc += float64(w.Value[p])
	}
}

func hilbertXY(n, d int) (int, int) {
	x, y := 0, 0
	t := d
	for s := 1; s < n; s <<= 1 {
		rx := 1 & (t >> 1)
		ry := 1 & (t ^ rx)
		if ry == 0 {
			if rx == 1 {
				x = s - 1 - x
				y = s - 1 - y
			}
			x, y = y, x
		}
		x += s * rx
		y += s * ry
		t >>= 2
	}
	return x, y
}

// observe records new knowledge about a pixel. seq is the global version of the
// true-board state being reported; older versions are ignored so the delayed
// public feed cannot roll back fresher direct observations.
func (w *World) observe(pos int, c uint32, t int64, seq int64) {
	if seq <= w.BeliefSeq[pos] {
		return
	}
	if c == w.Belief[pos] {
		w.BeliefSeq[pos] = seq
		w.KnownAt[pos] = t
		return
	}
	oldWrong := w.Belief[pos] != w.Target[pos]
	prevKnown := w.KnownAt[pos]
	w.Belief[pos] = c
	w.BeliefSeq[pos] = seq
	w.KnownAt[pos] = t
	newWrong := c != w.Target[pos]
	if oldWrong == newWrong {
		return
	}
	ti := w.tileOf(pos)
	tl := &w.Tiles[ti]
	val := int64(w.Value[pos])
	ch := w.ChunkOf[pos]
	if newWrong {
		w.WrongValTotal += val
		tl.WrongCnt++
		tl.WrongVal += val
		if prevKnown > 0 {
			w.Fresh[pos] = true
			w.FreshValTotal += val
			tl.FreshVal += val
			w.FreshTiles[ti] = struct{}{}
		}
		if ch >= 0 {
			w.ChunkWrong[ch]++
		}
		w.DiscoveredWrong++
		w.noteDiscovery(pos, t)
	} else {
		w.WrongValTotal -= val
		tl.WrongCnt--
		tl.WrongVal -= val
		if w.Fresh[pos] {
			w.Fresh[pos] = false
			w.FreshValTotal -= val
			tl.FreshVal -= val
			if tl.FreshVal <= 0 {
				delete(w.FreshTiles, ti)
			}
		}
		if ch >= 0 {
			w.ChunkWrong[ch]--
		}
		w.RepairedWrong++
	}
}

func (w *World) noteDiscovery(pos int, t int64) {
	minute := t / 60_000_000
	gi := int(minute % 10)
	if w.atkGMin[gi] != minute {
		w.atkGMin[gi] = minute
		w.atkGCnt[gi] = 0
	}
	w.atkGCnt[gi]++
	ch := w.ChunkOf[pos]
	if ch < 0 {
		return
	}
	idx := int(ch)*10 + gi
	if w.atkMin[idx] != minute {
		w.atkMin[idx] = minute
		w.atkCnt[idx] = 0
	}
	w.atkCnt[idx]++
}

func (w *World) chunkRate(ch int, t int64) float64 {
	if ch < 0 {
		return w.globalRate(t)
	}
	cur := t / 60_000_000
	base := ch * 10
	var sum int64
	for i := 0; i < 10; i++ {
		if w.atkMin[base+i] >= cur-9 {
			sum += int64(w.atkCnt[base+i])
		}
	}
	return float64(sum) / 10.0
}

func (w *World) globalRate(t int64) float64 {
	cur := t / 60_000_000
	var sum int64
	for i := 0; i < 10; i++ {
		if w.atkGMin[i] >= cur-9 {
			sum += int64(w.atkGCnt[i])
		}
	}
	return float64(sum) / 10.0
}

func (w *World) setTrue(pos int, c uint32, t int64) bool {
	if w.True[pos] == c {
		return false
	}
	w.True[pos] = c
	w.Seq++
	w.TrueSeq[pos] = w.Seq
	w.feed = append(w.feed, feedEvent{int32(pos), c, t, w.Seq})
	return true
}

func (w *World) applyFeed(t int64) {
	for w.feedHead < len(w.feed) {
		ev := w.feed[w.feedHead]
		if ev.t+w.Cfg.PublicDelayUs > t {
			break
		}
		w.feedHead++
		// Replay with the event's own timestamp and version: a delayed event
		// describes the board as of ev.t, so it must never overwrite newer
		// knowledge (e.g. a repair that happened after the attack was published).
		w.observe(int(ev.pos), ev.color, ev.t, ev.seq)
	}
	if w.feedHead > 4096 && w.feedHead*2 > len(w.feed) {
		n := copy(w.feed, w.feed[w.feedHead:])
		w.feed = w.feed[:n]
		w.feedHead = 0
	}
}

// move returns the cooldown cost of moving the brush to (x,y) and updates it.
func (w *World) move(p *Painter, x, y int) int64 {
	d := 0
	if p.Placed {
		d = absInt(p.X-x) + absInt(p.Y-y)
	}
	p.JumpPx += int64(d)
	p.X, p.Y = x, y
	p.Placed = true
	return w.Cfg.BaseCostUs + w.Cfg.PerPxUs*int64(d)
}

// defenderPaint paints the target color at pos, updates belief/sonar/stats.
func (w *World) defenderPaint(p *Painter, pos int, t int64) {
	c := w.Target[pos]
	if w.True[pos] == c {
		p.Wasted++
	} else {
		p.Repairs++
	}
	w.setTrue(pos, c, t)
	w.observe(pos, c, t, w.TrueSeq[pos])
	w.sonar(pos, t)
	w.Tiles[w.tileOf(pos)].LastSweep = t
}

func (w *World) sonar(pos int, t int64) {
	x, y := pos%W, pos/W
	r := w.Cfg.SonarR
	for dy := -r; dy <= r; dy++ {
		for dx := -r; dx <= r; dx++ {
			if absInt(dx)+absInt(dy) > r {
				continue
			}
			nx, ny := x+dx, y+dy
			if nx < 0 || nx >= W || ny < 0 || ny >= H {
				continue
			}
			np := ny*W + nx
			w.observe(np, w.True[np], t, w.TrueSeq[np])
		}
	}
}

func (w *World) attackerPaint(a *Attacker, pos int, t int64) {
	if w.True[pos] == ColorRed {
		a.P.Wasted++
	}
	w.setTrue(pos, ColorRed, t)
}

func (w *World) tileDist(p *Painter, ti int) int {
	t := &w.Tiles[ti]
	if !p.Placed {
		return 0
	}
	dx := 0
	if p.X < int(t.X0) {
		dx = int(t.X0) - p.X
	} else if p.X > int(t.X1) {
		dx = p.X - int(t.X1)
	}
	dy := 0
	if p.Y < int(t.Y0) {
		dy = int(t.Y0) - p.Y
	} else if p.Y > int(t.Y1) {
		dy = p.Y - int(t.Y1)
	}
	return dx + dy
}

// peekChunkWrong returns the next wrong pixel in the token's chunk following
// a Hilbert-ordered cursor. The cursor is not advanced; the caller advances it
// only if it actually decides to paint this pixel.
func (w *World) peekChunkWrong(p *Painter) (pos int, idx int, ok bool) {
	ch := p.Chunk
	if ch < 0 {
		return 0, 0, false
	}
	pix := w.ChunkPix[ch]
	n := len(pix)
	if n == 0 {
		return 0, 0, false
	}
	for i := 0; i < n; i++ {
		j := p.Cursor + i
		if j >= n {
			j -= n
		}
		pp := int(pix[j])
		if w.Belief[pp] != w.Target[pp] {
			return pp, j, true
		}
	}
	return 0, 0, false
}

func (w *World) advanceCursor(p *Painter, idx int) {
	n := len(w.ChunkPix[p.Chunk])
	p.Cursor = idx + 1
	if p.Cursor >= n {
		p.Cursor = 0
	}
}

func (w *World) pixCost(p *Painter, pos int) float64 {
	d := 0
	if p.Placed {
		d = absInt(p.X-pos%W) + absInt(p.Y-pos/W)
	}
	return float64(w.Cfg.BaseCostUs) + float64(w.Cfg.PerPxUs)*float64(d)
}
