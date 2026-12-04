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
		scale    = flag.Int("scale", setup.EnvInt("PB_SCALE", 1), "integer upscale factor for -target")
		offX     = flag.Int("x", setup.EnvInt("PB_X", -1), "target x offset (-1 = centre)")
		offY     = flag.Int("y", setup.EnvInt("PB_Y", -1), "target y offset (-1 = centre)")
		public   = flag.Bool("public", setup.EnvBool("PB_PUBLIC", true), "subscribe to the public board stream")
		maxToks  = flag.Int("max-tokens", setup.EnvInt("PB_MAX_TOKENS", 0), "max tokens to register for painting (0 = unlimited)")
		dur      = flag.Duration("duration", setup.EnvDuration("PB_DURATION", 0), "bot run time (0 = forever)")
		debug    = flag.Bool("debug", setup.EnvBool("PB_DEBUG", false), "log every paint, result, brush and sonar")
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

	tgt, err := setup.BuildTarget(w, h, *target, *rectRaw, *colorRaw, *scale, *offX, *offY)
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

	logger := log.New(os.Stderr, "", log.LstdFlags|log.Lmicroseconds)
	store, err := webui.NewStore(*dataDir, w, h, logger)
	if err != nil {
		return err
	}

	bot := pb.New(pb.Config{
		Server:    *server,
		Tokens:    secrets,
		UIDs:      uidList,
		Target:    tgt,
		Public:    *public,
		Timeout:   *dur,
		Debug:     *debug,
		Logger:    logger,
		MaxTokens: *maxToks,
		OnBind:    store.OnBind,
		OnPaint:   store.OnPaint,
		OnStats:   store.SetStats,
	})
	for _, t := range store.Persisted() {
		bot.AddToken(t)
	}

	srv, err := webui.NewServer(store, bot, logger)
	if err != nil {
		return err
	}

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
