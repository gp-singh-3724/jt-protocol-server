package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gurpreetsingh/jt-protocol-server/internal/app"
	"github.com/gurpreetsingh/jt-protocol-server/internal/device"
	"github.com/gurpreetsingh/jt-protocol-server/internal/events"
	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/internal/session"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/kafka"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/pg"
	redisstore "github.com/gurpreetsingh/jt-protocol-server/internal/store/redis"
	"github.com/gurpreetsingh/jt-protocol-server/internal/wirelog"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// runGateway wires and runs the JT/T 808 gateway.
//
// Every backend is optional and the gateway says at startup what it is missing.
// Without Redis it still serves devices, but its sessions are invisible to the
// API and no routed command can reach them; without Kafka the telemetry it
// produces is counted and dropped. Both are legitimate for a protocol bring-up
// against one device, and neither should be mistaken for a working platform,
// so each degradation is logged at warn with the consequence spelled out.
func runGateway(args []string) error {
	fs := flag.NewFlagSet("gateway", flag.ExitOnError)
	addr := fs.String("addr", ":7611", "listen address")
	devicesFile := fs.String("devices", "", "JSON file of provisioned devices; empty accepts none")
	postgresDSN := fs.String("postgres", "", "Postgres DSN to provision from; takes precedence over --devices")
	brokers := fs.String("brokers", "", "comma-separated Kafka seed brokers; empty keeps events in memory")
	redisAddr := fs.String("redis", "", "Redis address for the session registry and routed commands; empty keeps both local")
	logLevel := fs.String("log-level", "info", "debug, info, warn, error")
	logFormat := fs.String("log-format", "json", "json or text")
	wireSample := fs.Float64("wire-sample", 0.01, "fraction of devices whose frames are recorded")
	wirePath := fs.String("wire-log", "", "path for the wire log; empty disables recording")
	maxConns := fs.Int("max-conns", 12500, "connection ceiling for this instance")
	adminAddr := fs.String("admin-addr", ":9090", "health and statistics address; empty disables it")
	pprofOn := fs.Bool("pprof", false, "expose profiling endpoints on the admin address")
	if err := fs.Parse(args); err != nil {
		return err
	}

	log := app.Logger(*logLevel, *logFormat)
	ctx, stop := app.SignalContext(context.Background())
	defer stop()

	// Provisioning source. Postgres when given, because that is where a device
	// is added by anything else in the platform — the API, the worker, an
	// operator. A file whitelist cannot see those, so a gateway reading a file
	// refuses every vehicle added since it started, and picking them up means
	// restarting it and dropping every live session.
	//
	// The file remains for a bring-up against one device on a bench, where
	// standing up Postgres to admit a single terminal is not worth it.
	var provisioner gateway.Provisioner
	store := device.NewStore()
	if *devicesFile != "" {
		n, err := loadDevices(store, *devicesFile)
		if err != nil {
			return err
		}
		log.Info("provisioning loaded", "devices", n)
	}
	// A collision here would let one vehicle's video be served for another, so
	// it refuses to start rather than surfacing later as a support ticket.
	if err := store.CheckCollisions(); err != nil {
		return fmt.Errorf("provisioned fleet has colliding media identities: %w", err)
	}
	provisioner = store

	// Backends are closed after the sessions and the publisher that use them,
	// so their steps are collected separately as each one connects.
	var closeBackends []app.Step
	// Stopping the command consumer happens before anything else.
	var stopIntake []app.Step

	if *postgresDSN != "" {
		fleet, err := pg.New(ctx, *postgresDSN)
		if err != nil {
			return fmt.Errorf("postgres: %w", err)
		}
		if err := fleet.Ping(ctx); err != nil {
			return fmt.Errorf("postgres unreachable: %w", err)
		}
		provisioner = fleet
		closeBackends = append(closeBackends, app.Step{
			Name: "close-postgres", Do: func(context.Context) error { fleet.Close(); return nil },
		})
		log.Info("provisioning from postgres")
	} else if *devicesFile == "" {
		log.Warn("no --postgres and no --devices; every device will be refused at registration")
	}

	var registry gateway.Registry = session.NewMemory(nil)
	var router *redisstore.Router
	var results *redisstore.Results
	var announcer gateway.AttachmentAnnouncer
	// issuers remembers which instance is waiting on each routed command, so
	// the outcome goes back to it. Bounded by the commands actually in flight
	// on this gateway, and every entry is removed when its command settles.
	issuers := newIssuerTable(maxTrackedIssuers)
	var commandSink gateway.CommandSink
	if *redisAddr != "" {
		client := goredis.NewUniversalClient(&goredis.UniversalOptions{Addrs: []string{*redisAddr}})
		if err := client.Ping(ctx).Err(); err != nil {
			return fmt.Errorf("redis unreachable: %w", err)
		}
		registry = redisstore.NewWithClient(client, "")
		router = redisstore.NewRouter(client, redisstore.RouterOptions{Logger: log})
		results = redisstore.NewResults(client, redisstore.ResultOptions{})
		// Outcomes go back to whichever instance issued the command. Without
		// this the terminal executes it and the issuer waits out its deadline,
		// reporting a timeout for something that worked.
		commandSink = results.NewSender(issuers.get)
		// Attachment manifests announced here are read by whichever attachment
		// server the terminal is sent to, which is a different process.
		announcer = redisstore.NewManifests(client, redisstore.ManifestOptions{})
		closeBackends = append(closeBackends, app.Step{
			Name: "close-redis", Do: func(context.Context) error { return client.Close() },
		})
		log.Info("session registry connected", "redis", *redisAddr)
	} else {
		log.Warn("no --redis given; sessions are visible only to this instance and no routed command can reach it")
	}

	var sink events.Sink = events.NewMemorySink()
	if *brokers != "" {
		seeds := strings.Split(*brokers, ",")
		ks, err := kafka.NewSink(kafka.DefaultOptions(seeds...))
		if err != nil {
			return err
		}
		if err := ks.Ping(ctx); err != nil {
			return fmt.Errorf("kafka unreachable: %w", err)
		}
		sink = ks
		closeBackends = append(closeBackends, app.Step{
			Name: "close-kafka", Do: ks.Close,
		})
		log.Info("event sink connected", "brokers", seeds)
	} else {
		log.Warn("no --brokers given; events are produced and discarded, so nothing reaches storage")
	}
	publisher := events.NewPublisher(sink, 8192, 4)

	var wire gateway.WireLogger
	var wireFile *os.File
	if *wirePath != "" {
		f, err := os.OpenFile(*wirePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return fmt.Errorf("open wire log: %w", err)
		}
		wireFile = f
		wire = wirelog.New(f, wirelog.Config{SampleRate: *wireSample, MaxFrameBytes: 512})
	}

	cfg := gateway.DefaultConfig()
	cfg.Addr = *addr
	cfg.MaxConns = *maxConns

	srv, err := gateway.NewServer(cfg, gateway.Options{
		Provisioner: provisioner,
		Registry:    registry,
		Publisher:   publisher,
		WireLog:     wire,
		Announcer:   announcer,
		Commands:    commandSink,
		Logger:      log,
	})
	if err != nil {
		return err
	}

	// The instance consumes the stream named by the identifier it gave itself.
	// Nothing hands out these identifiers and nothing needs to know them in
	// advance: the API finds them in the registry, keyed by device.
	if router != nil {
		consumer := router.StartConsumer(ctx, srv.ID(), func(d redisstore.Delivery) {
			issuers.put(d.CommandID, string(d.Device), d.Issuer)
			if !srv.Deliver(d.Device, d.CommandID, d.Body) {
				// The registry said this instance held the socket and it does
				// not, so the device moved between the lookup and the routing.
				// The issuing dispatcher times the command out and the operator
				// retries; this line is how that gets explained afterwards.
				log.Warn("routed command has no local session",
					"command", d.CommandID, "gateway", srv.ID())
			}
		})
		stopIntake = append(stopIntake, app.Step{
			Name: "stop-command-consumer", Do: consumer.Stop,
		})
		log.Info("command routing connected", "gateway", srv.ID())
	}

	admin := app.NewAdmin(app.AdminConfig{Addr: *adminAddr, Pprof: *pprofOn}, log)
	// Liveness is unconditional; readiness is what the dependencies decide.
	// A gateway holding twelve thousand sessions with an unreachable Redis is
	// degraded and must be taken out of rotation, not restarted.
	if pinger, ok := registry.(interface{ Ping(context.Context) error }); ok {
		admin.Ready("redis", pinger.Ping)
	}
	if pinger, ok := sink.(interface{ Ping(context.Context) error }); ok {
		admin.Ready("kafka", pinger.Ping)
	}
	admin.Stat("gateway", func() any {
		s := srv.Snapshot()
		return map[string]any{
			"id": srv.ID(), "sessions_live": srv.Live(), "counters": s,
		}
	})
	admin.Stat("publisher", func() any { return publisher.Stats() })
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

	// Order matters. Stop accepting commands first, so nothing new arrives for
	// sockets that are about to close. Then drain sessions, then flush the
	// publisher: flushing first would lose everything the draining sessions
	// produced on their way out. The backends close last, because every step
	// above still needs them.
	// Readiness fails first, so that whatever routes to this instance stops
	// before its sockets start closing under it.
	steps := []app.Step{stopAdvertising}
	steps = append(steps, stopIntake...)
	steps = append(steps,
		app.Step{Name: "drain-sessions", Do: srv.Drain},
		app.Step{Name: "flush-publisher", Do: func(context.Context) error {
			err := publisher.Close()
			s := publisher.Stats()
			log.Info("publisher drained", "published", s.Published, "shed", s.Shed, "failed", s.Failed)
			return err
		}},
		app.Step{Name: "close-wire-log", Do: func(context.Context) error {
			if wireFile == nil {
				return nil
			}
			return wireFile.Close()
		}},
	)
	steps = append(steps, closeBackends...)
	// The admin listener closes last, so /readyz keeps answering "draining"
	// for the whole of the shutdown rather than going silent at the start of it.
	steps = append(steps, closeAdmin)

	return app.Shutdown(ctx, log, cfg.ShutdownTimeout, steps...)
}

// provisionedDevice mirrors one entry in the devices file.
type provisionedDevice struct {
	IMEI    string `json:"imei"`
	WireID  string `json:"wire_id,omitempty"`
	SIM1078 string `json:"sim_1078,omitempty"`
	Profile string `json:"profile,omitempty"`
}

func loadDevices(store *device.Store, path string) (int, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: operator-supplied path, by design
	if err != nil {
		return 0, fmt.Errorf("read devices: %w", err)
	}
	var list []provisionedDevice
	if err := json.Unmarshal(raw, &list); err != nil {
		return 0, fmt.Errorf("parse devices: %w", err)
	}
	for _, d := range list {
		imei, err := jtid.ParseIMEI(d.IMEI)
		if err != nil {
			return 0, fmt.Errorf("device %q: %w", d.IMEI, err)
		}
		rec := device.Record{
			IMEI:    imei,
			WireID:  jtid.DeviceID808(d.WireID),
			SIM1078: jtid.SIM1078(d.SIM1078),
			Profile: d.Profile,
		}
		if err := store.Add(rec); err != nil {
			return 0, err
		}
	}
	return len(list), nil
}
