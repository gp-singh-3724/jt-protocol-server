package main

import (
	"context"
	"flag"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/app"
	"github.com/gurpreetsingh/jt-protocol-server/internal/console"
)

// runConsole serves the operator interface.
//
// It proxies to the API and the media relay so the browser only ever talks to
// one origin. That means no CORS configuration to get wrong, and it means an
// identity-aware proxy has exactly one thing to sit in front of.
func runConsole(args []string) error {
	fs := flag.NewFlagSet("console", flag.ExitOnError)
	addr := fs.String("addr", ":8081", "listen address")
	apiBase := fs.String("api", "http://127.0.0.1:8080", "platform API base URL")
	mediaBase := fs.String("media", "http://127.0.0.1:8090", "WebRTC signalling base URL; empty disables video")
	logLevel := fs.String("log-level", "info", "debug, info, warn, error")
	logFormat := fs.String("log-format", "text", "json or text")
	adminAddr := fs.String("admin-addr", ":9090", "health and statistics address; empty disables it")
	pprofOn := fs.Bool("pprof", false, "expose profiling endpoints on the admin address")
	if err := fs.Parse(args); err != nil {
		return err
	}

	log := app.Logger(*logLevel, *logFormat)
	log.Warn("this surface has no authentication of its own",
		"action", "deploy it behind an identity-aware proxy; see docs/04-operations/security.md")

	srv, err := console.New(console.Config{
		Addr: *addr, APIBase: *apiBase, MediaBase: *mediaBase,
	}, log)
	if err != nil {
		return err
	}
	log.Info("console assets embedded", "files", console.AssetNames())

	ctx, stop := app.SignalContext(context.Background())
	defer stop()

	admin := app.NewAdmin(app.AdminConfig{Addr: *adminAddr, Pprof: *pprofOn}, log)
	stopAdvertising, closeAdmin := admin.Serve(ctx)

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe(ctx) }()

	select {
	case err := <-serveErr:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		log.Info("shutdown signal received")
	}

	return app.Shutdown(ctx, log, 10*time.Second,
		stopAdvertising,
		app.Step{Name: "drain-console", Do: srv.Shutdown},
		closeAdmin,
	)
}
