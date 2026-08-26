package redis_test

import (
	"context"
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	goredis "github.com/redis/go-redis/v9"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	redisstore "github.com/gurpreetsingh/jt-protocol-server/internal/store/redis"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const (
	device    = jtid.CanonicalID("861234567890123")
	gatewayID = "gw-abc123"
)

// newRedis starts an in-process Redis. This is a real server implementation
// rather than a mock, so the tests exercise actual protocol behaviour —
// including TTL semantics and stream ordering — without needing a container.
func newRedis(t *testing.T) (*miniredis.Miniredis, goredis.UniversalClient) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := goredis.NewUniversalClient(&goredis.UniversalOptions{Addrs: []string{mr.Addr()}})
	t.Cleanup(func() { _ = client.Close() })
	return mr, client
}

func TestRegistryLifecycle(t *testing.T) {
	mr, client := newRedis(t)
	reg := redisstore.NewWithClient(client, "")
	ctx := context.Background()

	info := gateway.SessionInfo{
		GatewayID: gatewayID, WireID: "861234567890123",
		Version: jt808.Version2019, ConnectedAt: time.Now().UTC().Truncate(time.Second),
	}
	if err := reg.Register(ctx, device, info, 90*time.Second); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	got, ok := reg.LookupContext(ctx, device)
	if !ok {
		t.Fatal("Lookup() missed a device just registered")
	}
	if got.GatewayID != gatewayID {
		t.Errorf("GatewayID = %q, want %q", got.GatewayID, gatewayID)
	}
	if got.Version != jt808.Version2019 {
		t.Errorf("Version = %v, want 2019", got.Version)
	}

	if err := reg.Unregister(ctx, device); err != nil {
		t.Fatalf("Unregister() error = %v", err)
	}
	if _, ok := reg.LookupContext(ctx, device); ok {
		t.Error("Lookup() found a device after it was unregistered")
	}
	_ = mr
}

// TestLeaseExpires covers the property the whole registry design rests on:
// entries are leases, not records. A gateway that dies without cleaning up
// leaves nothing behind for longer than the TTL.
func TestLeaseExpires(t *testing.T) {
	mr, client := newRedis(t)
	reg := redisstore.NewWithClient(client, "")
	ctx := context.Background()

	if err := reg.Register(ctx, device, gateway.SessionInfo{GatewayID: gatewayID}, 90*time.Second); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	mr.FastForward(89 * time.Second)
	if _, ok := reg.LookupContext(ctx, device); !ok {
		t.Error("lease expired before its TTL")
	}

	mr.FastForward(2 * time.Second)
	if _, ok := reg.LookupContext(ctx, device); ok {
		t.Error("lease outlived its TTL; a dead gateway would keep receiving commands")
	}
}

// TestRefreshExtendsWithoutRewriting checks that a heartbeat costs one EXPIRE
// rather than a full write — at 100,000 devices heartbeating, the difference is
// the registry's entire write load.
func TestRefreshExtendsWithoutRewriting(t *testing.T) {
	mr, client := newRedis(t)
	reg := redisstore.NewWithClient(client, "")
	ctx := context.Background()

	if err := reg.Register(ctx, device, gateway.SessionInfo{GatewayID: gatewayID}, 60*time.Second); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	mr.FastForward(50 * time.Second)
	if err := reg.Refresh(ctx, device, 60*time.Second); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	mr.FastForward(50 * time.Second)

	got, ok := reg.LookupContext(ctx, device)
	if !ok {
		t.Fatal("lease expired despite being refreshed")
	}
	if got.GatewayID != gatewayID {
		t.Errorf("GatewayID = %q after refresh, want it preserved", got.GatewayID)
	}
}

// TestRefreshOfAbsentDeviceIsNoOp pins a deliberate choice: an expired lease
// must be re-established by a full registration so the gateway identifier is
// correct, never silently resurrected with stale contents.
func TestRefreshOfAbsentDeviceIsNoOp(t *testing.T) {
	_, client := newRedis(t)
	reg := redisstore.NewWithClient(client, "")
	ctx := context.Background()

	if err := reg.Refresh(ctx, device, 60*time.Second); err != nil {
		t.Errorf("Refresh() of an absent device error = %v, want nil", err)
	}
	if _, ok := reg.LookupContext(ctx, device); ok {
		t.Error("Refresh() resurrected an absent device")
	}
}

// TestReRegistrationReplaces covers the rolling-deploy case: a device
// reconnects to a new instance before the old one has noticed the socket is
// gone. Last writer wins is the only resolution that converges.
func TestReRegistrationReplaces(t *testing.T) {
	_, client := newRedis(t)
	reg := redisstore.NewWithClient(client, "")
	ctx := context.Background()

	if err := reg.Register(ctx, device, gateway.SessionInfo{GatewayID: "gw-old"}, time.Minute); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	if err := reg.Register(ctx, device, gateway.SessionInfo{GatewayID: "gw-new"}, time.Minute); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	got, _ := reg.LookupContext(ctx, device)
	if got.GatewayID != "gw-new" {
		t.Errorf("GatewayID = %q, want the most recent registration", got.GatewayID)
	}
}

func TestScanCountsLiveLeases(t *testing.T) {
	_, client := newRedis(t)
	reg := redisstore.NewWithClient(client, "")
	ctx := context.Background()

	for _, d := range []jtid.CanonicalID{"861000000000001", "861000000000002", "861000000000003"} {
		if err := reg.Register(ctx, d, gateway.SessionInfo{GatewayID: gatewayID}, time.Minute); err != nil {
			t.Fatalf("Register() error = %v", err)
		}
	}

	n, err := reg.Len(ctx)
	if err != nil {
		t.Fatalf("Len() error = %v", err)
	}
	if n != 3 {
		t.Errorf("Len() = %d, want 3", n)
	}

	devices, err := reg.Devices(ctx, 0)
	if err != nil {
		t.Fatalf("Devices() error = %v", err)
	}
	if len(devices) != 3 {
		t.Errorf("Devices() returned %d, want 3", len(devices))
	}
}

// TestRouterDeliversToTheOwningInstance is the multi-instance path: an API on
// one node issues a command for a device connected to another.
func TestRouterDeliversToTheOwningInstance(t *testing.T) {
	_, client := newRedis(t)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	router := redisstore.NewRouter(client, redisstore.RouterOptions{
		BlockFor: 50 * time.Millisecond, Logger: quiet,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	received := make(chan redisstore.Delivery, 4)
	consumer := router.StartConsumer(ctx, gatewayID, func(d redisstore.Delivery) {
		received <- d
	})
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
		defer stopCancel()
		_ = consumer.Stop(stopCtx)
	}()

	// Give the consumer a moment to resolve its starting position before the
	// first command is written.
	time.Sleep(100 * time.Millisecond)

	cmd := &command.Command{
		ID: "cmd-1", Device: device, MsgID: jt808.MsgSetParams,
		Body: &jt808.SetParams{Params: []jt808.Param{
			{ID: jt808.ParamHeartbeatInterval, Value: []byte{0, 0, 0, 30}},
		}},
		IssuedAt: time.Now(),
	}
	if err := router.Route(ctx, gatewayID, cmd); err != nil {
		t.Fatalf("Route() error = %v", err)
	}

	select {
	case got := <-received:
		if got.CommandID != "cmd-1" {
			t.Errorf("CommandID = %q, want cmd-1", got.CommandID)
		}
		if got.Device != device {
			t.Errorf("Device = %q, want %q", got.Device, device)
		}
		params, ok := got.Body.(*jt808.SetParams)
		if !ok {
			t.Fatalf("Body is %T, want *SetParams — the body did not survive routing", got.Body)
		}
		if len(params.Params) != 1 || params.Params[0].ID != jt808.ParamHeartbeatInterval {
			t.Errorf("routed parameters = %+v, want the heartbeat interval", params.Params)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("command never reached the owning instance")
	}
}

// TestRouterIgnoresOtherInstancesStreams checks the addressing: a command for
// one instance must not be picked up by another.
func TestRouterIgnoresOtherInstancesStreams(t *testing.T) {
	_, client := newRedis(t)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	router := redisstore.NewRouter(client, redisstore.RouterOptions{
		BlockFor: 50 * time.Millisecond, Logger: quiet,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	received := make(chan redisstore.Delivery, 4)
	consumer := router.StartConsumer(ctx, "gw-mine", func(d redisstore.Delivery) { received <- d })
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
		defer stopCancel()
		_ = consumer.Stop(stopCtx)
	}()
	time.Sleep(100 * time.Millisecond)

	if err := router.Route(ctx, "gw-somebody-else", &command.Command{
		ID: "cmd-2", Device: device, MsgID: jt808.MsgQueryParams,
		Body: &jt808.QueryParams{}, IssuedAt: time.Now(),
	}); err != nil {
		t.Fatalf("Route() error = %v", err)
	}

	select {
	case got := <-received:
		t.Fatalf("received a command addressed to another instance: %+v", got)
	case <-time.After(500 * time.Millisecond):
	}
}

func TestRouterRejectsUnroutableCommands(t *testing.T) {
	_, client := newRedis(t)
	router := redisstore.NewRouter(client, redisstore.RouterOptions{})
	ctx := context.Background()

	t.Run("no gateway", func(t *testing.T) {
		err := router.Route(ctx, "", &command.Command{ID: "x", Body: &jt808.QueryParams{}})
		if err == nil {
			t.Error("Route() accepted a command with no destination")
		}
	})

	t.Run("no body", func(t *testing.T) {
		err := router.Route(ctx, gatewayID, &command.Command{ID: "x"})
		if err == nil {
			t.Error("Route() accepted a command with no body")
		}
	})
}

// TestRouterDoesNotSkipCommandsBetweenReads covers the bug that starting from
// "$" introduces: that identifier means "whatever the end is now", so it
// re-resolves on every blocking read and a command written in the gap between
// two reads is skipped entirely.
//
// The consumer here uses a very short block window, which widens that gap until
// it is reliably observable.
func TestRouterDoesNotSkipCommandsBetweenReads(t *testing.T) {
	_, client := newRedis(t)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	router := redisstore.NewRouter(client, redisstore.RouterOptions{
		BlockFor: 10 * time.Millisecond, Logger: quiet,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	const total = 25
	received := make(chan string, total*2)
	consumer := router.StartConsumer(ctx, gatewayID, func(d redisstore.Delivery) {
		received <- d.CommandID
	})
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
		defer stopCancel()
		_ = consumer.Stop(stopCtx)
	}()
	time.Sleep(50 * time.Millisecond)

	for i := range total {
		cmd := &command.Command{
			ID: "cmd-" + strconv.Itoa(i), Device: device, MsgID: jt808.MsgQueryParams,
			Body: &jt808.QueryParams{}, IssuedAt: time.Now(),
		}
		if err := router.Route(ctx, gatewayID, cmd); err != nil {
			t.Fatalf("Route(%d) error = %v", i, err)
		}
		// Pause between sends so most land while the consumer is between reads.
		time.Sleep(5 * time.Millisecond)
	}

	seen := map[string]bool{}
	deadline := time.After(5 * time.Second)
	for len(seen) < total {
		select {
		case id := <-received:
			seen[id] = true
		case <-deadline:
			t.Fatalf("received %d of %d commands; the rest were skipped between reads", len(seen), total)
		}
	}
}
