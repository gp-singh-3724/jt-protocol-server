package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/app"
	"github.com/gurpreetsingh/jt-protocol-server/internal/ingest/snapshot"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/ch"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/pg"
	"github.com/gurpreetsingh/jt-protocol-server/internal/worker"
)

// runWorker consumes decoded events and writes them to storage.
//
// It is a separate process from the gateway on purpose. A gateway that wrote to
// ClickHouse directly would couple ingest availability to storage availability,
// so a merge backlog would become disconnected devices. With the backbone
// between them, a storage problem degrades freshness instead.
func runWorker(args []string) error {
	fs := flag.NewFlagSet("worker", flag.ExitOnError)
	brokers := fs.String("brokers", "127.0.0.1:9092", "comma-separated Kafka brokers")
	group := fs.String("group", "jt-worker", "consumer group; instances sharing it split the partitions")
	clickhouse := fs.String("clickhouse", "127.0.0.1:9000", "comma-separated ClickHouse addresses")
	chDatabase := fs.String("clickhouse-db", "jt", "ClickHouse database")
	chUser := fs.String("clickhouse-user", "default", "ClickHouse user")
	postgres := fs.String("postgres", "", "Postgres DSN; empty runs telemetry-only")
	snapshotRoot := fs.String("snapshot-root", "", "filesystem root for snapshots; empty discards them")
	batchRows := fs.Int("batch-rows", 5000, "telemetry rows per batch")
	batchAge := fs.Duration("batch-age", 2*time.Second, "flush a partial batch after this long")
	statusInterval := fs.Duration("status-interval", 5*time.Second, "minimum gap between status writes per device")
	migrate := fs.Bool("migrate", true, "apply schemas at startup")
	logLevel := fs.String("log-level", "info", "debug, info, warn, error")
	logFormat := fs.String("log-format", "json", "json or text")
	adminAddr := fs.String("admin-addr", ":9090", "health and statistics address; empty disables it")
	pprofOn := fs.Bool("pprof", false, "expose profiling endpoints on the admin address")
	if err := fs.Parse(args); err != nil {
		return err
	}

	log := app.Logger(*logLevel, *logFormat)
	ctx, stop := app.SignalContext(context.Background())
	defer stop()

	telemetry, err := ch.New(ch.Options{
		Addrs: strings.Split(*clickhouse, ","), Database: *chDatabase,
		Username: *chUser, Password: os.Getenv(clickhousePasswordEnv), Compression: true,
	})
	if err != nil {
		return err
	}
	defer func() { _ = telemetry.Close() }()

	if err := telemetry.Ping(ctx); err != nil {
		return fmt.Errorf("clickhouse unreachable at %s: %w", *clickhouse, err)
	}
	if *migrate {
		if err := telemetry.Migrate(ctx); err != nil {
			return err
		}
		log.Info("clickhouse schema applied", "database", *chDatabase)
	}

	opts := worker.Options{Telemetry: telemetry, Logger: log}

	if *postgres != "" {
		state, err := pg.New(ctx, *postgres)
		if err != nil {
			return err
		}
		defer state.Close()
		if err := state.Ping(ctx); err != nil {
			return fmt.Errorf("postgres unreachable: %w", err)
		}
		if *migrate {
			if err := state.Migrate(ctx); err != nil {
				return err
			}
			log.Info("postgres schema applied")
		}
		opts.State = state
	} else {
		log.Warn("no --postgres given; running telemetry-only, no status or alarm feed")
	}

	if *snapshotRoot != "" {
		store, err := blob.NewDir(*snapshotRoot, nil)
		if err != nil {
			return err
		}
		// Quotas come from provisioning in a real deployment. The static table
		// here keeps the local stack self-contained, and its default of zero
		// means nothing is stored until a tenant is given an allowance.
		tenants := snapshot.NewStaticTenants(snapshot.DefaultQuota)
		opts.Snapshots = snapshot.NewIngest(store, snapshot.NewController(tenants), log, nil)
		log.Info("snapshot ingest enabled", "root", *snapshotRoot)
	}

	w, err := worker.New(worker.Config{
		BatchRows: *batchRows, BatchAge: *batchAge, StatusInterval: *statusInterval,
	}, opts)
	if err != nil {
		return err
	}

	consumer, err := worker.NewConsumer(worker.ConsumerConfig{
		Brokers: strings.Split(*brokers, ","), Group: *group,
	}, w, log)
	if err != nil {
		return err
	}

	log.Info("worker consuming", "brokers", *brokers, "group", *group)

	admin := app.NewAdmin(app.AdminConfig{Addr: *adminAddr, Pprof: *pprofOn}, log)
	admin.Ready("clickhouse", telemetry.Ping)
	admin.Stat("worker", func() any { return w.Stats() })
	stopAdvertising, closeAdmin := admin.Serve(ctx)

	runErr := make(chan error, 1)
	go func() { runErr <- consumer.Run(ctx) }()

	// Per-device throttling state is pruned periodically so it cannot grow
	// without bound across a churning fleet.
	prune := time.NewTicker(10 * time.Minute)
	defer prune.Stop()

	for {
		select {
		case err := <-runErr:
			reportWorkerStats(w, log)
			return err
		case <-ctx.Done():
			log.Info("shutdown signal received")
			err := app.Shutdown(ctx, log, 30*time.Second,
				stopAdvertising,
				app.Step{Name: "drain-consumer", Do: func(context.Context) error {
					return consumer.Close()
				}},
				closeAdmin,
			)
			reportWorkerStats(w, log)
			return err
		case <-prune.C:
			if n := w.PruneStatus(time.Hour); n > 0 {
				log.Debug("pruned throttling state", "devices", n)
			}
		}
	}
}

func reportWorkerStats(w *worker.Worker, log *slog.Logger) {
	s := w.Stats()
	log.Info("worker totals",
		"consumed", s.Consumed, "positions", s.Positions, "alarms", s.Alarms,
		"snapshots", s.Snapshots, "status_writes", s.StatusWrites,
		"status_throttled", s.StatusThrottled, "undecodable", s.Undecodable,
		"write_failures", s.WriteFailures, "dead_lettered", s.DeadLettered)
	if s.DeadLettered > 0 {
		fmt.Fprintf(os.Stderr, "worker: %d events dead-lettered\n", s.DeadLettered)
	}
}
