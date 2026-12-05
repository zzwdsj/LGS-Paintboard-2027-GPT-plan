package pb

import (
	"context"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// PaintEvent describes one paint result, reported through Config.OnPaint.
type PaintEvent struct {
	Token  [16]byte
	Slot   uint16
	Tick   uint64
	Idx    uint32
	Color  uint32
	Status uint8
	Value  uint32
}

// BindEvent describes one bind result, reported through Config.OnBind.
type BindEvent struct {
	Token  [16]byte
	Slot   uint16
	Status uint8
}

// Stats is a periodic snapshot of the running bot.
type Stats struct {
	Tokens       int
	Bound        int
	PaintsOK     uint64
	PaintsReject uint64
	Version      uint64
	TargetPx     int

	// Position of the picture on the canvas: the foreground bounding box
	// reported after the last relocation or resize.
	PosX, PosY int
	ImgW, ImgH int
	BoardW     int
	BoardH     int

	// Foreground progress and the layer currently being painted.
	FgDone  int
	FgTotal int
	Layer   int
	Scale   float64
}

// Config configures a Bot.
type Config struct {
	Server  string // http(s)://host[:port]
	Tokens  [][16]byte
	UIDs    []uint32 // used only for logging when Tokens is supplied directly
	Target  *Target
	Public  bool
	Timeout time.Duration // 0 = run forever
	Debug   bool
	Logger  *log.Logger

	// MaxTokens caps how many tokens actively paint (0 = only the server's
	// MaxSlots limit applies). When the cap is hit, tokens obtained through an
	// access key take priority and the rest stay queued.
	MaxTokens int

	// OnBind, OnPaint and OnStats are invoked from the bot loop. They must not
	// block; hand off expensive work to another goroutine.
	OnBind  func(BindEvent)
	OnPaint func(PaintEvent)
	OnStats func(Stats)

	// Rebuild rebuilds the target at a scale and top-left offset. When set
	// together with MoveEvery, the bot automatically relocates the picture when
	// the current area keeps being overwritten. When PxPerToken is positive the
	// bot also re-sizes the picture to match the number of tokens.
	Rebuild      func(scale float64, x, y int) (*Target, error)
	MoveEvery    time.Duration // 0 disables automatic relocation
	MoveBadRatio float64       // overwrite ratio that triggers a move
	MoveStep     int           // placement search grid step in pixels
	MoveMargin   int           // placement margin from the board edge

	// Token-count based sizing. Scale is the initial image scale (below 1
	// shrinks the source), PxPerToken the number of foreground pixels one token
	// can hold, and MaxScale a hard upper bound. Resizes are rare by design: the
	// token count must settle and a large change must be needed before the
	// target is rebuilt.
	Scale      float64
	PxPerToken int
	MaxScale   float64
	// CaptionScale multiplies the on-canvas caption font size (0 or 1 keeps the
	// default). The bot only reports it through Policy; the host applies it when
	// rebuilding the target.
	CaptionScale float64
}

// Bot keeps one WebSocket connection alive and paints the target picture.
type Bot struct {
	cfg   Config
	log   *log.Logger
	board *Board
	rules *Rules
	eng   *Engine
	toks  []*Token // active drawing pool, access-key tokens first
	pool  []*Token // every registered token, including inactive ones

	mu     sync.Mutex
	bySlot map[uint16]*Token
	recs   []record

	clockOff int64   // server UNIX microseconds minus local UNIX microseconds
	clocks   []int64 // recent (brush.t - local send time) samples
	stopAt   time.Time

	limit int // max tokens actively painting, 0 = unlimited

	tgt        *Target
	nextMove   time.Time
	initialPos bool // the first canvas snapshot still has to pick a position
	strict     bool // server uses the slow official regime (10s + 1s/px)

	// Relocation pacing: a move needs sustained evidence and the next checks
	// back off exponentially while the picture keeps being overwritten.
	badStreak  int
	moveStreak int

	// Token-count based sizing state.
	scale       float64
	lastToken   time.Time
	lastResize  time.Time
	resizes     int
	nextResize  time.Time
	sizePending bool // the first sizing pass still has to run; hold paints back
}

const (
	// clockSamples is how many OK round trips feed the offset estimate.
	clockSamples = 32
	// clockMarginUs keeps the estimate slightly behind the server so that a
	// jittery upstream does not turn paints into COOLING rejects.
	clockMarginUs = 100_000

	// moveMinSamples is the amount of live sonar evidence needed before a
	// region can be judged contested. moveBadStreak is how many consecutive
	// surveys have to agree before the picture actually moves, so a single
	// noisy sample never triggers a relocation.
	moveMinSamples = 200
	moveBadStreak  = 2
	// winningRatio skips relocation while the foreground is already this
	// complete: abandoning visible progress is worse than a contested area.
	winningRatio = 0.6
	// strictMoveRadius bounds a relocation on the official server, where brush
	// travel costs k=1 s per pixel and the public view is 10 minutes stale.
	strictMoveRadius = 140

	// Token-count sizing is deliberately slow. A resize resets all progress,
	// so the token count must be stable for tokenSettle, resizes are at least
	// resizeCooldown apart, and at most maxResizes are performed per run.
	resizeCheckEvery = 30 * time.Second
	tokenSettle      = 3 * time.Minute
	resizeCooldown   = 10 * time.Minute
	maxResizes       = 3
	resizeMinRatio   = 1.5

	// minScale stops the automatic shrink before the picture becomes a few
	// unreadable pixels. The image may be scaled below its source size when
	// there are too few tokens.
	minScale = 0.1
)

type recordKind uint8

const (
	recBind recordKind = iota
	recPaint
)

type record struct {
	kind   recordKind
	tk     *Token
	idx    uint32
	color  uint32
	sendUs int64
}

type event struct {
	kind  byte
	rules *Rules
	snap  *Snapshot
	pub   *Public
	tick  *Tick
}

// Run connects and paints until the configured timeout elapses.
func Run(ctx context.Context, cfg Config) error {
	return New(cfg).Run(ctx)
}

// New builds a Bot. Use the returned handle to add tokens at run time.
func New(cfg Config) *Bot {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	b := &Bot{cfg: cfg, log: cfg.Logger, board: NewBoard(cfg.Target.W, cfg.Target.H), tgt: cfg.Target, limit: cfg.MaxTokens}
	// Ignore every colour our own target paints (the logo has many
	// anti-aliased shades), so our own brush strokes never look like foreign
	// churn in the heat map.
	b.board.SetIgnoreColors(cfg.Target.Palette(4096))
	if cfg.MoveStep <= 0 {
		b.cfg.MoveStep = 20
	}
	if cfg.MoveMargin <= 0 {
		b.cfg.MoveMargin = 8
	}
	if cfg.MoveBadRatio <= 0 {
		b.cfg.MoveBadRatio = 0.5
	}
	if cfg.Rebuild != nil && cfg.MoveEvery > 0 {
		b.initialPos = true
	}
	if cfg.Scale <= 0 {
		b.cfg.Scale = 1
	}
	if cfg.MaxScale < b.cfg.Scale {
		b.cfg.MaxScale = b.cfg.Scale
	}
	if b.cfg.CaptionScale <= 0 {
		b.cfg.CaptionScale = 1
	}
	b.scale = b.cfg.Scale
	b.sizePending = cfg.Rebuild != nil && cfg.PxPerToken > 0
	b.lastToken = time.Now()
	b.nextResize = time.Now().Add(resizeCheckEvery)
	b.bySlot = make(map[uint16]*Token)
	for i := range cfg.Tokens {
		uid := uint32(0)
		if i < len(cfg.UIDs) {
			uid = cfg.UIDs[i]
		}
		b.pool = append(b.pool, &Token{Secret: cfg.Tokens[i], UID: uid})
	}
	b.reselectLocked()
	if cfg.Timeout > 0 {
		b.stopAt = time.Now().Add(cfg.Timeout)
	}
	return b
}

// AddToken registers a paint token that was submitted manually.
func (b *Bot) AddToken(secret [16]byte) (uint16, bool) {
	return b.AddTokenFrom(secret, false)
}

// AddTokenFrom registers a paint token. Tokens obtained by exchanging an
// access key take priority when the drawing pool is capped by MaxTokens. It
// returns the token's slot and true when the token was new; duplicates return
// false. Tokens beyond the active limit are still remembered so they can join
// the pool later without a restart.
func (b *Bot) AddTokenFrom(secret [16]byte, fromKey bool) (uint16, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, tk := range b.pool {
		if tk.Secret == secret {
			if fromKey && !tk.FromKey {
				tk.FromKey = true
				b.reselectLocked()
			}
			return tk.Slot, false
		}
	}
	tk := &Token{Secret: secret, FromKey: fromKey}
	b.pool = append(b.pool, tk)
	b.reselectLocked()
	return tk.Slot, true
}

// reselectLocked rebuilds the active drawing pool. The limit is the smaller of
// the configured MaxTokens and the server's slot table; access-key tokens are
// picked first, the rest in submission order. Callers must hold b.mu.
func (b *Bot) reselectLocked() {
	if b.bySlot == nil {
		b.bySlot = make(map[uint16]*Token)
	}
	capN := b.limit
	if b.rules != nil && b.rules.MaxSlots > 0 && (capN <= 0 || capN > int(b.rules.MaxSlots)) {
		capN = int(b.rules.MaxSlots)
	}
	if capN <= 0 || capN > len(b.pool) {
		capN = len(b.pool)
	}
	desired := make([]*Token, 0, capN)
	for _, tk := range b.pool {
		if len(desired) >= capN {
			break
		}
		if tk.FromKey {
			desired = append(desired, tk)
		}
	}
	for _, tk := range b.pool {
		if len(desired) >= capN {
			break
		}
		if !tk.FromKey {
			desired = append(desired, tk)
		}
	}
	want := make(map[*Token]bool, len(desired))
	for _, tk := range desired {
		want[tk] = true
	}
	for slot, tk := range b.bySlot {
		if want[tk] {
			continue
		}
		delete(b.bySlot, slot)
		tk.Slot = 0
		tk.Bound = false
		tk.BindPending = false
		tk.HasBrush = false
		tk.Pending = 0
	}
	used := make(map[uint16]bool, len(b.bySlot))
	for slot := range b.bySlot {
		used[slot] = true
	}
	for _, tk := range desired {
		if b.bySlot[tk.Slot] == tk {
			continue // already active, keep its binding
		}
		var slot uint16
		for used[slot] {
			slot++
		}
		tk.Slot = slot
		tk.Bound = false
		tk.BindPending = false
		tk.HasBrush = false
		tk.Pending = 0
		used[slot] = true
		b.bySlot[slot] = tk
	}
	if len(b.toks) != len(desired) {
		b.lastToken = time.Now()
	}
	b.toks = desired
	if b.eng != nil {
		// The engine may hold the previous slice header, so hand it the new one.
		b.eng.SetTokens(b.toks)
	}
}

// Bound reports how many tokens currently hold a server-side binding.
func (b *Bot) Bound() (bound, total int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, tk := range b.toks {
		if tk.Bound {
			bound++
		}
	}
	return bound, len(b.toks)
}

// Run connects and paints until the configured timeout elapses.
func (b *Bot) Run(ctx context.Context) error {
	var backoff = time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !b.stopAt.IsZero() && time.Now().After(b.stopAt) {
			return nil
		}
		b.log.Printf("connecting to %s (public=%v, since=%d)", b.cfg.Server, b.cfg.Public, b.board.Version)
		err := b.runOnce(ctx)
		if err == nil {
			return nil
		}
		b.log.Printf("connection lost: %v (retry in %s)", err, backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (b *Bot) runOnce(ctx context.Context) error {
	wsURL, err := b.wsURL()
	if err != nil {
		return err
	}
	dialer := websocket.Dialer{
		Proxy:            http.ProxyFromEnvironment,
		HandshakeTimeout: 15 * time.Second,
	}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.Close()
	conn.SetReadLimit(16 << 20)

	// A fresh connection: every binding is gone server-side.
	b.mu.Lock()
	for _, tk := range b.pool {
		tk.Bound = false
		tk.BindPending = false
		tk.HasBrush = false
		tk.Pending = 0
	}
	b.recs = b.recs[:0]
	b.mu.Unlock()

	msgs := make(chan event, 64)
	readErr := make(chan error, 1)
	done := make(chan struct{})
	defer close(done)
	go b.readLoop(conn, msgs, readErr, done)

	ticker := time.NewTicker(8 * time.Millisecond)
	defer ticker.Stop()
	lastStat := time.Now()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-readErr:
			return err
		case ev := <-msgs:
			b.handle(ev)
		case <-ticker.C:
			if !b.stopAt.IsZero() && time.Now().After(b.stopAt) {
				b.logStats()
				return nil
			}
			if b.rules == nil {
				continue
			}
			b.maybeResize()
			b.maybeRelocate(false)
			b.pump(conn)
			if time.Since(lastStat) > 15*time.Second {
				b.logStats()
				lastStat = time.Now()
			}
		}
	}
}

func (b *Bot) wsURL() (string, error) {
	u, err := url.Parse(b.cfg.Server)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https", "wss":
		u.Scheme = "wss"
	default:
		u.Scheme = "ws"
	}
	u.Path = "/ws"
	q := url.Values{}
	if b.cfg.Public {
		q.Set("public", "1")
	} else {
		q.Set("public", "0")
	}
	if b.board.Version > 0 {
		q.Set("since", fmt.Sprintf("%d", b.board.Version))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (b *Bot) readLoop(conn *websocket.Conn, msgs chan<- event, readErr chan<- error, done <-chan struct{}) {
	for {
		conn.SetReadDeadline(time.Now().Add(120 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			if !strings.Contains(err.Error(), "use of closed network connection") {
				select {
				case readErr <- err:
				default:
				}
			}
			return
		}
		payload, err := Decompress(data)
		if err != nil {
			b.log.Printf("decompress: %v", err)
			continue
		}
		ev, err := parseEvent(payload)
		if err != nil {
			b.log.Printf("parse: %v", err)
			continue
		}
		if ev == nil {
			continue
		}
		select {
		case msgs <- *ev:
		case <-done:
			return
		}
	}
}

func parseEvent(p []byte) (*event, error) {
	switch p[0] {
	case MsgRules:
		r, err := ParseRules(p)
		return &event{kind: MsgRules, rules: r}, err
	case MsgSnapshot:
		s, err := ParseSnapshot(p)
		return &event{kind: MsgSnapshot, snap: s}, err
	case MsgPublic:
		pub, err := ParsePublic(p)
		return &event{kind: MsgPublic, pub: pub}, err
	case MsgTick:
		t, err := ParseTick(p)
		return &event{kind: MsgTick, tick: t}, err
	}
	return nil, nil
}

func (b *Bot) handle(ev event) {
	switch ev.kind {
	case MsgRules:
		b.clockOff = int64(ev.rules.ServerUs) - time.Now().UnixMicro()
		b.clocks = b.clocks[:0]
		if b.board.W != ev.rules.W || b.board.H != ev.rules.H {
			b.log.Printf("board size %dx%d from RULES does not match target %dx%d",
				ev.rules.W, ev.rules.H, b.board.W, b.board.H)
			return
		}
		b.mu.Lock()
		b.rules = ev.rules
		b.strict = ev.rules.Strict()
		// The server's slot table is now known; shrink the active pool if it is
		// smaller than the configured limit.
		b.reselectLocked()
		if b.eng == nil {
			b.eng = NewEngine(b.cfg.Target, b.board, b.toks, b.rules)
		} else {
			b.eng.Rules = b.rules
			b.eng.Repartition()
		}
		// Size the target before the first paint when possible: reacting later
		// would throw away progress that is already on the canvas.
		if b.resizes == 0 && b.eng.PaintsOK == 0 {
			b.nextResize = time.Now()
		}
		b.mu.Unlock()
		b.maybeRelocate(true)
		b.log.Printf("rules: %dx%d, cooldown %.3fs + %.3fs/px, sonar r=%d, tps=%d, delay=%dms, strict=%v",
			ev.rules.W, ev.rules.H, float64(ev.rules.C0Us)/1e6,
			float64(ev.rules.KUs)/1e6, ev.rules.R, ev.rules.TPS, ev.rules.PublicDelayMs, ev.rules.Strict())
	case MsgSnapshot:
		b.board.ApplySnapshot(ev.snap)
		b.maybeRelocate(true)
		if b.cfg.Debug {
			b.log.Printf("snapshot v%d", ev.snap.Version)
		}
	case MsgPublic:
		if err := b.board.ApplyPublic(ev.pub); err != nil {
			b.log.Printf("apply public: %v", err)
		}
	case MsgTick:
		b.onTick(ev.tick)
	}
}

func (b *Bot) onTick(t *Tick) {
	// AddToken (HTTP handler) may mutate the token list and repartition the
	// engine concurrently; hold the same lock the pump uses.
	b.mu.Lock()
	defer b.mu.Unlock()
	var okRecs []record
	for _, r := range t.Results {
		if len(b.recs) == 0 {
			b.log.Printf("tick %d: result without record", t.TickNo)
			continue
		}
		rec := b.recs[0]
		b.recs = b.recs[1:]
		switch rec.kind {
		case recBind:
			rec.tk.BindPending = false
			if r.Status == StatusOK {
				rec.tk.Bound = true
			} else {
				rec.tk.Bound = false
				rec.tk.NextBind = b.serverNow() + 5_000_000
				b.log.Printf("bind slot %d uid %d failed: %s", rec.tk.Slot, rec.tk.UID, StatusName(r.Status))
			}
			if b.cfg.OnBind != nil {
				b.cfg.OnBind(BindEvent{Token: rec.tk.Secret, Slot: rec.tk.Slot, Status: r.Status})
			}
		case recPaint:
			b.eng.OnResult(rec.tk, rec.idx, r.Status, r.Value, b.serverNow())
			if b.cfg.OnPaint != nil {
				b.cfg.OnPaint(PaintEvent{
					Token:  rec.tk.Secret,
					Slot:   rec.tk.Slot,
					Tick:   t.TickNo,
					Idx:    rec.idx,
					Color:  rec.color,
					Status: r.Status,
					Value:  r.Value,
				})
			}
			if b.cfg.Debug {
				b.log.Printf("tick %d result slot %d: %s value %d", t.TickNo, rec.tk.Slot, StatusName(r.Status), r.Value)
			}
			switch r.Status {
			case StatusOK:
				// The server accepted this paint at this tick. Record it right
				// away: sonar/public feedback arrives a round trip later, and
				// without this optimistic update the scheduler would keep
				// repainting pixels it already fixed.
				b.board.applyObs(rec.idx, rec.color, t.TickNo)
				okRecs = append(okRecs, rec)
			case StatusCooling:
				b.log.Printf("slot %d COOLING %.3fs", rec.tk.Slot, float64(r.Value)/1e6)
			default:
				b.log.Printf("paint slot %d rejected: %s", rec.tk.Slot, StatusName(r.Status))
				if r.Status == StatusNoToken || r.Status == StatusBanned || r.Status == StatusBadToken {
					rec.tk.Bound = false
					rec.tk.NextBind = b.serverNow() + 5_000_000
				}
			}
		}
	}
	for _, slot := range t.Lost {
		if tk := b.bySlot[slot]; tk != nil {
			tk.Bound = false
			tk.HasBrush = false
		}
	}
	for _, br := range t.Brushes {
		tk := b.bySlot[br.Slot]
		if tk == nil {
			continue
		}
		tk.HasBrush = br.HasOne
		tk.BrushIdx = br.Idx
		tk.BrushT = br.T
	}
	// Calibrate the clock from accepted paints. brush.t is the server time at
	// which the paint was committed, so brush.t - sendTime equals the true
	// offset plus the upstream delay. Taking the minimum over recent samples
	// keeps us just behind the server and avoids COOLING rejects.
	for _, rec := range okRecs {
		tk := rec.tk
		if rec.sendUs == 0 || tk.BrushT == 0 || tk.BrushIdx != rec.idx {
			continue
		}
		if len(b.clocks) == clockSamples {
			copy(b.clocks, b.clocks[1:])
			b.clocks = b.clocks[:clockSamples-1]
		}
		b.clocks = append(b.clocks, int64(tk.BrushT)-rec.sendUs)
		min := b.clocks[0]
		for _, c := range b.clocks[1:] {
			if c < min {
				min = c
			}
		}
		b.clockOff = min - clockMarginUs
	}
	if b.eng != nil {
		b.eng.ObserveSonar(t)
	}
	b.board.ApplySonar(t)
	if b.cfg.Debug {
		for _, s := range t.Sonars {
			var center uint32
			if n := len(s.Colors); n > 0 {
				center = s.Colors[n/2]
			}
			b.log.Printf("tick %d sonar at %d: center colour %08x all %08x", t.TickNo, s.Center, center, s.Colors)
		}
		for _, br := range t.Brushes {
			b.log.Printf("tick %d brush slot %d idx %d t %d", t.TickNo, br.Slot, br.Idx, br.T)
		}
	}
}

// maybeRelocate places the picture on terrain that can actually hold it.
//
// The score combines update frequency (canvas heat and sonar overwrites),
// foreign occupancy, the damage such activity would do to the picture's key
// areas, and how close the surrounding terrain's sustainable size is to the
// token-estimated size. The first call picks the initial position from the
// canvas alone.
//
// Relocation is deliberately conservative: the current spot has to be full or
// churning enough that the picture cannot continue, several consecutive surveys
// have to agree, the logo must not be mostly complete, and the candidate has to
// be clearly roomier. Otherwise the bot stays put.
func (b *Bot) maybeRelocate(initial bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cfg.Rebuild == nil || b.cfg.MoveEvery <= 0 || b.tgt == nil || b.eng == nil {
		return
	}
	interval := b.cfg.MoveEvery
	badRatio := b.cfg.MoveBadRatio
	streakNeed := moveBadStreak
	maxDist := 0
	prefNear := false
	if b.strict {
		// Official rules: the public view is 10 minutes stale and every pixel
		// of brush travel costs a second, so moves are rarer, need more
		// evidence, trust sonar over the heat map and stay close by.
		interval *= 3
		badRatio += 0.1
		if badRatio > 0.75 {
			badRatio = 0.75
		}
		streakNeed = 3
		maxDist = strictMoveRadius
		prefNear = true
	}
	if initial {
		if !b.initialPos || b.board.Version == 0 {
			return
		}
	} else {
		if b.initialPos {
			return
		}
		now := time.Now()
		if now.Before(b.nextMove) {
			return
		}
		b.nextMove = now.Add(interval)
		b.board.DecayHeat()
		if b.eng.Phase() != 0 {
			b.badStreak, b.moveStreak = 0, 0
			return // background covers the whole board; moving is pointless
		}
	}
	x0, y0, x1, y1, ok := b.tgt.ForegroundBounds()
	if !ok {
		return
	}
	iw, ih := x1-x0, y1-y0
	opt := PlacementOptions{
		BoardW:       b.board.W,
		BoardH:       b.board.H,
		ImgW:         iw,
		ImgH:         ih,
		Step:         b.cfg.MoveStep,
		Margin:       b.cfg.MoveMargin,
		CurrentX:     x0,
		CurrentY:     y0,
		AvoidCurrent: !initial,
	}
	occ := b.board.OccupancyOutside(0, 0, 0, 0)
	if !initial {
		opt.MaxDist = maxDist
		opt.PrefNear = prefNear
		// Our current picture rectangle: its pixels are our own work even though
		// they use the logo palette, which is otherwise treated as foreign.
		opt.SelfX, opt.SelfY, opt.SelfW, opt.SelfH = x0, y0, iw, ih
		occ = b.board.OccupancyOutside(x0, y0, iw, ih)
	}
	area := b.tokenAreaLocked()
	key := BuildKeyWeights(b.tgt)
	p := BestTerrainPlacement(b.board, opt, key, area)
	if !initial {
		// The current spot must genuinely be unable to continue: sustained
		// overwrites of our pixels and either almost no free surface or terrain
		// capacity far below what the tokens could hold.
		_, bad, good := b.board.RegionScore(x0, y0, iw, ih)
		overwrite := 0.0
		if bad+good > 0 {
			overwrite = float64(bad) / float64(bad+good)
		}
		if bad+good >= moveMinSamples && overwrite > badRatio {
			b.badStreak++
		} else {
			b.badStreak = 0
		}
		cur := b.terrainAround(x0, y0, iw, ih, occ)
		curCap := cur.Capacity(area)
		starved := cur.Occupancy() > 0.85
		if area > 0 && curCap < 0.5*area {
			starved = true
		}
		done, total := b.foregroundProgressLocked()
		progress := 0.0
		if total > 0 {
			progress = float64(done) / float64(total)
		}
		contested := b.badStreak >= streakNeed
		b.log.Printf("survey: logo (%d,%d) %dx%d occupancy %.2f, capacity %.0f/%.0f, overwrite %.2f (%d/%d), done %.0f%%, contested=%v starved=%v",
			x0, y0, iw, ih, cur.Occupancy(), curCap, area, overwrite, bad, bad+good, progress*100, contested, starved)
		if progress >= winningRatio || !starved {
			b.badStreak, b.moveStreak = 0, 0
			return
		}
		if !contested || (p.X == x0 && p.Y == y0) {
			return
		}
		// Do not move for a marginal improvement: the candidate has to offer
		// clearly more sustainable room than the current spot.
		next := b.terrainAround(p.X, p.Y, iw, ih, occ)
		if area > 0 {
			if next.Capacity(area) < curCap*1.4 {
				b.log.Printf("relocate: candidate (%d,%d) capacity %.0f is not clearly better than %.0f", p.X, p.Y, next.Capacity(area), curCap)
				return
			}
		} else if next.FreeFraction() < cur.FreeFraction()*1.4 {
			return
		}
	}
	scale := b.scale
	if initial && area > 0 {
		// Size the first placement to what both the tokens and the terrain
		// around the chosen spot can sustain.
		terr := b.terrainAround(p.X, p.Y, iw, ih, occ)
		if s := b.scaleForCapacityLocked(terr.Capacity(area)); s > 0 {
			scale = s
		}
	}
	tgt, err := b.cfg.Rebuild(scale, p.X, p.Y)
	if err != nil {
		b.log.Printf("place: rebuild at (%d,%d) scale %.2f: %v", p.X, p.Y, scale, err)
		return
	}
	if tgt.W != b.board.W || tgt.H != b.board.H {
		b.log.Printf("place: rebuilt target is %dx%d, want %dx%d", tgt.W, tgt.H, b.board.W, b.board.H)
		return
	}
	if initial {
		heat, _, _ := b.board.RegionScore(x0, y0, iw, ih)
		terr := b.terrainAround(p.X, p.Y, iw, ih, occ)
		b.log.Printf("placement: logo (%d,%d) -> (%d,%d), scale %.2f, old heat %d, new occupancy %.2f, capacity %.0f/%.0f",
			x0, y0, p.X, p.Y, scale, heat, terr.Occupancy(), terr.Capacity(area), area)
		b.moveStreak = 0
		b.sizePending = false
	} else {
		_, bad, good := b.board.RegionScore(x0, y0, iw, ih)
		heat, _, _ := b.board.RegionScore(p.X, p.Y, iw, ih)
		ov := 0.0
		if bad+good > 0 {
			ov = float64(bad) / float64(bad+good)
		}
		cur := b.terrainAround(x0, y0, iw, ih, occ)
		next := b.terrainAround(p.X, p.Y, iw, ih, occ)
		b.log.Printf("relocate: logo (%d,%d) -> (%d,%d), overwrite %.2f (%d/%d), new heat %d, capacity %.0f -> %.0f",
			x0, y0, p.X, p.Y, ov, bad, bad+good, heat, cur.Capacity(area), next.Capacity(area))
		b.moveStreak++
	}
	b.scale = scale
	b.tgt = tgt
	b.eng.SetTarget(tgt)
	b.board.ResetLive()
	b.initialPos = false
	b.badStreak = 0
	cooldown := interval
	for i := 0; i < b.moveStreak && i < 3; i++ {
		cooldown *= 2
	}
	b.nextMove = time.Now().Add(cooldown)
}

// terrainAround summarizes the expanded window around a picture rectangle.
func (b *Bot) terrainAround(x, y, w, h int, occ []uint32) Terrain {
	x0, y0, x1, y1 := terrainWindow(x, y, w, h, b.board.W, b.board.H)
	return b.board.TerrainAt(x0, y0, x1-x0, y1-y0, occ)
}

// foregroundProgressLocked reports how many foreground pixels we have actually
// painted. A pixel that merely matches the canvas colour does not count, so a
// white logo on a white background still shows as unfinished. The caller must
// hold b.mu.
func (b *Bot) foregroundProgressLocked() (done, total int) {
	if b.tgt == nil {
		return 0, 0
	}
	if b.eng != nil {
		return b.eng.ForegroundProgress()
	}
	end := b.tgt.ForegroundCount()
	for pos := 0; pos < end; pos++ {
		c, ok := b.board.Belief(b.tgt.Idx[pos])
		if ok && c == b.tgt.Colors[pos] {
			done++
		}
	}
	return done, end
}

// pickScale returns the scale whose painted foreground best matches the token
// capacity. The pattern area grows with scale² while the halo ring only grows
// with scale, so the exact fit solves base·s² + halo·s = capacity. Counting the
// halo keeps the picture inside the token budget; ignoring it overshoots the
// budget by the ring's share, so every refresh is slower than configured.
// Unlike an integer upscale it may fall below 1 when there are not enough
// tokens for the source image. The caller applies a deadband so a small change
// never triggers a rebuild.
func pickScale(baseFg, haloFg, capacity, maxScale float64) float64 {
	if baseFg <= 0 || capacity <= 0 || maxScale <= 0 {
		return 1
	}
	s := math.Sqrt(capacity / baseFg)
	if haloFg > 0 {
		s = (-haloFg + math.Sqrt(haloFg*haloFg+4*baseFg*capacity)) / (2 * baseFg)
	}
	if s < minScale {
		s = minScale
	}
	if s > maxScale {
		s = maxScale
	}
	return math.Round(s*100) / 100
}

// tokenAreaLocked is the token-only foreground capacity in pixels. It is zero
// when automatic sizing is disabled or no token is active. The caller must hold
// b.mu.
func (b *Bot) tokenAreaLocked() float64 {
	if b.cfg.PxPerToken <= 0 || b.tgt == nil {
		return 0
	}
	px := b.cfg.PxPerToken
	if b.rules != nil {
		px = b.rules.PixelsPerToken(px)
	}
	n := len(b.toks)
	if px <= 0 || n == 0 {
		return 0
	}
	return AffordableArea(float64(n) * float64(px))
}

// scaleForCapacityLocked returns the scale whose foreground fits capacity,
// using the current target to estimate the base picture and the halo. The
// caller must hold b.mu.
func (b *Bot) scaleForCapacityLocked(capacity float64) float64 {
	if b.tgt == nil || capacity <= 0 || b.tgt.SrcW <= 0 || b.tgt.SrcH <= 0 {
		return b.scale
	}
	cur := b.scale
	if cur < minScale {
		cur = minScale
	}
	fgCur := b.tgt.ForegroundCount()
	if fgCur <= 0 {
		return b.scale
	}
	base := float64(b.tgt.BasePx)
	if base <= 0 {
		base = float64(fgCur) / (cur * cur) // fall back for hand-built targets
	}
	// The halo contributes fgCur - base·cur² pixels, i.e. halo·cur at this
	// scale. Estimate the scale-1 halo so pickScale can fit the full budget.
	halo := (float64(fgCur) - base*cur*cur) / cur
	if halo < 0 {
		halo = 0
	}
	maxScale := b.cfg.MaxScale
	if maxScale < cur {
		maxScale = cur
	}
	maxFit := float64(b.board.W) / float64(b.tgt.SrcW)
	if v := float64(b.board.H) / float64(b.tgt.SrcH); v < maxFit {
		maxFit = v
	}
	if maxFit < minScale {
		maxFit = minScale
	}
	if maxScale > maxFit {
		maxScale = maxFit
	}
	return pickScale(base, halo, capacity, maxScale)
}

// maybeResize re-sizes the picture when the token count no longer matches it.
// A resize discards all progress, so it only happens after the token count has
// been stable for a while, at most once per resizeCooldown, and only when the
// new size differs enough to justify the cost.
func (b *Bot) maybeResize() {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	if now.Before(b.nextResize) {
		return
	}
	b.nextResize = now.Add(resizeCheckEvery)
	if b.cfg.Rebuild == nil || b.cfg.PxPerToken <= 0 || b.tgt == nil || b.eng == nil {
		return
	}
	// The first pass runs once, before any paint is committed, so it may ignore
	// the settle period and a not-yet-chosen position.
	pending := b.sizePending
	b.sizePending = false
	if b.initialPos && !pending {
		return
	}
	if b.eng.Phase() != 0 {
		return
	}
	n := len(b.toks)
	if n == 0 || b.tgt.SrcW <= 0 || b.tgt.SrcH <= 0 {
		return
	}
	// Capacity depends on the server regime: one token holds many more pixels
	// when a brush step costs a tenth of a second than on the official server.
	pxPerToken := b.cfg.PxPerToken
	if b.rules != nil {
		pxPerToken = b.rules.PixelsPerToken(pxPerToken)
	}
	if pxPerToken <= 0 {
		return
	}
	settle := tokenSettle
	minRatio := float64(resizeMinRatio)
	if b.strict {
		// Official rules: a rebuild throws away a tenth of the achievable
		// progress per hour, so wait longer and demand a bigger change.
		settle *= 2
		minRatio = 2.0
	}
	if !pending && time.Since(b.lastToken) < settle {
		return
	}
	if b.resizes >= maxResizes {
		return
	}
	if !pending && b.resizes > 0 && time.Since(b.lastResize) < resizeCooldown {
		return
	}
	cur := b.scale
	if cur < minScale {
		cur = minScale
	}
	fgCur := b.tgt.ForegroundCount()
	if fgCur <= 0 {
		return
	}
	// Bigger pictures cover more of the public board, so more players compete
	// for them; the encroachment-aware area is solved in closed form.
	capacity := b.tokenAreaLocked()
	if capacity <= 0 {
		return
	}
	// The terrain around the current spot also bounds the picture: occupied or
	// churning surroundings can only sustain a fraction of the token capacity.
	if x0, y0, x1, y1, ok := b.tgt.ForegroundBounds(); ok {
		occ := b.board.OccupancyOutside(x0, y0, x1-x0, y1-y0)
		wx0, wy0, wx1, wy1 := terrainWindow(x0, y0, x1-x0, y1-y0, b.board.W, b.board.H)
		terr := b.board.TerrainAt(wx0, wy0, wx1-wx0, wy1-wy0, occ)
		if v := terr.Capacity(capacity); v < capacity {
			capacity = v
		}
	}
	best := b.scaleForCapacityLocked(capacity)
	if math.Abs(best-cur) < 0.005 {
		return
	}
	ratio := (best * best) / (cur * cur)
	if ratio < minRatio && ratio > 1/minRatio {
		return // change too small to be worth a rebuild
	}
	done, total := b.foregroundProgressLocked()
	if total > 0 {
		progress := float64(done) / float64(total)
		if best > cur && progress >= 0.2 {
			return // do not throw away visible progress just to enlarge
		}
		if progress >= winningRatio {
			return // nearly finished: a rebuild would waste more than it saves
		}
	}
	offX, offY := b.tgt.OffX, b.tgt.OffY
	if maxX := b.board.W - int(math.Round(float64(b.tgt.SrcW)*best)); offX > maxX {
		offX = maxX
	}
	if maxY := b.board.H - int(math.Round(float64(b.tgt.SrcH)*best)); offY > maxY {
		offY = maxY
	}
	if offX < 0 {
		offX = 0
	}
	if offY < 0 {
		offY = 0
	}
	tgt, err := b.cfg.Rebuild(best, offX, offY)
	if err != nil {
		b.log.Printf("resize: rebuild scale %.2f at (%d,%d): %v", best, offX, offY, err)
		return
	}
	if tgt.W != b.board.W || tgt.H != b.board.H {
		b.log.Printf("resize: rebuilt target is %dx%d, want %dx%d", tgt.W, tgt.H, b.board.W, b.board.H)
		return
	}
	b.log.Printf("resize: scale %.2f -> %.2f (%d tokens, %d px/token, fg %d -> %d px)", cur, best, n, pxPerToken, fgCur, tgt.ForegroundCount())
	b.tgt = tgt
	b.eng.SetTarget(tgt)
	b.board.ResetLive()
	b.scale = best
	b.lastResize = time.Now()
	b.resizes++
	b.badStreak, b.moveStreak = 0, 0
	moveEvery := b.cfg.MoveEvery
	if b.strict {
		moveEvery *= 3
	}
	b.nextMove = time.Now().Add(moveEvery)
}

// ForceRelocate moves the picture to the best spot right now, ignoring the
// throttling and "is the current spot bad enough" heuristics used by the
// background survey. The size is kept. It reports whether the picture moved.
func (b *Bot) ForceRelocate() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cfg.Rebuild == nil || b.tgt == nil {
		return false
	}
	x0, y0, x1, y1, ok := b.tgt.ForegroundBounds()
	if !ok {
		return false
	}
	iw, ih := x1-x0, y1-y0
	opt := PlacementOptions{
		BoardW:       b.board.W,
		BoardH:       b.board.H,
		ImgW:         iw,
		ImgH:         ih,
		Step:         b.cfg.MoveStep,
		Margin:       b.cfg.MoveMargin,
		CurrentX:     x0,
		CurrentY:     y0,
		AvoidCurrent: true,
		PrefNear:     true,
		SelfX:        x0,
		SelfY:        y0,
		SelfW:        iw,
		SelfH:        ih,
	}
	b.board.DecayHeat()
	area := b.tokenAreaLocked()
	key := BuildKeyWeights(b.tgt)
	p := BestTerrainPlacement(b.board, opt, key, area)
	if p.X == x0 && p.Y == y0 {
		b.log.Printf("force-relocate: logo already at the best spot (%d,%d)", x0, y0)
		return false
	}
	scale := b.scale
	tgt, err := b.cfg.Rebuild(scale, p.X, p.Y)
	if err != nil {
		b.log.Printf("force-relocate: rebuild at (%d,%d) scale %.2f: %v", p.X, p.Y, scale, err)
		return false
	}
	if tgt.W != b.board.W || tgt.H != b.board.H {
		b.log.Printf("force-relocate: rebuilt target is %dx%d, want %dx%d", tgt.W, tgt.H, b.board.W, b.board.H)
		return false
	}
	b.log.Printf("force-relocate: logo (%d,%d) -> (%d,%d), scale %.2f", x0, y0, p.X, p.Y, scale)
	b.tgt = tgt
	if b.eng != nil {
		b.eng.SetTarget(tgt)
	}
	b.board.ResetLive()
	b.initialPos = false
	b.badStreak, b.moveStreak = 0, 0
	interval := b.cfg.MoveEvery
	if interval <= 0 {
		interval = time.Minute
	}
	if b.strict {
		interval *= 3
	}
	b.nextMove = time.Now().Add(interval)
	return true
}

// ForceResize rebuilds the picture right now at the size the current tokens and
// surrounding terrain can sustain, ignoring the settle period, cooldown and
// resize budget. It reports whether the picture was rebuilt.
func (b *Bot) ForceResize() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cfg.Rebuild == nil || b.cfg.PxPerToken <= 0 || b.tgt == nil {
		return false
	}
	if b.eng != nil && b.eng.Phase() != 0 {
		return false // background covers the whole board; resizing is pointless
	}
	n := len(b.toks)
	if n == 0 || b.tgt.SrcW <= 0 || b.tgt.SrcH <= 0 {
		return false
	}
	capacity := b.tokenAreaLocked()
	if capacity <= 0 {
		return false
	}
	if x0, y0, x1, y1, ok := b.tgt.ForegroundBounds(); ok {
		occ := b.board.OccupancyOutside(x0, y0, x1-x0, y1-y0)
		wx0, wy0, wx1, wy1 := terrainWindow(x0, y0, x1-x0, y1-y0, b.board.W, b.board.H)
		terr := b.board.TerrainAt(wx0, wy0, wx1-wx0, wy1-wy0, occ)
		if v := terr.Capacity(capacity); v < capacity {
			capacity = v
		}
	}
	cur := b.scale
	if cur < minScale {
		cur = minScale
	}
	best := b.scaleForCapacityLocked(capacity)
	if math.Abs(best-cur) < 0.005 {
		b.log.Printf("force-resize: scale %.2f already matches %d tokens", cur, n)
		return false
	}
	offX, offY := b.tgt.OffX, b.tgt.OffY
	if maxX := b.board.W - int(math.Round(float64(b.tgt.SrcW)*best)); offX > maxX {
		offX = maxX
	}
	if maxY := b.board.H - int(math.Round(float64(b.tgt.SrcH)*best)); offY > maxY {
		offY = maxY
	}
	if offX < 0 {
		offX = 0
	}
	if offY < 0 {
		offY = 0
	}
	tgt, err := b.cfg.Rebuild(best, offX, offY)
	if err != nil {
		b.log.Printf("force-resize: rebuild scale %.2f at (%d,%d): %v", best, offX, offY, err)
		return false
	}
	if tgt.W != b.board.W || tgt.H != b.board.H {
		b.log.Printf("force-resize: rebuilt target is %dx%d, want %dx%d", tgt.W, tgt.H, b.board.W, b.board.H)
		return false
	}
	b.log.Printf("force-resize: scale %.2f -> %.2f (%d tokens, capacity %.0f px)", cur, best, n, capacity)
	b.tgt = tgt
	if b.eng != nil {
		b.eng.SetTarget(tgt)
	}
	b.board.ResetLive()
	b.scale = best
	b.lastResize = time.Now()
	b.resizes++
	b.badStreak, b.moveStreak = 0, 0
	b.sizePending = false
	moveEvery := b.cfg.MoveEvery
	if moveEvery <= 0 {
		moveEvery = time.Minute
	}
	if b.strict {
		moveEvery *= 3
	}
	b.nextMove = time.Now().Add(moveEvery)
	return true
}

// RefreshTarget rebuilds the picture at its current scale and offset. It is
// used when the target itself changes (for example the test-phase caption is
// dropped once the official event starts) and therefore has to reset progress.
func (b *Bot) RefreshTarget() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cfg.Rebuild == nil || b.tgt == nil {
		return
	}
	scale := b.scale
	x, y := b.tgt.OffX, b.tgt.OffY
	if x0, y0, _, _, ok := b.tgt.ForegroundBounds(); ok && b.tgt.OffX < 0 {
		x, y = x0, y0
	}
	tgt, err := b.cfg.Rebuild(scale, x, y)
	if err != nil {
		b.log.Printf("refresh: rebuild scale %.2f at (%d,%d): %v", scale, x, y, err)
		return
	}
	if tgt.W != b.board.W || tgt.H != b.board.H {
		b.log.Printf("refresh: rebuilt target is %dx%d, want %dx%d", tgt.W, tgt.H, b.board.W, b.board.H)
		return
	}
	b.tgt = tgt
	if b.eng != nil {
		b.eng.SetTarget(tgt)
	}
	b.board.ResetLive()
	b.badStreak, b.moveStreak = 0, 0
	b.log.Printf("refresh: target rebuilt at scale %.2f, %d px", scale, tgt.ForegroundCount())
}

func (b *Bot) pump(conn *websocket.Conn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.serverNow()
	var binds []Bind
	for _, tk := range b.toks {
		if !tk.Bound && !tk.BindPending && now >= tk.NextBind {
			binds = append(binds, Bind{Slot: tk.Slot, Token: tk.Secret})
			tk.BindPending = true
		}
	}
	var paints []Paint
	// Binding is harmless and can proceed; painting waits until the target has
	// been sized for the current token count so no work lands on a wrong size.
	if !b.sizePending {
		paints = b.eng.Step(now)
	}
	if len(binds) == 0 && len(paints) == 0 {
		return
	}
	msg := EncodeBatch(binds, paints)
	conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	sentAt := time.Now().UnixMicro()
	if err := conn.WriteMessage(websocket.BinaryMessage, msg); err != nil {
		b.log.Printf("write: %v", err)
		return
	}
	for i := range binds {
		b.recs = append(b.recs, record{kind: recBind, tk: b.bySlot[binds[i].Slot]})
	}
	for i := range paints {
		if b.cfg.Debug {
			b.log.Printf("paint slot %d idx %d colour %08x", paints[i].Slot, paints[i].Idx, paints[i].Color)
		}
		b.recs = append(b.recs, record{
			kind:   recPaint,
			tk:     b.bySlot[paints[i].Slot],
			idx:    paints[i].Idx,
			color:  paints[i].Color,
			sendUs: sentAt,
		})
	}
}

func (b *Bot) serverNow() uint64 {
	return uint64(time.Now().UnixMicro() + b.clockOff)
}

func (b *Bot) logStats() {
	b.mu.Lock()
	bound := 0
	for _, tk := range b.toks {
		if tk.Bound {
			bound++
		}
	}
	total := len(b.toks)
	tgt := b.tgt
	fgDone, fgTotal := b.foregroundProgressLocked()
	layer, paintsOK, paintsReject := 0, uint64(0), uint64(0)
	if b.eng != nil {
		layer = b.eng.Phase()
		paintsOK = b.eng.PaintsOK
		paintsReject = b.eng.PaintsReject
	}
	scale := b.scale
	b.mu.Unlock()
	knownWrong, unknown := 0, 0
	if tgt != nil {
		for pos := 0; pos < tgt.Len(); pos++ {
			idx := tgt.Idx[pos]
			c, ok := b.board.Belief(idx)
			if !ok {
				unknown++
			} else if c != tgt.Colors[pos] {
				knownWrong++
			}
		}
	}
	targetPx := 0
	if tgt != nil {
		targetPx = tgt.Len()
	}
	b.log.Printf("stats: bound %d/%d, painted %d ok / %d rejected, public v%d, layer %d, fg %d/%d, target %d px (wrong %d, unknown %d)",
		bound, total, paintsOK, paintsReject, b.board.Version, layer,
		fgDone, fgTotal, targetPx, knownWrong, unknown)
	if b.cfg.OnStats != nil {
		st := Stats{
			Tokens:       total,
			Bound:        bound,
			PaintsOK:     paintsOK,
			PaintsReject: paintsReject,
			Version:      b.board.Version,
			TargetPx:     targetPx,
			FgDone:       fgDone,
			FgTotal:      fgTotal,
			Layer:        layer,
			Scale:        scale,
			BoardW:       b.board.W,
			BoardH:       b.board.H,
		}
		if tgt != nil {
			if x0, y0, x1, y1, ok := tgt.ForegroundBounds(); ok {
				st.PosX, st.PosY = x0, y0
				st.ImgW, st.ImgH = x1-x0, y1-y0
			}
		}
		b.cfg.OnStats(st)
	}
	if b.cfg.Debug && tgt != nil && (knownWrong > 0 || unknown > 0) {
		for pos := 0; pos < tgt.Len(); pos++ {
			idx := tgt.Idx[pos]
			c, ok := b.board.Belief(idx)
			if ok && c == tgt.Colors[pos] {
				continue
			}
			b.log.Printf("  target idx=%d want=%08x got=%08x known=%v beltick=%d",
				idx, tgt.Colors[pos], c, ok, b.board.belTick[idx])
		}
	}
}
