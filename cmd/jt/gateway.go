package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/gurpreetsingh/jt-protocol-server/internal/app"
	"github.com/gurpreetsingh/jt-protocol-server/internal/device"
	"github.com/gurpreetsingh/jt-protocol-server/internal/events"
	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/internal/session"
	"github.com/gurpreetsingh/jt-protocol-server/internal/wirelog"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// runGateway wires and runs the JT/T 808 gateway.
//
// Storage is in-memory for now: the Redis registry and Kafka publisher slot in
// behind the same interfaces without the gateway changing, because those
// interfaces are declared by the consumer.
func runGateway(args []string) error {
	fs := flag.NewFlagSet("gateway", flag.ExitOnError)
	addr := fs.String("addr", ":7611", "listen address")
	devicesFile := fs.String("devices", "", "JSON file of provisioned devices; empty accepts none")
	logLevel := fs.String("log-level", "info", "debug, info, warn, error")
	logFormat := fs.String("log-format", "json", "json or text")
	wireSample := fs.Float64("wire-sample", 0.01, "fraction of devices whose frames are recorded")
	wirePath := fs.String("wire-log", "", "path for the wire log; empty disables recording")
	maxConns := fs.Int("max-conns", 12500, "connection ceiling for this instance")
	if err := fs.Parse(args); err != nil {
		return err
	}

	log := app.Logger(*logLevel, *logFormat)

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

	registry := session.NewMemory(nil)
	sink := events.NewMemorySink()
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
		Provisioner: store,
		Registry:    registry,
		Publisher:   publisher,
		WireLog:     wire,
		Logger:      log,
	})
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

	// Order matters: stop accepting and drain sessions first, then flush the
	// publisher. Flushing first would lose everything the draining sessions
	// produced on their way out.
	return app.Shutdown(ctx, log, cfg.ShutdownTimeout,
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
