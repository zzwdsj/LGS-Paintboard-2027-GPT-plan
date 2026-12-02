package pb

import "math"

type Action int

const (
	ActFill Action = iota
	ActRepair
	ActPatrol
	ActIdle
)

type Scheduler interface {
	Name() string
	Pick(w *World, p *Painter, t int64) (x, y int, act Action, ok bool)
}

// ---------------- shared helpers ----------------

// bestRepair chooses the highest value-per-second known-wrong pixel globally.
// Because the belief only contains pixels that still differ from the target,
// this single auction covers both unstarted fill and re-repair of attack
// damage; distance is already priced into the per-pixel cost, so a token only
// jumps far when the value density outside its chunk genuinely pays for it.
func (w *World) bestRepair(p *Painter, maxJump int, t int64) (int, int, bool) {
	if w.WrongValTotal <= 0 {
		return 0, 0, false
	}
	best := 0.0
	bestTi := -1
	for ti := range w.Tiles {
		tl := &w.Tiles[ti]
		if tl.WrongVal <= 0 {
			continue
		}
		if maxJump > 0 && w.tileDist(p, ti) > maxJump {
			continue
		}
		cost := float64(w.Cfg.BaseCostUs) + float64(w.Cfg.PerPxUs)*float64(w.tileDist(p, ti))
		sc := float64(tl.WrongVal) / cost
		if sc > best {
			best = sc
			bestTi = ti
		}
	}
	if bestTi < 0 {
		return 0, 0, false
	}
	tl := &w.Tiles[bestTi]
	bestPx := -1
	bs := 0.0
	for y := int(tl.Y0); y <= int(tl.Y1); y++ {
		row := y * W
		for x := int(tl.X0); x <= int(tl.X1); x++ {
			pos := row + x
			if w.Belief[pos] == w.Target[pos] {
				continue
			}
			d := 0
			if p.Placed {
				d = absInt(p.X-x) + absInt(p.Y-y)
			}
			cost := float64(w.Cfg.BaseCostUs) + float64(w.Cfg.PerPxUs)*float64(d)
			sc := float64(w.Value[pos]+1) / cost
			if sc > bs {
				bs = sc
				bestPx = pos
			}
		}
	}
	if bestPx < 0 {
		return 0, 0, false
	}
	return bestPx % W, bestPx / W, true
}

// ---------------- FIFO baseline: global nearest wrong, no patrol ----------------

type FIFO struct{}

func (FIFO) Name() string { return "fifo" }

func (FIFO) Pick(w *World, p *Painter, t int64) (int, int, Action, bool) {
	if x, y, ok := w.bestRepair(p, 0, t); ok {
		return x, y, ActFill, true
	}
	return 0, 0, ActIdle, false
}

// ---------------- Static chunks baseline: fill own chunk only ----------------

type Static struct{}

func (Static) Name() string { return "static" }

func (Static) Pick(w *World, p *Painter, t int64) (int, int, Action, bool) {
	if p.Chunk >= 0 && w.ChunkWrong[p.Chunk] > 0 {
		if pos, idx, ok := w.peekChunkWrong(p); ok {
			w.advanceCursor(p, idx)
			return pos % W, pos / W, ActFill, true
		}
	}
	return 0, 0, ActIdle, false
}

// bestChunkFresh returns the most worthwhile attack-damaged pixel inside the
// token's own chunk. Damaged pixels are visited out of cursor order because a
// single Hilbert lap can take tens of minutes; the fresh queue lets a token
// repair nearby regressions immediately.
func (w *World) bestChunkFresh(p *Painter) (int, float64, bool) {
	ch := p.Chunk
	if ch < 0 {
		return 0, 0, false
	}
	best := 0.0
	bp := -1
	for _, q := range w.ChunkPix[ch] {
		pos := int(q)
		if !w.Fresh[pos] {
			continue
		}
		sc := float64(w.Value[pos]+1) / w.pixCost(p, pos)
		if sc > best {
			best = sc
			bp = pos
		}
	}
	return bp, best, bp >= 0
}

// Partitioned keeps every token inside its own compact chunk. It fills along
// the Hilbert cursor and immediately patches fresh attack damage in the same
// chunk. Chunk size shrinks with token count, so each token's guard radius
// adapts to N automatically.
type Partitioned struct{}

func (Partitioned) Name() string { return "partitioned" }

func (Partitioned) Pick(w *World, p *Painter, t int64) (int, int, Action, bool) {
	if p.Chunk >= 0 && w.ChunkWrong[p.Chunk] > 0 {
		if pos, _, ok := w.bestChunkFresh(p); ok {
			return pos % W, pos / W, ActRepair, true
		}
		if pos, idx, ok := w.peekChunkWrong(p); ok {
			w.advanceCursor(p, idx)
			return pos % W, pos / W, ActFill, true
		}
	}
	return 0, 0, ActIdle, false
}

// ---------------- Adaptive scheduler ----------------
//
// Two phases, both driven purely by the belief:
//  1. Fill the token's own compact Hilbert chunk in cursor order. Staying local
//     keeps the per-paint cooldown near c0, which maximizes raw throughput.
//  2. Once the chunk is clean, enter a global value-per-second auction that
//     covers every known-wrong pixel on the board (unstarted work as well as
//     fresh attack damage). Distance is priced in, so the token only leaves its
//     neighborhood when the value density elsewhere pays for the jump.
//
// Chunk area is WorkTotal/N, so with more tokens both the local region and the
// natural guard radius shrink automatically. No attack-specific patrol is
// needed: the delayed public feed already exposes every change, and sweeping
// was measured to lose to simply repairing the feed backlog.
type AdaptiveParams struct {
	MaxJump  int     // fixed px cap on cross-chunk repair jumps (>0 = fixed, <0 = unlimited)
	MaxJumpK float64 // auto cap: K * sqrt(avg chunk area) when MaxJump == 0
}

func DefaultAdaptiveParams() AdaptiveParams {
	return AdaptiveParams{MaxJump: 0, MaxJumpK: 0}
}

type Adaptive struct {
	P AdaptiveParams
}

func (a *Adaptive) Name() string { return "adaptive" }

// maxJump derives the repair radius from the average chunk extent. With more
// tokens each chunk is smaller, so a token should not chase damage far outside
// its own neighborhood; with few tokens the radius grows accordingly. By
// default (both zero) the jump is unlimited and the cost model does the
// throttling, which measured best.
func (a *Adaptive) maxJump(w *World) int {
	if a.P.MaxJump > 0 {
		return a.P.MaxJump
	}
	if a.P.MaxJumpK <= 0 {
		return 0
	}
	m := len(w.ChunkPix)
	if m < 1 || w.WorkTotal < 1 {
		return 0
	}
	avg := float64(w.WorkTotal) / float64(m)
	return int(a.P.MaxJumpK * math.Sqrt(avg))
}

func (a *Adaptive) Pick(w *World, p *Painter, t int64) (int, int, Action, bool) {
	if p.Chunk >= 0 && w.ChunkWrong[p.Chunk] > 0 {
		if pos, idx, ok := w.peekChunkWrong(p); ok {
			w.advanceCursor(p, idx)
			return pos % W, pos / W, ActFill, true
		}
	}
	if x, y, ok := w.bestRepair(p, a.maxJump(w), t); ok {
		return x, y, ActRepair, true
	}
	return 0, 0, ActIdle, false
}
