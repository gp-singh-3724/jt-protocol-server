package gateway_test

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/device"
	"github.com/gurpreetsingh/jt-protocol-server/internal/events"
	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/internal/session"
	"github.com/gurpreetsingh/jt-protocol-server/internal/simulator"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

func TestMain(m *testing.M) {
	// A leaked goroutine per connection is invisible at ten devices and fatal
	// at a hundred thousand, so it is caught here rather than in production.
	goleak.VerifyTestMain(m,
		goleak.IgnoreTopFunction("internal/poll.runtime_pollWait"),
		goleak.IgnoreAnyFunction("net/http.(*persistConn).readLoop"),
	)
}

// harness is a whole gateway with in-memory dependencies: real sockets, real
// codec, real state machine, fakes only where the fake is a real
// implementation we own.
type harness struct {
	server   *gateway.Server
	store    *device.Store
	registry *session.Memory
	sink     *events.MemorySink
	pub      *events.Publisher
	commands *command.Dispatcher
	cmdStore *command.MemoryStore
	addr     string
	cancel   context.CancelFunc
	done     chan struct{}
}

func newHarness(t *testing.T, cfg gateway.Config, imeis []jtid.IMEI) *harness {
	t.Helper()

	store := device.NewStore()
	for _, imei := range imeis {
		if err := store.Add(device.Record{IMEI: imei}); err != nil {
			t.Fatalf("provision %s: %v", imei, err)
		}
	}
	// Every fleet must survive the 12-digit projection, or media streams would
	// be misroutable between vehicles.
	if err := store.CheckCollisions(); err != nil {
		t.Fatalf("provisioned fleet has colliding media identities: %v", err)
	}

	reg := session.NewMemory(nil)
	sink := events.NewMemorySink()
	pub := events.NewPublisher(sink, 4096, 2)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	cmdStore := command.NewMemoryStore()

	// The gateway needs a command sink and the dispatcher needs the gateway,
	// so the dispatcher is built after the server and handed in through a
	// forwarder. Using the real dispatcher rather than a fake is what makes
	// this an end-to-end test of the command path.
	sinkRef := &sinkForwarder{}

	srv, err := gateway.NewServer(cfg, gateway.Options{
		Provisioner: store,
		Registry:    reg,
		Publisher:   pub,
		Commands:    sinkRef,
		Logger:      quiet,
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}

	cmdCfg := command.DefaultConfig()
	cmdCfg.Timeout = 2 * time.Second
	dispatcher := command.New(cmdCfg, command.Options{
		Locator:   reg,
		Local:     srv,
		Store:     cmdStore,
		GatewayID: srv.ID(),
		Logger:    quiet,
	})
	sinkRef.set(dispatcher)

	ctx, cancel := context.WithCancel(context.Background())
	if err := srv.Listen(ctx); err != nil {
		cancel()
		t.Fatalf("Listen() error = %v", err)
	}

	h := &harness{
		server: srv, store: store, registry: reg, sink: sink, pub: pub,
		commands: dispatcher, cmdStore: cmdStore,
		addr: srv.Addr().String(), cancel: cancel,
		done: make(chan struct{}),
	}

	go func() {
		defer close(h.done)
		_ = srv.Serve(ctx)
	}()

	t.Cleanup(func() {
		cancel()
		drainCtx, drainCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer drainCancel()
		_ = srv.Drain(drainCtx)
		<-h.done
		_ = dispatcher.Close()
		_ = pub.Close()
	})
	return h
}

func testConfig() gateway.Config {
	cfg := gateway.DefaultConfig()
	cfg.Addr = "127.0.0.1:0"
	cfg.AcceptRate = 5000
	cfg.CloseJitter = 0
	cfg.DrainGrace = 200 * time.Millisecond
	cfg.Session.IdleTimeout = 5 * time.Second
	cfg.Session.RegistrationTimeout = 3 * time.Second
	cfg.Session.SessionTTL = 5 * time.Second
	return cfg
}

// TestFleetLifecycle is the end-to-end path: real terminals connect over real
// sockets, register, authenticate, report, and their positions arrive on the
// backbone keyed by the canonical device identity.
func TestFleetLifecycle(t *testing.T) {
	const devices = 25

	fleetCfg := simulator.DefaultFleetConfig()
	fleetCfg.Devices = devices
	fleetCfg.LocationInterval = 30 * time.Millisecond
	fleetCfg.HeartbeatInterval = 60 * time.Millisecond
	fleetCfg.RampRate = 5000
	fleetCfg.AlarmRate = 0

	fleet := simulator.NewFleet(fleetCfg)
	h := newHarness(t, testConfig(), fleet.IMEIs())

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	fleetDone := make(chan struct{})
	go func() { defer close(fleetDone); fleet.Run(ctx, h.addr) }()

	waitFor(t, 2*time.Second, func() bool { return h.registry.Len() == devices })

	summary := fleet.Summary()
	if summary.Authenticated != devices {
		t.Errorf("authenticated %d of %d devices", summary.Authenticated, devices)
	}

	waitFor(t, 2*time.Second, func() bool { return len(h.sink.ByKind("location")) >= devices })

	// Every device that authenticated must be present in the registry while
	// connected, or a command issued to it would have nowhere to go.
	if got := h.registry.Len(); got != devices {
		t.Errorf("registry holds %d sessions while connected, want %d", got, devices)
	}

	cancel()
	<-fleetDone

	// And every entry must go when the devices disconnect. Entries left to
	// expire on their own would misroute commands for the length of the TTL.
	waitFor(t, 2*time.Second, func() bool { return h.registry.Len() == 0 })

	offline := h.sink.ByKind("offline")
	if len(offline) != devices {
		t.Errorf("published %d offline events after disconnect, want %d", len(offline), devices)
	}

	// Partition keys carry the canonical identity. Per-device ordering depends
	// on this, so it is a correctness assertion rather than a formatting one.
	seen := map[string]bool{}
	for _, key := range h.sink.Keys() {
		if key == "" {
			t.Fatal("an event was published with an empty partition key")
		}
		seen[key] = true
	}
	if len(seen) != devices {
		t.Errorf("events carry %d distinct partition keys, want %d", len(seen), devices)
	}

	online := h.sink.ByKind("online")
	if len(online) != devices {
		t.Errorf("published %d online events, want %d", len(online), devices)
	}

	snap := h.server.Snapshot()
	if snap.Errors() > 0 {
		t.Errorf("gateway recorded %d decode errors on a clean fleet: %v", snap.Errors(), snap.DecodeErrors)
	}
	if snap.Panics > 0 {
		t.Errorf("gateway recorded %d panics", snap.Panics)
	}
	t.Logf("frames=%d sessions=%d events=%d", snap.Frames(), snap.SessionsOpened, h.sink.Len())
}

// TestUnprovisionedDeviceIsRefused covers the whitelist, which is the primary
// control available on a protocol with no transport security.
func TestUnprovisionedDeviceIsRefused(t *testing.T) {
	fleetCfg := simulator.DefaultFleetConfig()
	fleetCfg.Devices = 1
	fleetCfg.LocationInterval = 30 * time.Millisecond
	fleet := simulator.NewFleet(fleetCfg)

	// Deliberately provision nobody.
	h := newHarness(t, testConfig(), nil)

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); fleet.Run(ctx, h.addr) }()
	<-done

	if h.registry.Len() != 0 {
		t.Errorf("registry holds %d sessions for unprovisioned devices", h.registry.Len())
	}
	if n := len(h.sink.ByKind("location")); n != 0 {
		t.Errorf("%d locations from an unprovisioned device reached the backbone", n)
	}
}

// TestAlarmsReachTheAlarmStream pins the shedding policy end to end: an alarm
// is published on its own topic as well as the location stream.
func TestAlarmsReachTheAlarmStream(t *testing.T) {
	fleetCfg := simulator.DefaultFleetConfig()
	fleetCfg.Devices = 5
	fleetCfg.LocationInterval = 20 * time.Millisecond
	fleetCfg.AlarmRate = 1.0
	fleetCfg.RampRate = 5000

	fleet := simulator.NewFleet(fleetCfg)
	h := newHarness(t, testConfig(), fleet.IMEIs())

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); fleet.Run(ctx, h.addr) }()

	waitFor(t, 2*time.Second, func() bool { return len(h.sink.ByKind("alarm")) > 0 })
	cancel()
	<-done

	alarms := h.sink.ByKind("alarm")
	locations := h.sink.ByKind("location")
	if len(alarms) == 0 {
		t.Fatal("no alarm events published")
	}
	if len(locations) < len(alarms) {
		t.Errorf("published %d alarms but only %d locations; an alarm must appear on both streams",
			len(alarms), len(locations))
	}
}

// TestCommandRoundTrip drives a platform-issued command through the real
// dispatcher: registry lookup, local delivery, onto the wire, and back via the
// terminal's acknowledgement resolved by serial and epoch.
func TestCommandRoundTrip(t *testing.T) {
	fleetCfg := simulator.DefaultFleetConfig()
	fleetCfg.Devices = 1
	fleetCfg.LocationInterval = 50 * time.Millisecond
	fleet := simulator.NewFleet(fleetCfg)

	h := newHarness(t, testConfig(), fleet.IMEIs())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); fleet.Run(ctx, h.addr) }()

	waitFor(t, 2*time.Second, func() bool { return h.registry.Len() == 1 })

	target := jtid.CanonicalID(fleet.IMEIs()[0])
	info, ok := h.registry.Lookup(target)
	if !ok {
		t.Fatal("device absent from the registry after authenticating")
	}
	if info.GatewayID != h.server.ID() {
		t.Errorf("registry points at %q, want this instance %q", info.GatewayID, h.server.ID())
	}

	cmd, err := h.commands.Send(ctx, target, &jt808.QueryParams{}, command.SourceAPI)
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}

	waitCtx, waitCancel := context.WithTimeout(ctx, 3*time.Second)
	defer waitCancel()
	done2, err := h.commands.Wait(waitCtx, cmd.ID)
	if err != nil {
		t.Fatalf("Wait() error = %v", err)
	}

	if done2.State != command.StateAcked {
		t.Errorf("State = %v, want acked", done2.State)
	}
	if !done2.OK() {
		t.Errorf("command result = %d, want OK", done2.Result)
	}
	if done2.Latency() <= 0 {
		t.Error("command latency was not recorded")
	}

	// The audit trail must show the whole lifecycle, not just the outcome.
	stored, ok := h.cmdStore.Get(cmd.ID)
	if !ok {
		t.Fatal("command absent from the audit trail")
	}
	if stored.SentAt.IsZero() {
		t.Error("audit trail does not record when the command reached the wire")
	}

	cancel()
	<-done
	t.Logf("command %s acked in %s", cmd.ID, done2.Latency().Round(time.Millisecond))
}

// TestAdversarialTrafficDoesNotKillTheGateway feeds deliberately malformed
// frames alongside good ones. The gateway must count the damage and keep
// serving: one bad frame must never take down the sessions sharing an instance.
func TestAdversarialTrafficDoesNotKillTheGateway(t *testing.T) {
	fleetCfg := simulator.DefaultFleetConfig()
	fleetCfg.Devices = 10
	fleetCfg.LocationInterval = 20 * time.Millisecond
	fleetCfg.RampRate = 5000
	fleetCfg.AdversarialFraction = 1.0

	fleet := simulator.NewFleet(fleetCfg)
	h := newHarness(t, testConfig(), fleet.IMEIs())

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); fleet.Run(ctx, h.addr) }()

	waitFor(t, 2*time.Second, func() bool { return len(h.sink.ByKind("location")) > 0 })
	cancel()
	<-done

	snap := h.server.Snapshot()
	if snap.Panics > 0 {
		t.Errorf("malformed input caused %d panics", snap.Panics)
	}
	// Corrupted frames must be rejected, not silently accepted as valid data.
	if snap.Errors() == 0 {
		t.Error("deliberately corrupted frames produced no decode errors; corruption was accepted")
	}
	// And good frames from the same devices must still get through.
	if len(h.sink.ByKind("location")) == 0 {
		t.Error("no locations survived; the gateway did not recover from corruption")
	}
	t.Logf("decode errors by kind: %v", snap.DecodeErrors)
}

// TestDrainRemovesRegistryEntries covers the rolling-deploy case. Leaving
// entries to expire would misroute commands for the length of the TTL.
func TestDrainRemovesRegistryEntries(t *testing.T) {
	fleetCfg := simulator.DefaultFleetConfig()
	fleetCfg.Devices = 8
	fleetCfg.LocationInterval = 50 * time.Millisecond
	fleetCfg.RampRate = 5000
	fleet := simulator.NewFleet(fleetCfg)

	h := newHarness(t, testConfig(), fleet.IMEIs())

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); fleet.Run(ctx, h.addr) }()

	waitFor(t, 2*time.Second, func() bool { return h.registry.Len() == 8 })

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer drainCancel()
	if err := h.server.Drain(drainCtx); err != nil {
		t.Errorf("Drain() error = %v", err)
	}

	if got := h.registry.Len(); got != 0 {
		t.Errorf("drain left %d registry entries; commands would be misrouted for the TTL", got)
	}
	cancel()
	<-done
}

// sinkForwarder breaks the construction cycle between the server and the
// dispatcher: the server needs a sink at build time, the dispatcher needs the
// server. Calls before the dispatcher is set are dropped, which cannot happen
// in practice because nothing is accepted until Serve starts.
type sinkForwarder struct {
	mu   sync.RWMutex
	sink gateway.CommandSink
}

func (f *sinkForwarder) set(s gateway.CommandSink) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sink = s
}

func (f *sinkForwarder) get() gateway.CommandSink {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.sink
}

func (f *sinkForwarder) Sent(ctx context.Context, ev gateway.CommandSent) {
	if s := f.get(); s != nil {
		s.Sent(ctx, ev)
	}
}

func (f *sinkForwarder) Complete(ctx context.Context, res gateway.CommandResult) {
	if s := f.get(); s != nil {
		s.Complete(ctx, res)
	}
}

// waitFor polls until cond holds or the deadline passes. Polling is used rather
// than a sleep so that a fast machine finishes fast and a slow one still passes.
func waitFor(t *testing.T, limit time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", limit)
}
