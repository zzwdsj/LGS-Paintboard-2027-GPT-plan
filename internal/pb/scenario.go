package pb

type AttackerCfg struct {
	Mode     string
	Count    int
	Zone     [4]int // x0,y0,x1,y1 inclusive
	StartUs  int64
	Duty     float64 // fraction of time active (1 = always)
	PeriodUs int64
}

type Attacker struct {
	ID       int
	Cfg      AttackerCfg
	P        Painter
	idx      int
	nextMove int64
}

func (a *Attacker) nextTarget(w *World) (int, int) {
	z := a.Cfg.Zone
	zw := z[2] - z[0] + 1
	zh := z[3] - z[1] + 1
	if zw < 1 {
		zw = 1
	}
	if zh < 1 {
		zh = 1
	}
	switch a.Cfg.Mode {
	case "random":
		return z[0] + w.Rng.Intn(zw), z[1] + w.Rng.Intn(zh)
	case "snake":
		n := zw * zh
		i := a.idx % n
		a.idx = (i + 1) % n
		row := i / zw
		col := i % zw
		if row%2 == 1 {
			col = zw - 1 - col
		}
		return z[0] + col, z[1] + row
	case "edge":
		per := 2*zw + 2*zh
		i := a.idx % per
		a.idx = (i + 1) % per
		return edgePos(i, z)
	case "roam":
		if a.nextMove == 0 {
			a.nextMove = w.Now + 12*60_000_000
		} else if w.Now >= a.nextMove {
			cx := 120 + w.Rng.Intn(W-240)
			cy := 80 + w.Rng.Intn(H-160)
			a.Cfg.Zone = [4]int{cx - 24, cy - 24, cx + 24, cy + 24}
			a.nextMove = w.Now + 12*60_000_000
			z = a.Cfg.Zone
		}
		return a.greedyTarget(w, z)
	case "greedy":
		return a.greedyTarget(w, z)
	case "content":
		return a.contentTarget(w, z, 500)
	}
	return z[0], z[1]
}

// contentTarget targets high-value pixels (the actual artwork) near the
// attacker, falling back to ordinary greedy behavior when the valuable
// pixels in the zone are already red.
func (a *Attacker) contentTarget(w *World, z [4]int, minVal uint16) (int, int) {
	if x, y, ok := a.searchLocal(w, z, minVal, 96); ok {
		return x, y
	}
	return a.greedyTarget(w, z)
}

// searchLocal finds the nearest in-zone, in-window pixel satisfying the value
// threshold. Attackers must stay local: a long jump costs minutes of cooldown
// and destroys throughput, so realistic vandals hammer what is close by.
func (a *Attacker) searchLocal(w *World, z [4]int, minVal uint16, maxR int) (int, int, bool) {
	cx, cy := (z[0]+z[2])/2, (z[1]+z[3])/2
	if a.P.Placed {
		cx, cy = a.P.X, a.P.Y
	}
	x0, x1 := maxInt(z[0], cx-maxR), minInt(z[2], cx+maxR)
	y0, y1 := maxInt(z[1], cy-maxR), minInt(z[3], cy+maxR)
	bestD := 1 << 30
	bx, by := -1, -1
	cnt := 0
	for y := y0; y <= y1; y++ {
		row := y * W
		for x := x0; x <= x1; x++ {
			p := row + x
			if w.True[p] == ColorRed || w.Value[p] < minVal {
				continue
			}
			d := absInt(cx-x) + absInt(cy-y)
			// Jitter: when several candidates are effectively as close as the
			// nearest one, pick uniformly among them. This keeps vandals local
			// (throughput stays high) while making the scenario stochastic, so
			// results do not hinge on one deterministic tie-break.
			if d < bestD {
				bestD = d
				bx, by = x, y
				cnt = 1
			} else if d <= bestD+2 {
				cnt++
				if w.Rng.Intn(cnt) == 0 {
					bx, by = x, y
				}
			}
		}
	}
	return bx, by, bx >= 0
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// greedyTarget picks the nearest not-yet-red pixel, searching locally around
// the attacker so that cooldown is not dominated by long jumps.
func (a *Attacker) greedyTarget(w *World, z [4]int) (int, int) {
	if x, y, ok := a.searchLocal(w, z, 0, 64); ok {
		return x, y
	}
	zw := z[2] - z[0] + 1
	zh := z[3] - z[1] + 1
	if zw < 1 {
		zw = 1
	}
	if zh < 1 {
		zh = 1
	}
	for k := 0; k < 64; k++ {
		x := z[0] + w.Rng.Intn(zw)
		y := z[1] + w.Rng.Intn(zh)
		if w.True[y*W+x] != ColorRed {
			return x, y
		}
	}
	return z[0] + w.Rng.Intn(zw), z[1] + w.Rng.Intn(zh)
}

func edgePos(i int, z [4]int) (int, int) {
	zw := z[2] - z[0]
	zh := z[3] - z[1]
	if zw < 1 {
		zw = 1
	}
	if zh < 1 {
		zh = 1
	}
	per := 2*zw + 2*zh
	i = ((i % per) + per) % per
	switch {
	case i < zw:
		return z[0] + i, z[1]
	case i < zw+zh:
		return z[2], z[1] + (i - zw)
	case i < 2*zw+zh:
		return z[2] - (i - zw - zh), z[3]
	default:
		return z[0], z[3] - (i - 2*zw - zh)
	}
}

func AttacksByName(name string) []AttackerCfg {
	switch name {
	case "", "none":
		return nil
	case "vandals":
		return []AttackerCfg{{Mode: "greedy", Count: 8, Zone: [4]int{0, 0, W - 1, H - 1}, StartUs: 300_000_000, Duty: 1}}
	case "spot":
		return []AttackerCfg{{Mode: "greedy", Count: 8, Zone: [4]int{468, 268, 531, 331}, StartUs: 180_000_000, Duty: 1}}
	case "spot32":
		return []AttackerCfg{{Mode: "greedy", Count: 32, Zone: [4]int{468, 268, 531, 331}, StartUs: 180_000_000, Duty: 1}}
	case "blitz":
		return []AttackerCfg{{Mode: "greedy", Count: 16, Zone: [4]int{340, 140, 660, 460}, StartUs: 300_000_000, Duty: 1}}
	case "edge":
		return []AttackerCfg{{Mode: "edge", Count: 6, Zone: [4]int{0, 0, W - 1, H - 1}, StartUs: 0, Duty: 1}}
	case "roam":
		return []AttackerCfg{{Mode: "roam", Count: 8, Zone: [4]int{476, 276, 523, 323}, StartUs: 240_000_000, Duty: 1}}
	case "burst":
		return []AttackerCfg{{Mode: "greedy", Count: 16, Zone: [4]int{420, 220, 580, 380}, StartUs: 180_000_000, Duty: 0.25, PeriodUs: 600_000_000}}
	case "mixed":
		return []AttackerCfg{
			{Mode: "greedy", Count: 4, Zone: [4]int{468, 268, 531, 331}, StartUs: 180_000_000, Duty: 1},
			{Mode: "greedy", Count: 4, Zone: [4]int{0, 0, W - 1, H - 1}, StartUs: 300_000_000, Duty: 1},
			{Mode: "edge", Count: 2, Zone: [4]int{0, 0, W - 1, H - 1}, StartUs: 0, Duty: 1},
		}
	case "content":
		// value-aware vandals: destroy the artwork itself.
		return []AttackerCfg{{Mode: "content", Count: 8, Zone: [4]int{325, 125, 675, 528}, StartUs: 120_000_000, Duty: 1}}
	case "raid":
		// a small, focused crew hammering the most valuable area.
		return []AttackerCfg{{Mode: "content", Count: 4, Zone: [4]int{400, 200, 600, 400}, StartUs: 180_000_000, Duty: 1}}
	}
	return nil
}

// TargetByName builds a target image and importance map.
func TargetByName(name string) ([]uint32, []uint16, string) {
	switch name {
	case "banner":
		return makeBanner()
	case "gradient":
		return makeGradient()
	case "checker":
		return makeChecker()
	default:
		return makeLogo()
	}
}

func newImage() ([]uint32, []uint16) {
	tgt := make([]uint32, TotalPx)
	val := make([]uint16, TotalPx)
	for i := 0; i < TotalPx; i++ {
		tgt[i] = ColorWhite
		val[i] = 1
	}
	return tgt, val
}

func fillRect(tgt []uint32, val []uint16, x0, y0, x1, y1 int, c uint32, v uint16) {
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 >= W {
		x1 = W - 1
	}
	if y1 >= H {
		y1 = H - 1
	}
	for y := y0; y <= y1; y++ {
		row := y * W
		for x := x0; x <= x1; x++ {
			tgt[row+x] = c
			val[row+x] = v
		}
	}
}

func makeLogo() ([]uint32, []uint16, string) {
	tgt, val := newImage()
	blue := RGB(38, 104, 216)
	orange := RGB(246, 158, 42)
	cx, cy := 500, 300
	rOut, rIn := 175, 108
	for y := cy - rOut; y <= cy+rOut; y++ {
		for x := cx - rOut; x <= cx+rOut; x++ {
			if x < 0 || x >= W || y < 0 || y >= H {
				continue
			}
			dx, dy := x-cx, y-cy
			d2 := dx*dx + dy*dy
			if d2 <= rOut*rOut && d2 >= rIn*rIn {
				p := y*W + x
				tgt[p] = blue
				val[p] = 1000
			}
		}
	}
	// three bars through the ring
	fillRect(tgt, val, cx-70, cy-55, cx-38, cy+55, orange, 1000)
	fillRect(tgt, val, cx-16, cy-55, cx+16, cy+55, orange, 1000)
	fillRect(tgt, val, cx+38, cy-55, cx+70, cy+55, orange, 1000)
	// small accent under the ring
	fillRect(tgt, val, cx-120, cy+210, cx+120, cy+228, orange, 1000)
	return tgt, val, "logo"
}

func makeBanner() ([]uint32, []uint16, string) {
	tgt, val := newImage()
	orange := RGB(246, 158, 42)
	blue := RGB(38, 104, 216)
	// letters across the top band, y 70..190
	x := 60
	for i := 0; i < 14; i++ {
		wdt := 38
		if i%3 == 2 {
			wdt = 52
		}
		c := orange
		if i%2 == 1 {
			c = blue
		}
		fillRect(tgt, val, x, 70, x+wdt, 190, c, 1000)
		// letter hole
		if i%4 == 0 {
			fillRect(tgt, val, x+10, 100, x+wdt-10, 160, ColorWhite, 1)
		}
		x += wdt + 18
	}
	return tgt, val, "banner"
}

func makeGradient() ([]uint32, []uint16, string) {
	tgt := make([]uint32, TotalPx)
	val := make([]uint16, TotalPx)
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			r := uint8(x * 255 / (W - 1))
			g := uint8(y * 255 / (H - 1))
			tgt[y*W+x] = RGB(r, g, 140)
			val[y*W+x] = 100
		}
	}
	return tgt, val, "gradient"
}

func makeChecker() ([]uint32, []uint16, string) {
	tgt, val := newImage()
	blue := RGB(38, 104, 216)
	orange := RGB(246, 158, 42)
	cell := 25
	for y := 100; y < 500; y++ {
		for x := 100; x < 900; x++ {
			if ((x/cell)+(y/cell))%2 == 0 {
				p := y*W + x
				tgt[p] = blue
				val[p] = 100
			} else {
				p := y*W + x
				tgt[p] = orange
				val[p] = 100
			}
		}
	}
	return tgt, val, "checker"
}
