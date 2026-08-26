package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/app"
	"github.com/gurpreetsingh/jt-protocol-server/internal/simulator"
)

// runSim drives synthetic terminals against a gateway.
//
// The same library backs the in-process end-to-end tests, so a simulator bug
// surfaces in the fast test loop rather than at hour nineteen of a soak run.
func runSim(args []string) error {
	fs := flag.NewFlagSet("sim", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:7611", "gateway address")
	count := fs.Int("devices", 100, "number of terminals to emulate")
	seed := fs.Int64("seed", 20260826, "scenario seed; the whole run is reproducible from this")
	rampRate := fs.Int("ramp", 200, "connections per second")
	locationInterval := fs.Duration("location-interval", 10*time.Second, "position reporting cadence")
	heartbeat := fs.Duration("heartbeat", 30*time.Second, "heartbeat cadence")
	alarmRate := fs.Float64("alarm-rate", 0.01, "per-report probability of an alarm")
	adversarial := fs.Float64("adversarial", 0, "fraction of devices that misbehave")
	duration := fs.Duration("duration", 0, "how long to run; zero runs until interrupted")
	provisionOut := fs.String("write-provisioning", "", "write a devices file for these identities and exit")
	logLevel := fs.String("log-level", "info", "debug, info, warn, error")
	if err := fs.Parse(args); err != nil {
		return err
	}

	log := app.Logger(*logLevel, "text")

	cfg := simulator.DefaultFleetConfig()
	cfg.Devices = *count
	cfg.Seed = *seed
	cfg.RampRate = *rampRate
	cfg.LocationInterval = *locationInterval
	cfg.HeartbeatInterval = *heartbeat
	cfg.AlarmRate = *alarmRate
	cfg.AdversarialFraction = *adversarial

	fleet := simulator.NewFleet(cfg)

	// The gateway refuses unprovisioned devices, so a run needs its identities
	// registered first. Emitting the file here keeps the two in step.
	if *provisionOut != "" {
		return writeProvisioning(fleet, *provisionOut)
	}

	ctx, stop := app.SignalContext(context.Background())
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}

	log.Info("fleet starting", "devices", cfg.Devices, "addr", *addr, "seed", cfg.Seed)
	start := time.Now()
	fleet.Run(ctx, *addr)

	// A machine-readable summary, because a load run whose outcome depends on
	// someone reading a graph is a load run without a result.
	summary := fleet.Summary()
	out, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(out))
	log.Info("fleet finished", "elapsed", time.Since(start).Round(time.Millisecond))

	if summary.Devices > 0 && summary.Authenticated < uint64(summary.Devices) {
		return fmt.Errorf("only %d of %d devices authenticated", summary.Authenticated, summary.Devices)
	}
	return nil
}

func writeProvisioning(fleet *simulator.Fleet, path string) error {
	list := make([]provisionedDevice, 0, len(fleet.IMEIs()))
	for _, imei := range fleet.IMEIs() {
		list = append(list, provisionedDevice{IMEI: string(imei)})
	}
	out, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return err
	}
	fmt.Printf("wrote %d provisioned devices to %s\n", len(list), path)
	return nil
}
