package pb

import "math"

// SizingModel captures the cost of one paint and the geometry of a token's
// chunk, so the same sizing policy works on the fast test server and on the
// slow official one.
type SizingModel struct {
	C0Us, KUs     uint64
	MaxPxPerToken int
	Target        float64
}

const (
	// travelAlpha relates a token's chunk area to the distance it travels
	// between two paints. A compact Hilbert chunk of q pixels has an average
	// hop of about alpha*sqrt(q); 0.667 matches the observed throughput of the
	// test server (106 tokens, ~52 paints/s, 85 px chunks).
	travelAlpha = 0.667

	// defaultCompleteness is the steady-state foreground ratio the policy aims
	// to keep. Chasing the last few percent under attack costs far more pixels
	// than it is worth, so the policy trades a little completeness for size.
	defaultCompleteness = 0.92

	// minPxPerToken is the smallest chunk worth assigning. Below this a token
	// spends most of its time travelling and the picture stops converging.
	minPxPerToken = 6

	// encroachAreaPx is the foreground area at which competition from other
	// players doubles the cost of holding a pixel. A bigger picture covers more
	// of the public board and attracts more competitors, so the effective
	// budget shrinks with the area we occupy (the square of the linear size):
	// A*(1 + A/encroachAreaPx) = n*pxPerToken instead of A = n*pxPerToken.
	encroachAreaPx = 10_000
)

// AffordableArea turns a raw token budget into the foreground area actually
// worth drawing. The contention term makes the budget equation quadratic in
// the area, so it has a closed form and sizing never iterates:
//
//	A = (E/2) * (sqrt(1 + 4*B/E) - 1),  E = encroachAreaPx
//
// which is always below B and covers 1 + A/E of its own cost.
func AffordableArea(budget float64) float64 {
	if budget <= 0 {
		return 0
	}
	e := float64(encroachAreaPx)
	return 0.5 * e * (math.Sqrt(1+4*budget/e) - 1)
}

func (m SizingModel) target() float64 {
	if m.Target <= 0 || m.Target >= 1 {
		return defaultCompleteness
	}
	return m.Target
}

// BudgetPixels returns how many foreground pixels n tokens can keep at the
// target completeness when every painted pixel is overwritten a times per
// second.
//
// One token paints every 1/(C0 + K*d) seconds, where d = alpha*sqrt(P/n) is the
// distance across its chunk. Spreading the resulting n*r paints per second over
// P pixels gives a per-pixel repair rate rho = n*r/P. A pixel is correct while
// it waits to be repainted and wrong after an attack, so the steady-state
// completeness is rho/(rho+a). Solving for P gives
//
//	K*alpha*u^3 + C0*u^2 = (1/c - 1)/a,  u = sqrt(P/n)
//
// which is monotone in u, so a bisection finds the largest affordable size.
func BudgetPixels(n int, a float64, m SizingModel) int {
	if n <= 0 || m.MaxPxPerToken <= 0 {
		return 0
	}
	lo, hi := n*minPxPerToken, n*m.MaxPxPerToken
	if a <= 0 || m.C0Us == 0 || m.KUs == 0 {
		return hi
	}
	c0 := float64(m.C0Us) / 1e6
	k := float64(m.KUs) / 1e6
	rhs := (1/m.target() - 1) / a
	f := func(u float64) float64 {
		return k*travelAlpha*u*u*u + c0*u*u - rhs
	}
	uLo, uHi := 0.0, 1.0
	for f(uHi) < 0 && uHi < 1e6 {
		uLo, uHi = uHi, uHi*2
	}
	for i := 0; i < 60; i++ {
		mid := (uLo + uHi) / 2
		if f(mid) < 0 {
			uLo = mid
		} else {
			uHi = mid
		}
	}
	p := float64(n) * uHi * uHi
	if p < float64(lo) {
		return lo
	}
	if p > float64(hi) {
		return hi
	}
	return int(math.Round(p))
}

// SteadyCompleteness is the forward form of the sizing model: the foreground
// ratio expected for P pixels painted by n tokens under attack rate a.
func SteadyCompleteness(n, px int, a float64, m SizingModel) float64 {
	if n <= 0 || px <= 0 {
		return 0
	}
	if a <= 0 || m.C0Us == 0 || m.KUs == 0 {
		return 1
	}
	c0 := float64(m.C0Us) / 1e6
	k := float64(m.KUs) / 1e6
	d := travelAlpha * math.Sqrt(float64(px)/float64(n))
	r := 1 / (c0 + k*d)
	rho := float64(n) * r / float64(px)
	return rho / (rho + a)
}

// WidthForBudget turns a foreground pixel budget into a drawn width. The
// foreground grows with the square of the width, so the density at the natural
// source width is curFg*(srcW/curW)^2.
func WidthForBudget(srcW, curW, curFg, budget, minW, maxW int) int {
	if srcW <= 0 || curW <= 0 || curFg <= 0 || budget <= 0 {
		return curW
	}
	density := float64(curFg) * float64(srcW) * float64(srcW) / (float64(curW) * float64(curW))
	if density <= 0 {
		return curW
	}
	w := int(math.Round(float64(srcW) * math.Sqrt(float64(budget)/density)))
	if w < minW {
		w = minW
	}
	if w > maxW {
		w = maxW
	}
	return w
}
