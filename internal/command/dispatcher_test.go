package command_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const (
	thisGateway = "gw-local"
	device      = jtid.CanonicalID("861234567890123")
)

// fakeLocator answers where a device is connected.
type fakeLocator struct {
	mu    sync.Mutex
	where map[jtid.CanonicalID]string
}

func (f *fakeLocator) Lookup(d jtid.CanonicalID) (gateway.SessionInfo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	gw, ok := f.where[d]
	if !ok {
		return gateway.SessionInfo{}, false
	}
	return gateway.SessionInfo{GatewayID: gw}, true
}

// fakeDeliverer records what reached a socket, and can refuse.
type fakeDeliverer struct {
	mu       sync.Mutex
	refuse   bool
	accepted []string
}

func (f *fakeDeliverer) Deliver(_ jtid.CanonicalID, commandID string, _ jt808.Body) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse {
		return false
	}
	f.accepted = append(f.accepted, commandID)
	return true
}

func (f *fakeDeliverer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.accepted)
}

type harness struct {
	d       *command.Dispatcher
	locator *fakeLocator
	local   *fakeDeliverer
	store   *command.MemoryStore
	now     time.Time
	mu      sync.Mutex
}

func newHarness(t *testing.T, cfg command.Config) *harness {
	t.Helper()
	h := &harness{
		locator: &fakeLocator{where: map[jtid.CanonicalID]string{device: thisGateway}},
		local:   &fakeDeliverer{},
		store:   command.NewMemoryStore(),
		now:     time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC),
	}
	h.d = command.New(cfg, command.Options{
		Locator:   h.locator,
		Local:     h.local,
		Store:     h.store,
		GatewayID: thisGateway,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:       h.clock,
	})
	t.Cleanup(func() { _ = h.d.Close() })
	return h
}

func (h *harness) clock() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	h.now = h.now.Add(d)
	h.mu.Unlock()
}

func testConfig() command.Config {
	cfg := command.DefaultConfig()
	cfg.Timeout = 30 * time.Second
	// The sweeper is driven explicitly in tests; a long interval keeps it from
	// firing on its own and making assertions racy.
	cfg.SweepInterval = time.Hour
	return cfg
}

func TestSendAndAcknowledge(t *testing.T) {
	h := newHarness(t, testConfig())
	ctx := context.Background()

	// A text message is answered by the general response, so acknowledging it
	// is the whole of its lifecycle. Commands that carry a question of their
	// own are not finished by an acknowledgement — see
	// TestAQueryIsNotFinishedByItsAcknowledgement.
	cmd, err := h.d.Send(ctx, device, &jt808.TextMessage{Text: "hello"}, command.SourceAPI)
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	if cmd.State != command.StatePending {
		t.Errorf("State = %v, want pending", cmd.State)
	}
	if h.local.count() != 1 {
		t.Fatalf("delivered %d commands, want 1", h.local.count())
	}

	// The gateway reports the serial it assigned at write time.
	h.d.Sent(ctx, gateway.CommandSent{
		CommandID: cmd.ID, Device: device, Serial: 42, Epoch: 0,
	})
	if cmd.State != command.StateSent {
		t.Errorf("State = %v, want sent", cmd.State)
	}

	// The terminal answers with only the serial; the dispatcher resolves it.
	h.d.Complete(ctx, gateway.CommandResult{
		Device: device, Serial: 42, Epoch: 0, Result: jt808.ResultOK,
	})

	if cmd.State != command.StateAcked {
		t.Errorf("State = %v, want acked", cmd.State)
	}
	if !cmd.OK() {
		t.Error("OK() = false for a successful acknowledgement")
	}
	if h.d.InFlight() != 0 {
		t.Errorf("InFlight() = %d after completion, want 0", h.d.InFlight())
	}
}

// TestCorrelationSurvivesSerialWrap is the reason the epoch exists. Two
// commands share serial 42 in different epochs; each acknowledgement must
// resolve to its own command, not to whichever happened to be found first.
func TestCorrelationSurvivesSerialWrap(t *testing.T) {
	h := newHarness(t, testConfig())
	ctx := context.Background()

	older, err := h.d.Send(ctx, device, &jt808.TextMessage{Text: "one"}, command.SourceAPI)
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	h.d.Sent(ctx, gateway.CommandSent{CommandID: older.ID, Device: device, Serial: 42, Epoch: 0})

	newer, err := h.d.Send(ctx, device, &jt808.TextMessage{Text: "two"}, command.SourceAPI)
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	// The connection's serial counter has wrapped since the first command.
	h.d.Sent(ctx, gateway.CommandSent{CommandID: newer.ID, Device: device, Serial: 42, Epoch: 1})

	// An acknowledgement from the new epoch must settle the new command only.
	h.d.Complete(ctx, gateway.CommandResult{
		Device: device, Serial: 42, Epoch: 1, Result: jt808.ResultOK,
	})

	if newer.State != command.StateAcked {
		t.Errorf("newer command State = %v, want acked", newer.State)
	}
	if older.State == command.StateAcked {
		t.Error("an acknowledgement from epoch 1 resolved the epoch 0 command; serials alias without the epoch")
	}
	if older.State.Terminal() {
		t.Errorf("older command State = %v, want it still pending", older.State)
	}
}

func TestOfflineDeviceFailsImmediately(t *testing.T) {
	h := newHarness(t, testConfig())

	cmd, err := h.d.Send(context.Background(), "999999999999999", &jt808.QueryParams{}, command.SourceAPI)
	if !errors.Is(err, command.ErrDeviceOffline) {
		t.Fatalf("error = %v, want ErrDeviceOffline", err)
	}
	if cmd.State != command.StateFailed {
		t.Errorf("State = %v, want failed", cmd.State)
	}
	// Even a refused command is recorded: the audit trail must show that
	// somebody tried.
	if _, ok := h.store.Get(cmd.ID); !ok {
		t.Error("a refused command was not written to the audit trail")
	}
}

// TestTimeoutIsDistinctFromFailure pins a distinction that matters
// operationally: a command that was written but never acknowledged has an
// unknown outcome, and a terminal that reboots on command cannot acknowledge
// having rebooted.
func TestTimeoutIsDistinctFromFailure(t *testing.T) {
	h := newHarness(t, testConfig())
	ctx := context.Background()

	sent, err := h.d.Send(ctx, device, &jt808.TerminalControl{Command: jt808.ControlReset}, command.SourceConsole)
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	h.d.Sent(ctx, gateway.CommandSent{CommandID: sent.ID, Device: device, Serial: 7})

	neverSent, err := h.d.Send(ctx, device, &jt808.QueryParams{}, command.SourceAPI)
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}

	h.advance(31 * time.Second)
	h.d.Expire()

	if sent.State != command.StateTimedOut {
		t.Errorf("written command State = %v, want timed-out", sent.State)
	}
	if neverSent.State != command.StateExpired {
		t.Errorf("unwritten command State = %v, want expired", neverSent.State)
	}
	if h.d.InFlight() != 0 {
		t.Errorf("InFlight() = %d after expiry, want 0", h.d.InFlight())
	}
}

// TestDestructiveCommandsAreMarked covers the retry policy. Resending a reboot
// or an SD-card format because an acknowledgement was slow is a support
// incident, so these are identified at dispatch.
func TestDestructiveCommandsAreMarked(t *testing.T) {
	tests := []struct {
		name string
		body jt808.Body
		want bool
	}{
		{"reboot", &jt808.TerminalControl{Command: jt808.ControlReset}, true},
		{"factory reset", &jt808.TerminalControl{Command: jt808.ControlFactoryReset}, true},
		{"shutdown", &jt808.TerminalControl{Command: jt808.ControlShutdown}, true},
		{"query upgrade", &jt808.TerminalControl{Command: jt808.ControlQueryUpgrade}, false},
		{"query params", &jt808.QueryParams{}, false},
		{"harmless param", &jt808.SetParams{Params: []jt808.Param{
			{ID: jt808.ParamHeartbeatInterval, Value: []byte{0, 0, 0, 30}},
		}}, false},
		{"server address change", &jt808.SetParams{Params: []jt808.Param{
			{ID: jt808.ParamMainServerAddr, Value: []byte("gw.example.in")},
		}}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := command.IsDestructive(tt.body); got != tt.want {
				t.Errorf("IsDestructive() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestUnroutableWhenOwnedByAnotherInstance(t *testing.T) {
	h := newHarness(t, testConfig())
	h.locator.mu.Lock()
	h.locator.where[device] = "gw-elsewhere"
	h.locator.mu.Unlock()

	// With no router configured, a command for a device held elsewhere is
	// refused rather than silently dropped.
	cmd, err := h.d.Send(context.Background(), device, &jt808.QueryParams{}, command.SourceAPI)
	if !errors.Is(err, command.ErrUnroutable) {
		t.Fatalf("error = %v, want ErrUnroutable", err)
	}
	if cmd.State != command.StateFailed {
		t.Errorf("State = %v, want failed", cmd.State)
	}
}

func TestRefusedDeliveryFailsTheCommand(t *testing.T) {
	h := newHarness(t, testConfig())
	h.local.refuse = true

	cmd, err := h.d.Send(context.Background(), device, &jt808.QueryParams{}, command.SourceAPI)
	if err == nil {
		t.Fatal("Send() succeeded although delivery was refused")
	}
	if cmd.State != command.StateFailed {
		t.Errorf("State = %v, want failed", cmd.State)
	}
}

func TestWaitReturnsOnCompletion(t *testing.T) {
	h := newHarness(t, testConfig())
	ctx := context.Background()

	cmd, err := h.d.Send(ctx, device, &jt808.TextMessage{Text: "hello"}, command.SourceAPI)
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	h.d.Sent(ctx, gateway.CommandSent{CommandID: cmd.ID, Device: device, Serial: 5})

	done := make(chan *command.Command, 1)
	go func() {
		waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		got, err := h.d.Wait(waitCtx, cmd.ID)
		if err != nil {
			done <- nil
			return
		}
		done <- got
	}()

	time.Sleep(10 * time.Millisecond)
	h.d.Complete(ctx, gateway.CommandResult{Device: device, Serial: 5, Result: jt808.ResultOK})

	select {
	case got := <-done:
		if got == nil {
			t.Fatal("Wait() returned an error")
		}
		if got.State != command.StateAcked {
			t.Errorf("State = %v, want acked", got.State)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Wait() did not return after completion")
	}
}

// TestUnmatchedAcknowledgementIsIgnored covers a terminal answering something
// this instance never sent — routine after a restart, and not an error.
func TestUnmatchedAcknowledgementIsIgnored(t *testing.T) {
	h := newHarness(t, testConfig())

	h.d.Complete(context.Background(), gateway.CommandResult{
		Device: device, Serial: 9999, Epoch: 3, Result: jt808.ResultOK,
	})

	if h.d.InFlight() != 0 {
		t.Errorf("InFlight() = %d, want 0", h.d.InFlight())
	}
}

func TestInFlightLimitIsEnforced(t *testing.T) {
	cfg := testConfig()
	cfg.MaxInFlight = 2
	h := newHarness(t, cfg)
	ctx := context.Background()

	for range 2 {
		if _, err := h.d.Send(ctx, device, &jt808.QueryParams{}, command.SourceAPI); err != nil {
			t.Fatalf("Send() error = %v", err)
		}
	}
	if _, err := h.d.Send(ctx, device, &jt808.QueryParams{}, command.SourceAPI); err == nil {
		t.Error("Send() exceeded the in-flight limit; a stuck fleet would grow the table without bound")
	}
}

func TestAuditTrailRecordsEveryTransition(t *testing.T) {
	h := newHarness(t, testConfig())
	ctx := context.Background()

	cmd, err := h.d.Send(ctx, device, &jt808.TerminalControl{Command: jt808.ControlReset}, command.SourceConsole)
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	h.d.Sent(ctx, gateway.CommandSent{CommandID: cmd.ID, Device: device, Serial: 11})
	h.d.Complete(ctx, gateway.CommandResult{Device: device, Serial: 11, Result: jt808.ResultOK})

	stored, ok := h.store.Get(cmd.ID)
	if !ok {
		t.Fatal("command absent from the audit trail")
	}
	if stored.State != command.StateAcked {
		t.Errorf("recorded State = %v, want acked", stored.State)
	}
	if stored.Source != command.SourceConsole {
		t.Errorf("recorded Source = %q, want console", stored.Source)
	}
	if !stored.Destructive {
		t.Error("a reboot was not recorded as destructive")
	}
	if stored.SentAt.IsZero() || stored.CompletedAt.IsZero() {
		t.Error("audit trail is missing timestamps")
	}

	if got := h.store.ForDevice(device); len(got) != 1 {
		t.Errorf("ForDevice returned %d commands, want 1", len(got))
	}
}
