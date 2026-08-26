package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/app"
	"github.com/gurpreetsingh/jt-protocol-server/internal/ingest/attach"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
)

// runAttachIngest wires and runs the active-safety attachment server.
//
// It listens on its own port, separate from both the gateway and the media
// relay. Sharing a port with the relay would be a correctness problem, not just
// an organisational one: both transports use the same four-byte frame marker,
// so a packet from one would resynchronise a reader for the other.
func runAttachIngest(args []string) error {
	fs := flag.NewFlagSet("attach-ingest", flag.ExitOnError)
	addr := fs.String("addr", ":7900", "listen address handed to terminals in 0x9208")
	root := fs.String("root", "", "filesystem root for stored evidence; empty keeps it in memory")
	maxFile := fs.Int("max-file-bytes", 16<<20, "per-attachment size ceiling")
	sessionTTL := fs.Duration("session-ttl", 2*time.Minute, "how long a partial upload is held")
	logLevel := fs.String("log-level", "info", "debug, info, warn, error")
	logFormat := fs.String("log-format", "json", "json or text")
	if err := fs.Parse(args); err != nil {
		return err
	}

	log := app.Logger(*logLevel, *logFormat)
	log.Warn("the T/JSATL12 framing this server implements has not been validated against hardware",
		"action", "obtain a packet capture from each ODM before pointing a fleet at this")

	var store blob.Store
	if *root == "" {
		log.Warn("no --root given; evidence is kept in memory and lost on restart")
		store = blob.NewMemory(nil)
	} else {
		dir, err := blob.NewDir(*root, nil)
		if err != nil {
			return err
		}
		store = dir
	}

	cfg := attach.DefaultConfig()
	cfg.Addr = *addr
	cfg.MaxFileBytes = *maxFile
	cfg.SessionTTL = *sessionTTL

	srv, err := attach.New(cfg, store, log)
	if err != nil {
		return err
	}

	ctx, stop := app.SignalContext(context.Background())
	defer stop()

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

	s := srv.Stats()
	fmt.Fprintf(os.Stderr, "attach-ingest: %d files, %d bytes, %d orphaned, %d expired\n",
		s.FilesStored, s.BytesStored, s.Orphaned, s.Expired)

	return app.Shutdown(ctx, log, 30*time.Second,
		app.Step{Name: "close-attach-ingest", Do: srv.Close},
	)
}
