package pb

import (
	"math"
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

// terrainWindow expands a picture rectangle so the decision also looks at the
// surroundings, then clips it to the board.
func terrainWindow(x, y, w, h, boardW, boardH int) (x0, y0, x1, y1 int) {
	pad := maxInt(24, maxInt(w, h)/4)
	x0, y0 = x-pad, y-pad
	x1, y1 = x+w+pad, y+h+pad
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 > boardW {
		x1 = boardW
	}
	if y1 > boardH {
		y1 = boardH
	}
	return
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

// BestPlacement picks the quietest spot for the target. The score combines
// canvas heat (the directly fetched board) with live overwrite evidence from
// token sonar surveys.
func BestPlacement(b *Board, opt PlacementOptions) Placement {
	return searchPlacement(opt, func(x, y int) float64 {
		heat, bad, _ := b.RegionScore(x, y, opt.ImgW, opt.ImgH)
		return float64(heat + 8*bad)
	})
}

// BestTerrainPlacement picks a spot that keeps the key parts of the picture on
// quiet, unoccupied terrain and whose surroundings can support roughly the
// token-estimated area. tokenArea is the token-only capacity in pixels; 0
// disables the size term. It falls back to BestPlacement without key weights.
func BestTerrainPlacement(b *Board, opt PlacementOptions, key *KeyWeights, tokenArea float64) Placement {
	if b == nil || key == nil || len(key.W) == 0 {
		return BestPlacement(b, opt)
	}
	occ := b.OccupancyOutside(opt.SelfX, opt.SelfY, opt.SelfW, opt.SelfH)
	return searchPlacement(opt, func(x, y int) float64 {
		pressure := keyPressure(b, occ, key, x, y, opt.ImgW, opt.ImgH)
		x0, y0, x1, y1 := terrainWindow(x, y, opt.ImgW, opt.ImgH, b.W, b.H)
		t := b.TerrainAt(x0, y0, x1-x0, y1-y0, occ)
		gap := 0.0
		if tokenArea > 0 {
			gap = 1 - t.FreeFraction()
			if gap < 0 {
				gap = 0
			}
		}
		return pressure*2.5 + gap*4
	})
}

// keyPressure averages the foreign churn and occupancy over the cells that
// carry the picture's shape. Churn is normalized so a single hot tile cannot
// dominate the whole score.
func keyPressure(b *Board, occ []uint32, key *KeyWeights, x, y, iw, ih int) float64 {
	if key.Cols <= 0 || key.Rows <= 0 || len(b.heat) == 0 {
		return 0
	}
	tilePx := float64(heatTile * heatTile)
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
			churn := (float64(b.heat[ti]) + 4*float64(b.liveBad[ti])) / tilePx
			churn /= 1 + churn
			occupied := 0.0
			if ti < len(occ) {
				occupied = float64(occ[ti]) / tilePx
			}
			sum += w * (churn + occupied)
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
