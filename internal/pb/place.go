package pb

import (
	"math"
	"time"
)

// Placement is a target top-left position on the board.
type Placement struct {
	X, Y int
}

// PlacementOptions describes one placement search.
type PlacementOptions struct {
	BoardW, BoardH     int
	ImgW, ImgH         int
	Step               int // grid step in pixels
	Margin             int // minimum distance from the board edge
	CurrentX, CurrentY int
	AvoidCurrent       bool // do not return a rectangle overlapping the current one
	MaxDist            int  // >0: maximum Manhattan move from the current position
	PrefNear           bool // break ties in favour of a nearer position

	// SelfX/SelfY/SelfW/SelfH describe where our own picture sits. Palette
	// colours inside it are our work and count as empty; the same colours
	// outside it belong to other players and count as occupied. Leaving the
	// width or height at zero counts every palette pixel as foreign.
	SelfX, SelfY, SelfW, SelfH int
}

// KeyWeights is a coarse importance map over the target's foreground. Cells
// carrying silhouette or colour boundaries weigh more than flat interiors, so a
// placement that keeps the key strokes on quiet terrain scores better.
type KeyWeights struct {
	Cols, Rows int
	W          []float64
}

// keyGrid is the number of cells per side used to summarize the key areas.
const keyGrid = 12

// BuildKeyWeights summarizes which parts of the picture must stay readable.
// Weights are normalized to the densest cell so the score does not depend on
// the absolute number of foreground pixels.
func BuildKeyWeights(t *Target) *KeyWeights {
	if t == nil {
		return nil
	}
	x0, y0, x1, y1, ok := t.ForegroundBounds()
	if !ok {
		return nil
	}
	span := maxInt(x1-x0, y1-y0)
	cell := (span + keyGrid - 1) / keyGrid
	if cell < 4 {
		cell = 4
	}
	cols := (x1 - x0 + cell - 1) / cell
	rows := (y1 - y0 + cell - 1) / cell
	if cols < 1 {
		cols = 1
	}
	if rows < 1 {
		rows = 1
	}
	filled := make([]int, cols*rows)
	edge := make([]int, cols*rows)
	fgN := t.ForegroundCount()
	for pos := 0; pos < fgN; pos++ {
		idx := t.Idx[pos]
		x, y := int(idx)%t.W, int(idx)/t.W
		c, r := (x-x0)/cell, (y-y0)/cell
		if c >= cols {
			c = cols - 1
		}
		if r >= rows {
			r = rows - 1
		}
		filled[r*cols+c]++
		if targetEdge(t, pos, fgN) {
			edge[r*cols+c]++
		}
	}
	w := make([]float64, len(filled))
	area := float64(cell * cell)
	best := 0.0
	for i := range w {
		if filled[i] == 0 {
			continue
		}
		w[i] = float64(filled[i]+2*edge[i]) / area
		if w[i] > best {
			best = w[i]
		}
	}
	if best > 0 {
		for i := range w {
			w[i] /= best
		}
	}
	return &KeyWeights{Cols: cols, Rows: rows, W: w}
}

// searchPlacement walks the placement grid and keeps the lowest-scoring spot.
// Ties are broken in favour of a position farther from the current one so that
// a contested region actually moves; with PrefNear, or with MaxDist to bound the
// walk, the search stays close instead.
func searchPlacement(opt PlacementOptions, score func(x, y int) float64) Placement {
	if opt.Step < 1 {
		opt.Step = 1
	}
	if opt.Margin < 0 {
		opt.Margin = 0
	}
	maxX := opt.BoardW - opt.ImgW - opt.Margin
	maxY := opt.BoardH - opt.ImgH - opt.Margin
	if maxX < opt.Margin {
		maxX = opt.Margin
	}
	if maxY < opt.Margin {
		maxY = opt.Margin
	}
	best := Placement{X: opt.Margin, Y: opt.Margin}
	bestScore, bestDist := math.Inf(1), -1
	consider := func(avoidOverlap bool) bool {
		found := false
		for y := opt.Margin; y <= maxY; y += opt.Step {
			for x := opt.Margin; x <= maxX; x += opt.Step {
				if avoidOverlap && rectOverlap(x, y, opt.ImgW, opt.ImgH, opt.CurrentX, opt.CurrentY) {
					continue
				}
				dist := absInt(x-opt.CurrentX) + absInt(y-opt.CurrentY)
				if opt.MaxDist > 0 && dist > opt.MaxDist {
					continue
				}
				s := score(x, y)
				better := s < bestScore
				if s == bestScore {
					if opt.PrefNear {
						better = dist < bestDist
					} else {
						better = dist > bestDist
					}
				}
				if better {
					best, bestScore, bestDist = Placement{X: x, Y: y}, s, dist
					found = true
				}
			}
		}
		return found
	}
	if opt.AvoidCurrent && consider(true) {
		return best
	}
	if opt.AvoidCurrent && opt.MaxDist > 0 {
		// The picture is wider than the bounded radius, so no candidate inside
		// it can clear the current rectangle. Widen the search instead of
		// settling for a spot that overlaps the crowded one; a long walk is
		// cheaper than rebuilding inside the same contested area.
		opt.MaxDist = 0
		if consider(true) {
			return best
		}
	}
	// The picture barely fits the board, so overlapping is the only option left.
	consider(false)
	return best
}

// occWeight is the only role left for occupancy: a weak tie-break. The main
// signal is how often an area is actually repainted, so a crowded but stable
// area beats an empty area that other players keep painting over.
const occWeight = 0.05

// BestPlacement picks the least repainted spot for the target rectangle.
func BestPlacement(b *Board, opt PlacementOptions) Placement {
	return searchPlacement(opt, func(x, y int) float64 {
		return b.RepaintRisk(x, y, opt.ImgW, opt.ImgH)
	})
}

// BestQuietPlacement picks a spot that keeps the key parts of the picture on
// tiles that are rarely repainted. Occupancy only breaks ties, so a region
// covered by long-finished artwork is preferred over an empty but busy one.
// It falls back to BestPlacement without key weights.
func BestQuietPlacement(b *Board, opt PlacementOptions, key *KeyWeights) Placement {
	if b == nil || key == nil || len(key.W) == 0 {
		return BestPlacement(b, opt)
	}
	occ := b.OccupancyOutside(opt.SelfX, opt.SelfY, opt.SelfW, opt.SelfH)
	now := time.Now().UnixNano()
	tilePx := float64(heatTile * heatTile)
	return searchPlacement(opt, func(x, y int) float64 {
		return keyRepaintRisk(b, occ, key, x, y, opt.ImgW, opt.ImgH, now, tilePx)
	})
}

// keyRepaintRisk averages the recent repaint rate over the cells that carry the
// picture's shape. The rate is saturated so one hot tile cannot dominate, and
// occupancy is added with a small weight only.
func keyRepaintRisk(b *Board, occ []uint32, key *KeyWeights, x, y, iw, ih int, now int64, tilePx float64) float64 {
	if key.Cols <= 0 || key.Rows <= 0 || len(b.act) == 0 {
		return 0
	}
	var sum, wsum float64
	for r := 0; r < key.Rows; r++ {
		by := y + (2*r+1)*ih/(2*key.Rows)
		if by < 0 {
			by = 0
		}
		if by >= b.H {
			by = b.H - 1
		}
		for c := 0; c < key.Cols; c++ {
			w := key.W[r*key.Cols+c]
			if w <= 0 {
				continue
			}
			bx := x + (2*c+1)*iw/(2*key.Cols)
			if bx < 0 {
				bx = 0
			}
			if bx >= b.W {
				bx = b.W - 1
			}
			ti := (by/heatTile)*b.heatW + bx/heatTile
			risk := 1 - math.Exp(-b.activityAt(ti, now)/tilePx)
			occupied := 0.0
			if ti < len(occ) {
				occupied = float64(occ[ti]) / tilePx
			}
			sum += w * (risk + occWeight*occupied)
			wsum += w
		}
	}
	if wsum == 0 {
		return 0
	}
	return sum / wsum
}

func rectOverlap(ax, ay, aw, ah, bx, by int) bool {
	bw, bh := aw, ah
	return ax < bx+bw && bx < ax+aw && ay < by+bh && by < ay+ah
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
