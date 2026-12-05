package pb

import (
	"testing"
	"time"
)

func TestLowTokenNearbyPixelRespectsCooldownAndLayer(t *testing.T) {
	const w, h = 8, 4
	black := RGBA(0, 0, 0)
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return black, x == 1 && y == 1 },
		func(x, y int) (uint32, bool) { return black, (x == 2 || x == 3) && y == 1 },
	)
	b := NewBoard(w, h)
	for _, idx := range tgt.Idx {
		b.applyObs(idx, canvasWhite, 1)
	}
	e := NewEngine(tgt, b, nil, &Rules{W: w, H: h, C0Us: 10, KUs: 3})
	tk := &Token{HasBrush: true, BrushIdx: w + 1, BrushT: 100, LayerStart: 1, LayerEnd: 3}
	if _, ok := e.readyNearby(tk, 109); ok {
		t.Fatal("spent a base-cooldown turn")
	}
	if _, ok := e.readyNearby(tk, 112); ok {
		t.Fatal("chose a wrong-layer or unreachable pixel")
	}
	pos, ok := e.readyNearby(tk, 113)
	if !ok || tgt.Idx[pos] != w+2 {
		t.Fatalf("expected adjacent background pixel, got pos=%d ok=%v", pos, ok)
	}
	e.pendingUntil[w+2] = 120
	pos, ok = e.readyNearby(tk, 116)
	if !ok || tgt.Idx[pos] != w+3 {
		t.Fatalf("expected farther background pixel while nearest was reserved, got pos=%d ok=%v", pos, ok)
	}
}

func TestLowTokenPoolUsesBoundBrushes(t *testing.T) {
	tgt := BuildLayeredTarget(4, 4,
		func(x, y int) (uint32, bool) { return canvasWhite, x == 1 && y == 1 },
		func(x, y int) (uint32, bool) { return canvasWhite, x == 2 && y == 1 },
	)
	e := NewEngine(tgt, NewBoard(4, 4), nil, &Rules{W: 4, H: 4})
	for i := 0; i < 128; i++ {
		e.Tokens = append(e.Tokens, &Token{Bound: i < 75})
	}
	if !e.lowTokenPool() {
		t.Fatal("75 bound brushes should use the low-token policy even with 128 slots")
	}
	for i := 0; i < 101; i++ {
		e.Tokens[i].Bound = true
	}
	if e.lowTokenPool() {
		t.Fatal("101 bound brushes should keep the existing policy")
	}
}

func TestLowTokenIdleScoutDetectsHiddenOverwrite(t *testing.T) {
	const w, h = 18, 18
	const sec = uint64(1_000_000)
	black := RGBA(0, 0, 0)
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return black, x < w-1 },
		func(x, y int) (uint32, bool) { return black, x == w-1 },
	)
	b := NewBoard(w, h)
	for _, idx := range tgt.Idx {
		b.applyObs(idx, black, 1)
	}
	tokens := make([]*Token, 50)
	const center = 8*w + 8
	const hidden = center + 1
	for i := range tokens {
		tokens[i] = &Token{Slot: uint16(i), Bound: true, HasBrush: true, BrushIdx: center, BrushT: sec}
	}
	e := NewEngine(tgt, b, tokens, &Rules{W: w, H: h, C0Us: 10 * sec, KUs: sec})
	if out := e.stepAt(30*sec, 30_000_000_000); len(out) != 0 {
		t.Fatalf("scout probed before the 30-second interval: %+v", out)
	}
	out := e.stepAt(31*sec, 31_000_000_000)
	if len(out) == 0 || out[0].Idx != center || out[0].Color != black || !tokens[out[0].Slot].Scout {
		t.Fatalf("expected a same-colour survey at the idle scout's brush: %+v", out)
	}
	seen := make([]uint32, len(DiamondOffsets(2)))
	for i, d := range DiamondOffsets(2) {
		seen[i] = black
		if d == [2]int{0, 1} {
			seen[i] = canvasWhite
		}
	}
	tick := &Tick{TickNo: 2, R: 2, Sonars: []Sonar{{Center: center, Colors: seen}}}
	e.ObserveSonar(tick)
	b.ApplySonar(tick)
	for _, p := range out {
		e.OnResult(tokens[p.Slot], p.Idx, StatusOK, 0, 31*sec)
		tokens[p.Slot].BrushT, tokens[p.Slot].BrushIdx = 31*sec, p.Idx
	}
	for _, p := range e.stepAt(43*sec, 43_000_000_000) {
		if p.Idx == hidden && p.Color == black {
			return
		}
	}
	t.Fatal("the scheduler did not repair the now-visible overwrite")
}

func TestLowTokenStepTakesNearStrokeInsteadOfWaitingForFarChunk(t *testing.T) {
	const w, h = 12, 3
	const sec = uint64(1_000_000)
	black := RGBA(0, 0, 0)
	const near = w + 2
	const far = w + 9
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return black, x == 1 && y == 1 },
		func(x, y int) (uint32, bool) { return black, y == 1 && (x == 2 || x == 9) },
	)
	b := NewBoard(w, h)
	b.applyObs(w+1, black, 1)
	b.applyObs(near, canvasWhite, 1)
	b.applyObs(far, canvasWhite, 1)
	tokens := make([]*Token, 50)
	for i := range tokens {
		tokens[i] = &Token{Slot: uint16(i), Bound: true, HasBrush: true, BrushIdx: w + 3, BrushT: 20 * sec}
	}
	e := NewEngine(tgt, b, tokens, &Rules{W: w, H: h, C0Us: 10 * sec, KUs: sec})
	e.refreshQuotaAt(20_000_000_000)
	var owner *Token
	for _, tk := range tokens {
		it := tk.chunkIter()
		if p, ok := it.next(); ok && tk.LayerStart > 0 && tgt.Idx[p] == far {
			owner = tk
			break
		}
	}
	if owner == nil {
		t.Fatal("fixture did not assign the far background pixel")
	}
	owner.BrushT = 9 * sec
	if p, ok := e.choose(owner, 20*sec); !ok || tgt.Idx[p] != far {
		t.Fatalf("primary plan should prefer its own far pixel: pos=%d ok=%v", p, ok)
	}
	out := e.stepAt(20*sec, 20_000_000_000)
	if len(out) != 1 || out[0].Slot != owner.Slot || out[0].Idx != near {
		t.Fatalf("expected the reachable neighbouring stroke instead of an idle brush: %+v", out)
	}
}

func TestLowTokenRolesFollowSameCountAfterBrushLoss(t *testing.T) {
	const w, h = 18, 18
	black := RGBA(0, 0, 0)
	tgt := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return black, x < w-1 },
		func(x, y int) (uint32, bool) { return black, x == w-1 },
	)
	b := NewBoard(w, h)
	for _, idx := range tgt.Idx {
		b.applyObs(idx, black, 1)
	}
	tokens := make([]*Token, 60)
	for i := range tokens {
		tokens[i] = &Token{Slot: uint16(i), Bound: i < 50}
	}
	e := NewEngine(tgt, b, tokens, &Rules{W: w, H: h})
	e.refreshQuotaAt(1_000_000_000)
	initial := e.fgTokens
	if initial < 1 || initial >= 10 || !tokens[0].Scout {
		t.Fatal("fixture did not set up a small foreground crew")
	}
	for i := 0; i < 10; i++ {
		tokens[i].Bound = false
		tokens[50+i].Bound = true
	}
	e.refreshQuotaAt(2_000_000_000)
	got := 0
	for _, tk := range tokens {
		front := tk.Scout || tk.CaptionCrew || tk.Region >= 0
		if !front {
			continue
		}
		if !tk.Bound {
			t.Fatalf("offline slot %d retained a foreground role", tk.Slot)
		}
		got++
	}
	if len(e.roleTokens()) != 50 || got != initial {
		t.Fatalf("expected a full crew of %d, got %d (usable pool %d)", initial, got, len(e.roleTokens()))
	}
}

func TestLowTokenRosterOnlyChangeKeepsFightHistory(t *testing.T) {
	const w, h = 18, 18
	black := RGBA(0, 0, 0)
	target := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return black, x < w-1 },
		func(x, y int) (uint32, bool) { return black, x == w-1 },
	)
	tokens := make([]*Token, 60)
	for i := range tokens {
		tokens[i] = &Token{Slot: uint16(i), Bound: i < 50}
	}
	e := NewEngine(target, NewBoard(w, h), tokens, &Rules{W: w, H: h})
	if len(e.workN) == 0 {
		t.Fatal("fixture has no work regions")
	}
	now := time.Now()
	e.workLoseSince[0] = now.Add(-2 * time.Minute).UnixNano()
	e.workLoseAt[0] = now.UnixNano()
	tokens[0].Bound, tokens[50].Bound = false, true
	if !e.updateRolePool() {
		t.Fatal("fixture did not change the active roster")
	}
	e.Repartition()
	if lost, _ := e.LongLosingRegions(time.Minute); lost != 1 {
		t.Fatalf("unchanged geometry forgot its existing fight: got %d losing regions", lost)
	}
	e.SetTarget(target)
	if lost, _ := e.LongLosingRegions(time.Minute); lost != 0 {
		t.Fatal("a new target must not inherit old fight history")
	}
}

func TestSmallTeamLoansOnlyIdleBackgroundBrushesAtLongDelay(t *testing.T) {
	const w, h = 18, 18
	const sec = uint64(1_000_000)
	const center = 8*w + 8
	const background = 8*w + w - 1
	black := RGBA(0, 0, 0)
	target := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return black, x < w-1 },
		func(x, y int) (uint32, bool) { return black, x == w-1 },
	)
	b := NewBoard(w, h)
	for _, idx := range target.Idx {
		b.applyObs(idx, black, 1)
	}
	tokens := make([]*Token, 50)
	for i := range tokens {
		tokens[i] = &Token{Slot: uint16(i), Bound: true, HasBrush: true, BrushIdx: center, BrushT: 31 * sec}
	}
	e := NewEngine(target, b, tokens, &Rules{W: w, H: h, C0Us: 10 * sec, KUs: sec, PublicDelayMs: 45_000})
	e.refreshQuotaAt(31_000_000_000)
	e.surveyMature = true
	fg := target.ForegroundCount()
	first, second := tokens[e.fgTokens], tokens[e.fgTokens+1]
	first.BrushT = sec
	if got := e.stepAt(31*sec, 31_000_000_000); len(got) != 0 {
		t.Fatalf("unexpected short-delay loan: %+v", got)
	}
	e.Rules.PublicDelayMs = 600_000
	b.applyObs(background, canvasWhite, 2)
	got := e.stepAt(31*sec, 31_000_000_000)
	if len(got) != 1 || got[0].Idx != background {
		t.Fatalf("known background work must go first: %+v", got)
	}
	e.OnResult(first, background, StatusOK, 0, 31*sec)
	b.applyObs(background, black, 3)
	// The simulated clock and last brush indicate a now-idle brush.
	got = e.stepAt(31*sec, 31_000_000_000)
	if len(got) != 1 || got[0].Slot != first.Slot || int(target.Pos[got[0].Idx]) >= fg || first.LayerStart < fg {
		t.Fatalf("expected a one-stroke loan without changing the role: %+v", got)
	}
	e.OnResult(first, got[0].Idx, StatusOK, 0, 31*sec)
	first.BrushT = 31 * sec
	second.BrushT = sec
	if got = e.stepAt(32*sec, 32_000_000_000); len(got) != 0 {
		t.Fatalf("second brush bypassed global loan cooldown: %+v", got)
	}
}

func TestShortDelayIdleBackgroundRepairKeepsLayer(t *testing.T) {
	const w, h = 18, 18
	const sec = uint64(1_000_000)
	const start = 8*w + 8
	const foreground = start + 1
	const background = 8*w + w - 1
	black := RGBA(0, 0, 0)
	target := BuildLayeredTarget(w, h,
		func(x, y int) (uint32, bool) { return black, x < w-1 },
		func(x, y int) (uint32, bool) { return black, x == w-1 })
	b := NewBoard(w, h)
	for _, idx := range target.Idx {
		b.applyObs(idx, black, 1)
	}
	tokens := make([]*Token, 50)
	for i := range tokens {
		tokens[i] = &Token{Slot: uint16(i), Bound: true, HasBrush: true, BrushIdx: start, BrushT: 31 * sec}
	}
	e := NewEngine(target, b, tokens, &Rules{W: w, H: h, C0Us: 10 * sec, KUs: sec, PublicDelayMs: 90_000})
	e.refreshQuotaAt(31_000_000_000)
	e.surveyMature = true
	brush := tokens[e.fgTokens+5]
	brush.BrushT = sec
	b.applyObs(foreground, canvasWhite, 2)
	if got := e.stepAt(31*sec, 31_000_000_000); len(got) != 0 {
		t.Fatalf("short-delay assist ran at 90 seconds: %+v", got)
	}
	e.Rules.PublicDelayMs = 45_000
	b.applyObs(background, canvasWhite, 3)
	got := e.stepAt(31*sec, 31_000_000_000)
	if len(got) != 1 || got[0].Slot != brush.Slot || got[0].Idx != background {
		t.Fatalf("known background work must come first: %+v", got)
	}
	e.OnResult(brush, background, StatusOK, 0, 31*sec)
	brush.BrushT, brush.BrushIdx = 31*sec, background
	b.applyObs(background, black, 4)
	for _, tk := range tokens {
		if tk != brush {
			tk.BrushT = 62 * sec
		}
	}
	got = e.stepAt(62*sec, 62_000_000_000)
	if len(got) != 1 || got[0].Slot != brush.Slot || got[0].Idx != foreground {
		t.Fatalf("idle brush did not repair the reachable foreground hole: %+v", got)
	}
	if brush.LayerStart < target.ForegroundCount() || brush.Scout || brush.Region >= 0 {
		t.Fatal("one borrowed stroke changed the background assignment")
	}
}
