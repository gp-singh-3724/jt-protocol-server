package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gurpreetsingh/jt-protocol-server/internal/app"
	"github.com/gurpreetsingh/jt-protocol-server/internal/ingest/attach"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	redisstore "github.com/gurpreetsingh/jt-protocol-server/internal/store/redis"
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
	redisAddr := fs.String("redis", "", "Redis address holding attachment manifests; empty accepts only locally announced alarms")
	adminAddr := fs.String("admin-addr", ":9090", "health and statistics address; empty disables it")
	pprofOn := fs.Bool("pprof", false, "expose profiling endpoints on the admin address")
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

	var closeRedis []app.Step
	if *redisAddr != "" {
		client := goredis.NewUniversalClient(&goredis.UniversalOptions{Addrs: []string{*redisAddr}})
		if err := client.Ping(ctx).Err(); err != nil {
			return fmt.Errorf("redis unreachable: %w", err)
		}
		// The manifest TTL must outlive a session, or a manifest can expire
		// while an upload it authorised is still arriving.
		srv.SetManifestSource(redisstore.NewManifests(client, redisstore.ManifestOptions{
			TTL: 4 * cfg.SessionTTL,
		}))
		closeRedis = append(closeRedis, app.Step{
			Name: "close-redis", Do: func(context.Context) error { return client.Close() },
		})
		log.Info("manifest source connected", "redis", *redisAddr)
	} else {
		log.Warn("no --redis given; only alarms announced into this process are accepted, " +
			"so files from a gateway elsewhere will be refused")
	}

	admin := app.NewAdmin(app.AdminConfig{Addr: *adminAddr, Pprof: *pprofOn}, log)
	admin.Stat("attach", func() any {
		return map[string]any{
			"pending_manifests": srv.Pending(),
			"held_bytes":        srv.Held(),
			"counters":          srv.Stats(),
		}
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

	s := srv.Stats()
	fmt.Fprintf(os.Stderr, "attach-ingest: %d files, %d bytes, %d orphaned, %d expired\n",
		s.FilesStored, s.BytesStored, s.Orphaned, s.Expired)

	steps := make([]app.Step, 0, len(closeRedis)+3)
	steps = append(steps,
		stopAdvertising,
		app.Step{Name: "close-attach-ingest", Do: srv.Close},
	)
	steps = append(steps, closeRedis...)
	steps = append(steps, closeAdmin)
	return app.Shutdown(ctx, log, 30*time.Second, steps...)
}
