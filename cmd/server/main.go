// Command server runs the paintboard bot and serves the token submission and
// painting-log web UI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"paintboard/internal/pb"
	"paintboard/internal/setup"
	"paintboard/internal/webui"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("fatal: %v", err)
	}
}

func run() error {
	var (
		addr     = flag.String("addr", setup.Env("PB_ADDR", ":8080"), "HTTP listen address")
		dataDir  = flag.String("data", setup.Env("PB_DATA", "data"), "data directory for tokens and logs")
		server   = flag.String("server", setup.Env("PB_SERVER", "https://pb.ika.zip"), "server base URL")
		uidsRaw  = flag.String("uids", setup.Env("PB_UIDS", ""), "comma separated uids to claim paint tokens for")
		tokens   = flag.String("tokens", setup.Env("PB_TOKENS", ""), "comma separated paint token UUIDs")
		target   = flag.String("target", setup.Env("PB_TARGET", ""), "target image (png/jpeg/gif)")
		rectRaw  = flag.String("rect", setup.Env("PB_RECT", ""), `solid rectangle test target "x,y,w,h"`)
		colorRaw = flag.String("color", setup.Env("PB_COLOR", "#000000"), "colour for -rect")
		bgRaw    = flag.String("bg", setup.Env("PB_BG", "#000000"), "background colour painted after the target (empty/none disables)")
		scale    = flag.Float64("scale", setup.EnvFloat("PB_SCALE", 1), "initial scale factor for -target (below 1 shrinks, above 1 enlarges)")
		offX     = flag.Int("x", setup.EnvInt("PB_X", -1), "target x offset (-1 = centre, auto when both x/y are -1)")
		offY     = flag.Int("y", setup.EnvInt("PB_Y", -1), "target y offset (-1 = centre, auto when both x/y are -1)")
		move     = flag.Duration("move", setup.EnvDuration("PB_MOVE", 180*time.Second), "auto relocation check interval (0 = stay put)")
		moveBad  = flag.Float64("move-bad", setup.EnvFloat("PB_MOVE_BAD", 0.5), "overwrite ratio that triggers auto relocation")
		moveStep = flag.Int("move-step", setup.EnvInt("PB_MOVE_STEP", 20), "auto placement search grid step in pixels")
		pxToken  = flag.Int("px-per-token", setup.EnvInt("PB_PX_PER_TOKEN", 85), "foreground pixels one token should hold (0 = fixed scale)")
		maxScale = flag.Float64("max-scale", setup.EnvFloat("PB_MAX_SCALE", 4), "upper bound for the automatic scale")
		halo     = flag.Int("halo", setup.EnvInt("PB_HALO", 1), "ring width in cells around near-white pattern pixels (0 = none; uses the background colour when set)")
		public   = flag.Bool("public", setup.EnvBool("PB_PUBLIC", true), "subscribe to the public board stream")
		maxToks  = flag.Int("max-tokens", setup.EnvInt("PB_MAX_TOKENS", 0), "max tokens actively painting (0 = unlimited; access-key tokens are picked first)")
		dur      = flag.Duration("duration", setup.EnvDuration("PB_DURATION", 0), "bot run time (0 = forever)")
		debug    = flag.Bool("debug", setup.EnvBool("PB_DEBUG", false), "log every paint, result, brush and sonar")
		adminPwd = flag.String("admin-password", setup.Env("PB_ADMIN_PASSWORD", ""), "admin page password (empty = generate one on first start)")
	)
	flag.Parse()
	if len(flag.Args()) > 0 {
		return fmt.Errorf("unexpected arguments: %v", strings.Join(flag.Args(), " "))
	}

	meta, err := setup.FetchMeta(*server)
	if err != nil {
		return err
	}
	if meta.Protocol != 1 {
		return fmt.Errorf("unsupported protocol %d", meta.Protocol)
	}
	w, h := meta.Board.Width, meta.Board.Height

	// With no explicit offset the picture picks its own position: the initial
	// placement and later relocations are driven by the canvas heat map plus
	// live token sonar observations. Image targets can also be re-sized to fit
	// the number of tokens currently available.
	autoPlace := strings.TrimSpace(*target) != "" && *offX < 0 && *offY < 0 && *move > 0
	sizing := strings.TrimSpace(*target) != "" && *rectRaw == "" && *pxToken > 0
	startX, startY := *offX, *offY
	if autoPlace {
		startX, startY = 0, 0
	}
	// The test phase draws the project URL under the badge, scaled with the
	// picture itself; the official phase drops the line. The caption follows the
	// upstream access mode so it survives restarts, resizes and the phase
	// switch.
	caption := new(atomic.Pointer[string])
	setCaption := func(mode string) (changed bool) {
		want := ""
		if mode == "none" {
			want = setup.TestCaption
		}
		if cur := caption.Load(); cur != nil && *cur == want {
			return false
		}
		caption.Store(&want)
		return true
	}
	captionNow := func() string {
		if p := caption.Load(); p != nil {
			return *p
		}
		return ""
	}
	// captionScale multiplies the on-canvas caption font size. It is adjustable
	// from the admin page and survives restarts through the saved policy.
	captionScale := new(atomic.Pointer[float64])
	setCaptionScale := func(v float64) {
		if v <= 0 {
			v = 1
		}
		captionScale.Store(&v)
	}
	setCaptionScale(1)
	captionScaleNow := func() float64 {
		if p := captionScale.Load(); p != nil {
			return *p
		}
		return 1
	}
	logger := log.New(os.Stderr, "", log.LstdFlags|log.Lmicroseconds)
	store, err := webui.NewStore(*dataDir, w, h, logger)
	if err != nil {
		return err
	}

	setCaption(meta.Issuance.AccessMode)
	// With automatic placement the picture resumes at the offset saved by the
	// previous run, so restarts do not move the drawing. The process cannot read
	// journald, so the offset lives in the data directory instead.
	resume := false
	if autoPlace {
		if x, y, ok := store.LoadPlacement(); ok && x < w && y < h {
			startX, startY, resume = x, y, true
		}
	}
	tgt, err := setup.BuildTargetWithCaptionScale(w, h, *target, *rectRaw, *colorRaw, *bgRaw, *scale, startX, startY, *halo, captionNow(), captionScaleNow())
	if err != nil {
		return err
	}
	if tgt.Len() == 0 {
		return errors.New("target has no pixels")
	}

	// Tokens may arrive later through the web form; start with none unless
	// explicit seed tokens were configured.
	var secrets [][16]byte
	var uidList []uint32
	if strings.TrimSpace(*tokens) != "" || strings.TrimSpace(*uidsRaw) != "" {
		secrets, uidList, err = setup.ResolveTokens(*server, *uidsRaw, *tokens, meta)
		if err != nil {
			return err
		}
	}

	cfg := pb.Config{
		Server:    *server,
		Tokens:    secrets,
		UIDs:      uidList,
		Target:    tgt,
		Public:    *public,
		Timeout:   *dur,
		Debug:     *debug,
		Logger:    logger,
		MaxTokens: *maxToks,
		Resume:    resume,
		ResumeX:   startX,
		ResumeY:   startY,
		OnBind:    store.OnBind,
		OnPaint:   store.OnPaint,
		OnStats:   store.SetStats,
		OnPlacement: func(x, y int) {
			if err := store.SavePlacement(x, y); err != nil {
				logger.Printf("save placement: %v", err)
			}
		},
	}
	// Rebuilding is always available so the test-phase caption can be dropped
	// when the official event starts and later resizes keep the same shape.
	cfg.Rebuild = func(scale float64, x, y, maxFootprint int) (*pb.Target, error) {
		return setup.BuildTargetWithCaptionFootprint(w, h, *target, *rectRaw, *colorRaw, *bgRaw, scale, x, y, *halo, captionNow(), captionScaleNow(), maxFootprint)
	}
	cfg.Scale = *scale
	cfg.MaxScale = *maxScale
	cfg.AutoSize = sizing
	if autoPlace {
		cfg.MoveEvery = *move
		cfg.MoveBadRatio = *moveBad
		cfg.MoveStep = *moveStep
	}
	if sizing && *rectRaw == "" {
		cfg.PxPerToken = *pxToken
	}
	bot := pb.New(cfg)
	for _, t := range store.PersistedTokens() {
		bot.AddTokenFrom(t.Secret, t.FromKey)
	}
	// A policy saved from the admin page wins over the command-line defaults, so
	// tuning survives a restart.
	if p, ok := store.LoadPolicy(); ok {
		bot.SetPolicy(p)
		if p.CaptionScale > 0 {
			setCaptionScale(p.CaptionScale)
			bot.RefreshTarget()
		}
	}

	srv, err := webui.NewServer(store, bot, logger, *server, strings.TrimSpace(*adminPwd))
	if err != nil {
		return err
	}
	// When the official phase starts the caption disappears with a single target
	// rebuild; the engine keeps painting the badge at its current size.
	srv.SetAccessModeHook(func(mode string) {
		if setCaption(mode) {
			bot.RefreshTarget()
		}
	})
	// Changing the caption font size rebuilds the target so the new glyph size
	// takes effect immediately.
	srv.SetCaptionScaleHook(func(v float64) {
		setCaptionScale(v)
		bot.RefreshTarget()
	})

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	errCh := make(chan error, 2)
	go func() {
		logger.Printf("web ui listening on %s (data %s)", *addr, *dataDir)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	go func() {
		errCh <- bot.Run(ctx)
	}()

	stopStore := make(chan struct{})
	go store.Run(stopStore)
	go srv.ReclaimLoop(ctx, 2*time.Minute)

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errCh:
		cancel()
	}

	close(stopStore)
	store.Flush()
	shutdownCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	httpSrv.Shutdown(shutdownCtx)
	return runErr
}
