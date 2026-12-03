package pb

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
}

// BestPlacement picks the quietest spot for the target. The score combines
// canvas heat (the directly fetched board) with live overwrite evidence from
// token sonar surveys. Ties are broken in favour of a position farther from the
// current one so that a contested region actually moves.
func BestPlacement(b *Board, opt PlacementOptions) Placement {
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
	bestScore, bestDist := ^uint64(0), -1
	consider := func(avoidOverlap bool) bool {
		found := false
		for y := opt.Margin; y <= maxY; y += opt.Step {
			for x := opt.Margin; x <= maxX; x += opt.Step {
				if avoidOverlap && rectOverlap(x, y, opt.ImgW, opt.ImgH, opt.CurrentX, opt.CurrentY) {
					continue
				}
				heat, bad, _ := b.RegionScore(x, y, opt.ImgW, opt.ImgH)
				score := heat + 8*bad
				dist := absInt(x-opt.CurrentX) + absInt(y-opt.CurrentY)
				if score < bestScore || (score == bestScore && dist > bestDist) {
					best, bestScore, bestDist = Placement{X: x, Y: y}, score, dist
					found = true
				}
			}
		}
		return found
	}
	if !(opt.AvoidCurrent && consider(true)) {
		consider(false)
	}
	return best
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
