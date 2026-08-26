package main

import (
	"context"
	"flag"
	"fmt"

	"github.com/gurpreetsingh/jt-protocol-server/internal/app"
	"github.com/gurpreetsingh/jt-protocol-server/internal/device"
	"github.com/gurpreetsingh/jt-protocol-server/internal/media"
)

// runMedia wires and runs the JT/T 1078 media relay.
//
// It is a separate component from the gateway on purpose. The two scale on
// different axes — connections versus bandwidth — and the relay is built to be
// relocatable onto cheaper-egress infrastructure without the control plane
// following it. See docs/03-capacity/egress-economics.md.
func runMedia(args []string) error {
	fs := flag.NewFlagSet("media", flag.ExitOnError)
	addr := fs.String("addr", ":7800", "listen address for terminal media connections")
	devicesFile := fs.String("devices", "", "JSON file of provisioned devices")
	maxSessions := fs.Int("max-sessions", 500, "concurrent stream ceiling for this node")
	allowH265 := fs.Bool("allow-h265", false, "accept H.265, which no browser can play without transcoding")
	whepAddr := fs.String("whep-addr", ":8090", "WebRTC signalling address; empty disables browser delivery")
	maxViewers := fs.Int("max-viewers", 500, "concurrent browser viewers")
	stun := fs.String("stun", "stun:stun.l.google.com:19302", "STUN server; empty for same-network viewers only")
	logLevel := fs.String("log-level", "info", "debug, info, warn, error")
	logFormat := fs.String("log-format", "json", "json or text")
	adminAddr := fs.String("admin-addr", ":9090", "health and statistics address; empty disables it")
	pprofOn := fs.Bool("pprof", false, "expose profiling endpoints on the admin address")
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

	// A media identifier is twelve digits and cannot be derived from a
	// fifteen-digit IMEI, so the relay resolves it through provisioning. A
	// device with no recorded media identifier simply cannot stream.
	registry, err := store.Registry1078()
	if err != nil {
		return fmt.Errorf("build media identity registry: %w", err)
	}
	if registry.Len() == 0 {
		log.Warn("no devices have a recorded JT/T 1078 identifier; every stream will be refused",
			"hint", "populate sim_1078 in the devices file once the vendor has confirmed what the field carries")
	}

	cfg := media.DefaultConfig()
	cfg.Addr = *addr
	cfg.MaxSessions = *maxSessions
	cfg.RequireBrowserPlayable = !*allowH265

	relay, err := media.New(cfg, registry, log)
	if err != nil {
		return err
	}

	ctx, stop := app.SignalContext(context.Background())
	defer stop()

	serveErr := make(chan error, 1)
	go func() { serveErr <- relay.Serve(ctx) }()

	admin := app.NewAdmin(app.AdminConfig{Addr: *adminAddr, Pprof: *pprofOn}, log)
	admin.Stat("media", func() any {
		return map[string]any{
			"sessions_live": relay.Live(),
			"refused":       relay.Refused(),
			"rejected":      relay.Rejected(),
		}
	})
	stopAdvertising, closeAdmin := admin.Serve(ctx)

	shutdown := []app.Step{{Name: "close-media-relay", Do: relay.Close}}

	// Browser delivery is optional. Without it the relay still ingests and
	// fans out frames, which is enough for recording and for another consumer
	// to attach — it just has no viewer.
	if *whepAddr != "" {
		whepCfg := media.DefaultWebRTCConfig()
		whepCfg.Addr = *whepAddr
		whepCfg.MaxViewers = *maxViewers
		if *stun == "" {
			whepCfg.ICEServers = nil
		} else {
			whepCfg.ICEServers = []string{*stun}
		}

		whep, err := media.NewWebRTCServer(whepCfg, relay, log)
		if err != nil {
			return err
		}
		go func() {
			if err := whep.ListenAndServe(ctx); err != nil {
				log.Error("webrtc signalling failed", "err", err)
			}
		}()
		// Viewers are dropped before the relay stops, so a browser sees a
		// closed connection rather than a stream that silently goes quiet.
		shutdown = append([]app.Step{{Name: "close-viewers", Do: whep.Shutdown}}, shutdown...)
	}

	select {
	case err := <-serveErr:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		log.Info("shutdown signal received")
	}

	shutdown = append([]app.Step{stopAdvertising}, shutdown...)
	shutdown = append(shutdown, closeAdmin)
	return app.Shutdown(ctx, log, cfg.IdleTimeout, shutdown...)
}
