package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gurpreetsingh/jt-protocol-server/internal/app"
	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/internal/httpapi"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/ch"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/pg"
	redisstore "github.com/gurpreetsingh/jt-protocol-server/internal/store/redis"
)

// runAPI serves the HTTP surface the console and any integration reads.
//
// It issues commands but holds no device connections: it resolves a device to
// the gateway instance that does, and routes the command there. That is why it
// needs Redis even though it terminates nothing itself.
func runAPI(args []string) error {
	fs := flag.NewFlagSet("api", flag.ExitOnError)
	addr := fs.String("addr", ":8080", "listen address")
	postgres := fs.String("postgres", "", "Postgres DSN for fleet state")
	clickhouse := fs.String("clickhouse", "", "comma-separated ClickHouse addresses for history")
	chDatabase := fs.String("clickhouse-db", "jt", "ClickHouse database")
	chUser := fs.String("clickhouse-user", "default", "ClickHouse user")
	redisAddr := fs.String("redis", "", "Redis address for session lookup and command routing")
	commandTimeout := fs.Duration("command-timeout", 30*time.Second, "how long to wait for a terminal to acknowledge")
	logLevel := fs.String("log-level", "info", "debug, info, warn, error")
	logFormat := fs.String("log-format", "json", "json or text")
	blobs := registerBlobFlags(fs, "firmware-root", "directory holding OTA upgrade packages; a terminated instance takes them with it")
	adminAddr := fs.String("admin-addr", ":9090", "health and statistics address; empty disables it")
	pprofOn := fs.Bool("pprof", false, "expose profiling endpoints on the admin address")
	if err := fs.Parse(args); err != nil {
		return err
	}

	log := app.Logger(*logLevel, *logFormat)
	log.Warn("this surface has no authentication of its own",
		"action", "deploy it behind an identity-aware proxy; see docs/04-operations/security.md")

	ctx, stop := app.SignalContext(context.Background())
	defer stop()

	opts := httpapi.Options{Logger: log}
	var shutdownSteps []app.Step

	if *postgres != "" {
		state, err := pg.New(ctx, *postgres)
		if err != nil {
			return err
		}
		if err := state.Ping(ctx); err != nil {
			return fmt.Errorf("postgres unreachable: %w", err)
		}
		opts.Fleet = state
		shutdownSteps = append(shutdownSteps, app.Step{
			Name: "close-postgres", Do: func(context.Context) error { state.Close(); return nil },
		})
		log.Info("fleet state connected")
	} else {
		log.Warn("no --postgres given; fleet, device and alarm endpoints will return 503")
	}

	if *clickhouse != "" {
		telemetry, err := ch.New(ch.Options{
			Addrs: strings.Split(*clickhouse, ","), Database: *chDatabase,
			Username: *chUser, Password: os.Getenv(clickhousePasswordEnv), Compression: true,
		})
		if err != nil {
			return err
		}
		if err := telemetry.Ping(ctx); err != nil {
			return fmt.Errorf("clickhouse unreachable: %w", err)
		}
		opts.Telemetry = telemetry
		shutdownSteps = append(shutdownSteps, app.Step{
			Name: "close-clickhouse", Do: func(context.Context) error { return telemetry.Close() },
		})
		log.Info("telemetry store connected")
	} else {
		log.Warn("no --clickhouse given; position history will return 503")
	}

	if *redisAddr != "" {
		client := goredis.NewUniversalClient(&goredis.UniversalOptions{Addrs: []string{*redisAddr}})
		if err := client.Ping(ctx).Err(); err != nil {
			return fmt.Errorf("redis unreachable: %w", err)
		}
		registry := redisstore.NewWithClient(client, "")
		router := redisstore.NewRouter(client, redisstore.RouterOptions{Logger: log})

		// The API holds no connections, so it has no local delivery path: every
		// command it issues is routed to whichever gateway instance does.
		// This instance's identity, stamped on every command it routes so the
		// gateway that executes it knows where to send the outcome.
		issuer := "api-" + instanceSuffix()
		router = router.Issuer(issuer)

		dispatcher := command.New(command.Config{Timeout: *commandTimeout}, command.Options{
			Locator: registry, Router: router, Logger: log,
			GatewayID: "api", // never matches a gateway, so delivery always routes
		})

		// Outcomes come back on a stream addressed to this instance. Without
		// consuming it every command reports a timeout, including the ones the
		// terminal carried out.
		results := redisstore.NewResults(client, redisstore.ResultOptions{})
		resultsCtx, stopResults := context.WithCancel(ctx)
		resultsDone := make(chan struct{})
		go func() {
			defer close(resultsDone)
			_ = results.Consume(resultsCtx, issuer, func(sent gateway.CommandSent, done gateway.CommandResult, complete bool) {
				if complete {
					dispatcher.Complete(resultsCtx, done)
					return
				}
				dispatcher.Sent(resultsCtx, sent)
			})
		}()
		shutdownSteps = append(shutdownSteps, app.Step{
			Name: "stop-command-results", Do: func(shutdownCtx context.Context) error {
				stopResults()
				<-resultsDone
				return results.Cleanup(shutdownCtx, issuer)
			},
		})
		log.Info("command results connected", "issuer", issuer)
		opts.Commands = dispatcher
		shutdownSteps = append(shutdownSteps,
			app.Step{Name: "close-dispatcher", Do: func(context.Context) error { return dispatcher.Close() }},
			app.Step{Name: "close-redis", Do: func(context.Context) error { return client.Close() }},
		)
		log.Info("command routing connected")
	} else {
		log.Warn("no --redis given; command endpoints will return 503")
	}

	if blobs.bucket != "" || blobs.root != "" {
		store, err := blobs.open(ctx, log, "firmware images")
		if err != nil {
			return fmt.Errorf("firmware store: %w", err)
		}
		opts.Firmware = store
	} else {
		log.Warn("no --firmware-root or --s3-bucket given; over-the-air upgrade endpoints will return 503")
	}

	srv := httpapi.New(httpapi.Config{Addr: *addr}, opts)

	admin := app.NewAdmin(app.AdminConfig{Addr: *adminAddr, Pprof: *pprofOn}, log)
	// The API is only useful with its stores, so unlike the gateway its
	// readiness genuinely does depend on them.
	if opts.Fleet != nil {
		if pinger, ok := opts.Fleet.(interface{ Ping(context.Context) error }); ok {
			admin.Ready("postgres", pinger.Ping)
		}
	}
	if opts.Telemetry != nil {
		if pinger, ok := opts.Telemetry.(interface{ Ping(context.Context) error }); ok {
			admin.Ready("clickhouse", pinger.Ping)
		}
	}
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

	steps := append([]app.Step{
		stopAdvertising,
		{Name: "drain-http", Do: srv.Shutdown},
	}, shutdownSteps...)
	steps = append(steps, closeAdmin)
	return app.Shutdown(ctx, log, 20*time.Second, steps...)
}
