package pb

import (
	"container/heap"
)

type Sample struct {
	T          int64
	Wrong      int64 // unweighted wrong pixels
	WrongVal   int64 // value-weighted wrong
	KnownWrong int64 // belief-based known wrong value
}

type RunResult struct {
	Target string
	Attack string
	Sched  string
	N      int

	Samples    []Sample
	ValueTotal int64

	Paints  int64
	Wasted  int64
	Repairs int64
	JumpPx  int64
	Patrols int64

	DiscoveredWrong int64
	RepairedWrong   int64

	AtkPaints    int64
	AtkDestroyed int64
	AtkJumpPx    int64

	FinalWrong    int64
	FinalWrongVal int64
}

func (r *RunResult) FinalWeighted() float64 {
	if r.ValueTotal == 0 {
		return 0
	}
	return float64(r.FinalWrongVal) / float64(r.ValueTotal)
}

func (r *RunResult) FinalUnweighted() float64 {
	return float64(r.FinalWrong) / float64(TotalPx)
}

// AUCWeighted integrates weighted error over the run, normalized by duration.
func (r *RunResult) AUCWeighted() float64 {
	return r.auc(func(s Sample) float64 { return float64(s.WrongVal) / float64(r.ValueTotal) })
}

func (r *RunResult) AUCUnweighted() float64 {
	return r.auc(func(s Sample) float64 { return float64(s.Wrong) / float64(TotalPx) })
}

func (r *RunResult) auc(f func(Sample) float64) float64 {
	if len(r.Samples) < 2 {
		return 0
	}
	var area float64
	for i := 1; i < len(r.Samples); i++ {
		dt := float64(r.Samples[i].T - r.Samples[i-1].T)
		area += dt * (f(r.Samples[i-1]) + f(r.Samples[i])) / 2
	}
	dur := float64(r.Samples[len(r.Samples)-1].T - r.Samples[0].T)
	if dur <= 0 {
		return 0
	}
	return area / dur
}

type ev struct {
	t    int64
	kind uint8 // 0 token, 1 attacker
	id   int32
}

type evHeap []ev

func (h evHeap) Len() int      { return len(h) }
func (h evHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h evHeap) Less(i, j int) bool {
	if h[i].t != h[j].t {
		return h[i].t < h[j].t
	}
	return h[i].id < h[j].id
}
func (h *evHeap) Push(x interface{}) { *h = append(*h, x.(ev)) }
func (h *evHeap) Pop() interface{} {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

const idlePollUs = 5_000_000

func Run(target []uint32, value []uint16, attackName string, n int, s Scheduler, durUs int64, seed int64, cfg Config, atkMul float64) *RunResult {
	w := NewWorld(cfg, target, value, n, seed)
	akCfg := AttacksByName(attackName)
	aid := 0
	for _, ac := range akCfg {
		cnt := ac.Count
		if atkMul > 0 && atkMul != 1 {
			cnt = int(float64(ac.Count) * atkMul)
			if cnt < 1 {
				cnt = 1
			}
		}
		for i := 0; i < cnt; i++ {
			a := &Attacker{ID: aid, Cfg: ac}
			w.Attackers = append(w.Attackers, a)
			aid++
		}
	}

	res := &RunResult{Target: "", Attack: attackName, Sched: s.Name(), N: n}
	for i := 0; i < TotalPx; i++ {
		res.ValueTotal += int64(value[i])
	}

	h := &evHeap{}
	for _, p := range w.Tokens {
		heap.Push(h, ev{t: 0, kind: 0, id: int32(p.ID)})
	}
	for _, a := range w.Attackers {
		st := a.Cfg.StartUs
		if st < 0 {
			st = 0
		}
		heap.Push(h, ev{t: st, kind: 1, id: int32(a.ID)})
	}

	sampleEvery := int64(30_000_000)
	nextSample := int64(0)
	res.Samples = append(res.Samples, w.sample(0))
	nextSample = sampleEvery

	processed := 0
	for h.Len() > 0 {
		e := heap.Pop(h).(ev)
		if e.t > durUs {
			break
		}
		w.Now = e.t
		w.applyFeed(e.t)
		if e.kind == 0 {
			p := w.Tokens[e.id]
			x, y, act, ok := s.Pick(w, p, e.t)
			if !ok {
				heap.Push(h, ev{t: e.t + idlePollUs, kind: 0, id: e.id})
			} else {
				cost := w.move(p, x, y)
				p.Paints++
				if act == ActFill {
					p.Fills++
				} else if act == ActPatrol {
					p.Patrols++
				}
				w.defenderPaint(p, y*W+x, e.t)
				heap.Push(h, ev{t: e.t + cost, kind: 0, id: e.id})
			}
		} else {
			a := w.Attackers[e.id]
			start := a.Cfg.StartUs
			if e.t < start {
				heap.Push(h, ev{t: start, kind: 1, id: e.id})
				continue
			}
			if a.Cfg.Duty > 0 && a.Cfg.Duty < 1 && a.Cfg.PeriodUs > 0 {
				phase := (e.t - start) % a.Cfg.PeriodUs
				active := int64(float64(a.Cfg.PeriodUs) * a.Cfg.Duty)
				if phase >= active {
					heap.Push(h, ev{t: e.t + (a.Cfg.PeriodUs - phase), kind: 1, id: e.id})
					continue
				}
			}
			x, y := a.nextTarget(w)
			cost := w.move(&a.P, x, y)
			a.P.Paints++
			w.attackerPaint(a, y*W+x, e.t)
			heap.Push(h, ev{t: e.t + cost, kind: 1, id: e.id})
		}
		for nextSample <= w.Now && nextSample <= durUs {
			res.Samples = append(res.Samples, w.sample(nextSample))
			nextSample += sampleEvery
		}
		processed++
		if processed > 80_000_000 {
			break
		}
	}
	// final sample at duration
	if len(res.Samples) == 0 || res.Samples[len(res.Samples)-1].T < durUs {
		res.Samples = append(res.Samples, w.sample(durUs))
	}

	for _, p := range w.Tokens {
		res.Paints += p.Paints
		res.Wasted += p.Wasted
		res.Repairs += p.Repairs
		res.JumpPx += p.JumpPx
		res.Patrols += p.Patrols
	}
	res.DiscoveredWrong = w.DiscoveredWrong
	res.RepairedWrong = w.RepairedWrong
	for _, a := range w.Attackers {
		res.AtkPaints += a.P.Paints
		res.AtkDestroyed += a.P.Paints - a.P.Wasted
		res.AtkJumpPx += a.P.JumpPx
	}
	last := res.Samples[len(res.Samples)-1]
	res.FinalWrong = last.Wrong
	res.FinalWrongVal = last.WrongVal
	return res
}

func (w *World) sample(t int64) Sample {
	var wrong, wrongVal int64
	for p := 0; p < TotalPx; p++ {
		if w.True[p] != w.Target[p] {
			wrong++
			wrongVal += int64(w.Value[p])
		}
	}
	return Sample{T: t, Wrong: wrong, WrongVal: wrongVal, KnownWrong: w.WrongValTotal}
}
