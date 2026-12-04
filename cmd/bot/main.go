// Command bot paints a target picture on an ikapb 2027 paintboard.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"paintboard/internal/pb"
	"paintboard/internal/setup"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("fatal: %v", err)
	}
}

func run() error {
	var (
		server   = flag.String("server", setup.Env("PB_SERVER", "https://pb.ika.zip"), "server base URL")
		uidsRaw  = flag.String("uids", setup.Env("PB_UIDS", ""), "comma separated uids to claim paint tokens for")
		tokens   = flag.String("tokens", setup.Env("PB_TOKENS", ""), "comma separated paint token UUIDs")
		target   = flag.String("target", setup.Env("PB_TARGET", ""), "target image (png/jpeg/gif)")
		rectRaw  = flag.String("rect", setup.Env("PB_RECT", ""), `solid rectangle test target "x,y,w,h"`)
		colorRaw = flag.String("color", setup.Env("PB_COLOR", "#000000"), "colour for -rect")
		bgRaw    = flag.String("bg", setup.Env("PB_BG", ""), "background colour painted after the target (empty/none disables)")
		scale    = flag.Float64("scale", setup.EnvFloat("PB_SCALE", 1), "initial scale factor for -target (below 1 shrinks)")
		offX     = flag.Int("x", setup.EnvInt("PB_X", -1), "target x offset (-1 = centre)")
		offY     = flag.Int("y", setup.EnvInt("PB_Y", -1), "target y offset (-1 = centre)")
		halo     = flag.Int("halo", setup.EnvInt("PB_HALO", 1), "black outline width in cells around the target pattern (0 = none)")
		public   = flag.Bool("public", setup.EnvBool("PB_PUBLIC", true), "subscribe to the public board stream")
		dur      = flag.Duration("duration", setup.EnvDuration("PB_DURATION", 0), "run time (0 = forever)")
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
	fmt.Printf("board %dx%d, access_mode=%s\n", w, h, meta.Issuance.AccessMode)

	tgt, err := setup.BuildTarget(w, h, *target, *rectRaw, *colorRaw, *bgRaw, *scale, *offX, *offY, *halo)
	if err != nil {
		return err
	}
	if tgt.Len() == 0 {
		return errors.New("target has no pixels")
	}
	fmt.Printf("target: %d pixels\n", tgt.Len())

	secrets, uidList, err := setup.ResolveTokens(*server, *uidsRaw, *tokens, meta)
	if err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	return pb.Run(ctx, pb.Config{
		Server:  *server,
		Tokens:  secrets,
		UIDs:    uidList,
		Target:  tgt,
		Public:  *public,
		Timeout: *dur,
		Debug:   *debug,
		Logger:  log.New(os.Stderr, "", log.LstdFlags|log.Lmicroseconds),
	})
}
