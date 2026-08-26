package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/app"
	"github.com/gurpreetsingh/jt-protocol-server/internal/ingest/ftp"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
)

// runFTPIngest wires and runs the upload service that 0x9206 points terminals at.
//
// It lives inside the cloud boundary rather than beside the media relay: this
// traffic is inbound, and inbound transfer is free on the major providers while
// outbound is what dominates the cost model.
func runFTPIngest(args []string) error {
	fs := flag.NewFlagSet("ftp-ingest", flag.ExitOnError)
	addr := fs.String("addr", ":2121", "control connection listen address")
	passiveHost := fs.String("passive-host", "127.0.0.1", "address advertised to terminals for data connections")
	portLow := fs.Int("passive-port-low", 0, "lowest data port; zero uses ephemeral ports")
	portHigh := fs.Int("passive-port-high", 0, "highest data port")
	root := fs.String("root", "", "filesystem root for stored recordings; empty keeps them in memory")
	maxFile := fs.Int64("max-file-bytes", 512<<20, "per-upload size ceiling")
	logLevel := fs.String("log-level", "info", "debug, info, warn, error")
	logFormat := fs.String("log-format", "json", "json or text")
	adminAddr := fs.String("admin-addr", ":9090", "health and statistics address; empty disables it")
	pprofOn := fs.Bool("pprof", false, "expose profiling endpoints on the admin address")
	if err := fs.Parse(args); err != nil {
		return err
	}

	log := app.Logger(*logLevel, *logFormat)

	var store blob.Store
	if *root == "" {
		log.Warn("no --root given; uploads are kept in memory and lost on restart")
		store = blob.NewMemory(nil)
	} else {
		dir, err := blob.NewDir(*root, nil)
		if err != nil {
			return err
		}
		store = dir
	}

	// Credentials are issued per 0x9206 instruction in production, because that
	// message transmits the password in clear over a link with no transport
	// security. The static table exists only for the local stack.
	auth := ftp.NewStaticAuth()
	log.Warn("using a static credential table; production issues a short-lived credential per upload instruction")

	cfg := ftp.DefaultConfig()
	cfg.Addr = *addr
	cfg.PassiveHost = *passiveHost
	cfg.PassivePortLow = *portLow
	cfg.PassivePortHigh = *portHigh
	cfg.MaxFileBytes = *maxFile

	srv, err := ftp.New(cfg, store, auth, log)
	if err != nil {
		return err
	}

	ctx, stop := app.SignalContext(context.Background())
	defer stop()

	admin := app.NewAdmin(app.AdminConfig{Addr: *adminAddr, Pprof: *pprofOn}, log)
	admin.Stat("ftp", func() any {
		uploads, rejected, bytes := srv.Stats()
		return map[string]any{"uploads": uploads, "rejected": rejected, "bytes": bytes}
	})
	stopAdvertising, closeAdmin := admin.Serve(ctx)

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ctx) }()

	select {
	case err := <-serveErr:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		log.Info("shutdown signal received")
	}

	uploads, rejected, bytes := srv.Stats()
	fmt.Fprintf(os.Stderr, "ftp-ingest: %d uploads, %d rejected, %d bytes\n", uploads, rejected, bytes)

	return app.Shutdown(ctx, log, 30*time.Second,
		stopAdvertising,
		app.Step{Name: "close-ftp-ingest", Do: srv.Close},
		closeAdmin,
	)
}
