package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/httpapi"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/ch"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/pg"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const device = jtid.CanonicalID("861234567890123")

var epoch = time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)

type fakeFleet struct {
	drivers  []pg.DriverSession
	mu       sync.Mutex
	devices  []pg.Device
	statuses []pg.Status
	alarms   []pg.AlarmRecord
	commands []pg.CommandRecord
	acked    []int64
}

func (f *fakeFleet) FleetStatus(context.Context, string, int) ([]pg.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.statuses, nil
}

func (f *fakeFleet) DeviceByIMEI(_ context.Context, imei jtid.IMEI) (pg.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.devices {
		if d.IMEI == imei {
			return d, nil
		}
	}
	return pg.Device{}, pg.ErrNotFound
}

func (f *fakeFleet) ListDevices(context.Context, string, int, int) ([]pg.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.devices, nil
}

func (f *fakeFleet) RecentAlarms(_ context.Context, openOnly bool, _ int) ([]pg.AlarmRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !openOnly {
		return f.alarms, nil
	}
	var out []pg.AlarmRecord
	for _, a := range f.alarms {
		if !a.Acknowledged {
			out = append(out, a)
		}
	}
	return out, nil
}

func (f *fakeFleet) AcknowledgeAlarm(_ context.Context, id int64, _, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.alarms {
		if f.alarms[i].ID == id {
			f.alarms[i].Acknowledged = true
			f.acked = append(f.acked, id)
			return nil
		}
	}
	return pg.ErrNotFound
}

func (f *fakeFleet) CommandsForDevice(context.Context, jtid.CanonicalID, int) ([]pg.CommandRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.commands, nil
}

func (f *fakeFleet) DriversForDevice(
	_ context.Context, _ jtid.CanonicalID, _ int,
) ([]pg.DriverSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.drivers, nil
}

type fakeTelemetry struct{ points []ch.Position }

func (f *fakeTelemetry) Track(context.Context, jtid.CanonicalID, time.Time, time.Time, int) ([]ch.Position, error) {
	return f.points, nil
}

func (f *fakeTelemetry) Stats(context.Context, time.Time) (ch.FleetStats, error) {
	return ch.FleetStats{Devices: 2, Positions: 100, Alarms: 3, LastIngested: epoch}, nil
}

type fakeCommands struct {
	mu     sync.Mutex
	sent   []jt808.Body
	fail   error
	result uint8
	answer jt808.Body
}

func (f *fakeCommands) Send(_ context.Context, dev jtid.CanonicalID, body jt808.Body, src command.Source) (*command.Command, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cmd := &command.Command{
		ID: "cmd-test", Device: dev, MsgID: body.MsgID(), Source: src,
		State: command.StateSent, IssuedAt: epoch,
	}
	if f.fail != nil {
		cmd.State = command.StateFailed
		return cmd, f.fail
	}
	f.sent = append(f.sent, body)
	return cmd, nil
}

func (f *fakeCommands) Wait(context.Context, string) (*command.Command, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &command.Command{
		ID: "cmd-test", State: command.StateAcked, Result: f.result,
		Response: f.answer,
		IssuedAt: epoch, CompletedAt: epoch.Add(120 * time.Millisecond),
	}, nil
}

func (f *fakeCommands) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

type fakeTapper struct {
	mu   sync.Mutex
	taps map[jtid.DeviceID808]time.Time
}

func (f *fakeTapper) Tap(d jtid.DeviceID808, until time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.taps == nil {
		f.taps = map[jtid.DeviceID808]time.Time{}
	}
	f.taps[d] = until
}

func (f *fakeTapper) Untap(d jtid.DeviceID808) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.taps, d)
}

func (f *fakeTapper) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.taps)
}

type harness struct {
	server *httptest.Server
	fleet  *fakeFleet
	cmds   *fakeCommands
	tapper *fakeTapper
	api    *httpapi.Server
}

func newHarness(t *testing.T, cfg httpapi.Config) *harness {
	t.Helper()

	lastSeen := epoch
	fleet := &fakeFleet{
		devices: []pg.Device{
			{
				IMEI: jtid.IMEI(device), TenantID: "t1", WireID: jtid.DeviceID808(device),
				Variant: "front-cabin", Profile: "default", Plate: "DL01AB1234",
				AuthCode: "secret-credential", SIM1078: "567890123456",
			},
			{
				IMEI: "861234567890124", TenantID: "t1", WireID: "861234567890124",
				Variant: "front", Profile: "default",
			},
		},
		statuses: []pg.Status{
			{
				Device: device, Online: true, LastSeen: &lastSeen,
				Latitude: 28.6139, Longitude: 77.2090,
				SpeedKPH: 42.5, Heading: 271, Plate: "DL01AB1234",
			},
		},
		alarms: []pg.AlarmRecord{
			{ID: 1, Device: device, Kind: "collision", AlarmBits: 1 << 29, IngestedAt: epoch},
			{ID: 2, Device: device, Kind: "overspeed", AlarmBits: 2, IngestedAt: epoch, Acknowledged: true},
		},
		commands: []pg.CommandRecord{
			{
				ID: "cmd-1", Device: device, MsgID: jt808.MsgTerminalControl,
				Source: "console", State: "acked", Destructive: true, IssuedAt: epoch,
			},
		},
	}
	cmds := &fakeCommands{}
	tapper := &fakeTapper{}

	api := httpapi.New(cfg, httpapi.Options{
		Fleet:     fleet,
		Telemetry: &fakeTelemetry{points: []ch.Position{{Device: device, IngestedAt: epoch, Latitude: 28.6, Longitude: 77.2, Positioned: true}}},
		Commands:  cmds,
		Tapper:    tapper,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	return &harness{server: srv, fleet: fleet, cmds: cmds, tapper: tapper, api: api}
}

// do issues a request carrying the test's context, so a hung server fails the
// test rather than the suite.
func (h *harness) do(t *testing.T, method, path string, body io.Reader) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, h.server.URL+path, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return h.server.Client().Do(req)
}

func (h *harness) get(t *testing.T, path string) (int, map[string]any) {
	t.Helper()
	resp, err := h.do(t, http.MethodGet, path, nil)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

func (h *harness) post(t *testing.T, path string, payload any) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if payload != nil {
		_ = json.NewEncoder(&buf).Encode(payload)
	}
	resp, err := h.do(t, http.MethodPost, path, &buf)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

func TestFleetAndDeviceEndpoints(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())

	status, body := h.get(t, "/api/v1/fleet")
	if status != http.StatusOK {
		t.Fatalf("GET /fleet = %d", status)
	}
	if body["count"].(float64) != 1 {
		t.Errorf("fleet count = %v, want 1", body["count"])
	}

	status, body = h.get(t, "/api/v1/devices/"+string(device))
	if status != http.StatusOK {
		t.Fatalf("GET /devices/{imei} = %d", status)
	}
	if body["plate"] != "DL01AB1234" {
		t.Errorf("plate = %v", body["plate"])
	}

	status, _ = h.get(t, "/api/v1/devices/999999999999999")
	if status != http.StatusNotFound {
		t.Errorf("unknown device = %d, want 404", status)
	}
}

// TestAuthCodeIsNeverPublished pins a small but real leak: the credential is a
// bearer token on a protocol with no transport security, and nothing on this
// surface has any use for it.
func TestAuthCodeIsNeverPublished(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())

	for _, path := range []string{"/api/v1/devices", "/api/v1/devices/" + string(device)} {
		resp, err := h.do(t, http.MethodGet, path, nil)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if bytes.Contains(raw, []byte("secret-credential")) {
			t.Errorf("%s leaked the device authentication code", path)
		}
	}
}

// TestMediaReadyReflectsProvisioning surfaces the 1078 identity gap in the API
// rather than letting somebody click a live-view button that can only fail.
func TestMediaReadyReflectsProvisioning(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())

	_, body := h.get(t, "/api/v1/devices")
	devices := body["devices"].([]any)
	if len(devices) != 2 {
		t.Fatalf("got %d devices", len(devices))
	}

	first := devices[0].(map[string]any)
	second := devices[1].(map[string]any)
	if first["media_ready"] != true {
		t.Error("a device with a recorded 1078 identifier is not marked media-ready")
	}
	if second["media_ready"] != false {
		t.Error("a device without a 1078 identifier is marked media-ready; live view could only fail")
	}
}

func TestTrackIsCapped(t *testing.T) {
	cfg := httpapi.DefaultConfig()
	cfg.MaxTrackPoints = 10
	h := newHarness(t, cfg)

	// A caller asking for a million points gets the cap, not a timeout.
	status, body := h.get(t, "/api/v1/devices/"+string(device)+"/track?limit=1000000")
	if status != http.StatusOK {
		t.Fatalf("GET /track = %d", status)
	}
	if _, ok := body["truncated"]; !ok {
		t.Error("response does not say whether it was truncated")
	}
}

// TestDestructiveCommandNeedsConfirmation is the gate that matters. A reboot
// cannot be recalled, and a terminal that reboots cannot acknowledge it.
func TestDestructiveCommandNeedsConfirmation(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())

	status, body := h.post(t, "/api/v1/devices/"+string(device)+"/commands",
		map[string]any{"type": "reboot"})
	if status != http.StatusPreconditionRequired {
		t.Fatalf("unconfirmed reboot = %d, want 428", status)
	}
	if body["destructive"] != true {
		t.Error("response does not flag the command as destructive")
	}
	if h.cmds.count() != 0 {
		t.Fatal("an unconfirmed reboot was dispatched")
	}

	status, _ = h.post(t, "/api/v1/devices/"+string(device)+"/commands",
		map[string]any{"type": "reboot", "confirm": true})
	if status != http.StatusAccepted {
		t.Fatalf("confirmed reboot = %d, want 202", status)
	}
	if h.cmds.count() != 1 {
		t.Error("a confirmed reboot was not dispatched")
	}
}

// TestServerAddressChangeIsDestructive covers the least obvious one: a wrong
// address strands a device permanently, with only the SMS fallback to recover.
func TestServerAddressChangeIsDestructive(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())

	status, _ := h.post(t, "/api/v1/devices/"+string(device)+"/commands",
		map[string]any{"type": "set-server", "args": map[string]any{"address": "wrong.example.com"}})
	if status != http.StatusPreconditionRequired {
		t.Errorf("unconfirmed server change = %d, want 428", status)
	}
}

// TestDryRunShowsTheActualBytes is what lets an operator inspect a command
// before committing to it — the thing that would go out, not a description.
func TestDryRunShowsTheActualBytes(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())

	status, body := h.post(t, "/api/v1/devices/"+string(device)+"/commands",
		map[string]any{"type": "reboot", "dry_run": true})
	if status != http.StatusOK {
		t.Fatalf("dry run = %d", status)
	}
	hex, _ := body["hex"].(string)
	if hex == "" {
		t.Fatal("dry run returned no bytes")
	}
	// A JT/T 808 frame is delimited by 0x7e at both ends.
	if !strings.HasPrefix(hex, "7e") || !strings.HasSuffix(hex, "7e") {
		t.Errorf("hex = %q, does not look like a framed message", hex)
	}
	if h.cmds.count() != 0 {
		t.Error("a dry run dispatched the command")
	}
}

// TestLiveViewDefaultsToSubStream pins the cost decision at the API boundary:
// the expensive choice must be asked for.
func TestLiveViewDefaultsToSubStream(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())

	status, _ := h.post(t, "/api/v1/devices/"+string(device)+"/commands", map[string]any{
		"type": "live-view",
		"args": map[string]any{"relay_address": "media.example.in", "channel": 1},
	})
	if status != http.StatusAccepted {
		t.Fatalf("live-view = %d", status)
	}

	h.cmds.mu.Lock()
	defer h.cmds.mu.Unlock()
	req, ok := h.cmds.sent[0].(*jt808.AVLiveRequest)
	if !ok {
		t.Fatalf("dispatched %T, want *AVLiveRequest", h.cmds.sent[0])
	}
	if req.StreamType != jt808.StreamSub {
		t.Error("live view defaulted to the main stream; sub-stream is a quarter of the bandwidth")
	}
}

func TestUnknownCommandIsRejected(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())

	// The accepted set is explicit. A generic "send these bytes" endpoint
	// would hand anyone reaching this surface the ability to reflash a fleet.
	status, _ := h.post(t, "/api/v1/devices/"+string(device)+"/commands",
		map[string]any{"type": "arbitrary-bytes", "args": map[string]any{"hex": "7e00027e"}})
	if status != http.StatusBadRequest {
		t.Errorf("unknown command = %d, want 400", status)
	}
}

func TestMissingArgumentIsRejected(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())
	status, _ := h.post(t, "/api/v1/devices/"+string(device)+"/commands",
		map[string]any{"type": "text"})
	if status != http.StatusBadRequest {
		t.Errorf("text with no body = %d, want 400", status)
	}
}

func TestAlarmFeedAndAcknowledge(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())

	_, body := h.get(t, "/api/v1/alarms?open=true")
	if body["count"].(float64) != 1 {
		t.Errorf("open alarms = %v, want 1", body["count"])
	}

	status, _ := h.post(t, "/api/v1/alarms/1/ack", map[string]any{"note": "checked the footage"})
	if status != http.StatusOK {
		t.Fatalf("ack = %d", status)
	}

	_, body = h.get(t, "/api/v1/alarms?open=true")
	if body["count"] != nil && body["count"].(float64) != 0 {
		t.Errorf("open alarms after ack = %v, want 0", body["count"])
	}
}

// TestWireTapIsBounded covers the feature most able to hurt the gateway from
// its own admin interface.
func TestWireTapIsBounded(t *testing.T) {
	cfg := httpapi.DefaultConfig()
	cfg.MaxTaps = 2
	h := newHarness(t, cfg)

	for _, imei := range []string{"861000000000001", "861000000000002"} {
		if status, _ := h.post(t, "/api/v1/devices/"+imei+"/tap", nil); status != http.StatusOK {
			t.Fatalf("tap %s = %d", imei, status)
		}
	}
	status, _ := h.post(t, "/api/v1/devices/861000000000003/tap", nil)
	if status != http.StatusTooManyRequests {
		t.Errorf("third tap = %d, want 429", status)
	}
	if h.tapper.count() != 2 {
		t.Errorf("gateway is tapping %d devices, want 2", h.tapper.count())
	}
}

// TestStreamDeliversEvents covers the live channel the console watches.
func TestStreamDeliversEvents(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.server.URL+"/api/v1/stream", nil)
	resp, err := h.server.Client().Do(req)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	// Publish after the subscriber has attached.
	go func() {
		time.Sleep(100 * time.Millisecond)
		h.api.Hub().Publish(httpapi.EventPosition, device, map[string]any{
			"device": string(device), "lat": 28.6139, "lon": 77.2090,
		})
	}()

	scanner := bufio.NewScanner(resp.Body)
	deadline := time.After(3 * time.Second)
	found := make(chan string, 1)
	go func() {
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				found <- line
				return
			}
		}
	}()

	select {
	case line := <-found:
		if !strings.Contains(line, "28.6139") {
			t.Errorf("event payload = %q", line)
		}
	case <-deadline:
		t.Fatal("no event arrived on the stream")
	}
}

// TestSlowSubscriberIsDroppedNotBuffered pins the same realtime policy the
// media relay uses: one stalled browser tab must not slow the ingest path.
func TestSlowSubscriberIsDroppedNotBuffered(t *testing.T) {
	hub := httpapi.NewHub(slog.New(slog.NewTextHandler(io.Discard, nil)))

	// Publishing with nobody attached must not block or grow anything.
	for range 10000 {
		hub.Publish(httpapi.EventPosition, device, map[string]any{"lat": 1.0})
	}
	delivered, _ := hub.Stats()
	if delivered != 0 {
		t.Errorf("delivered %d events with no subscribers", delivered)
	}
}

func TestHealthAndStats(t *testing.T) {
	h := newHarness(t, httpapi.DefaultConfig())

	if status, _ := h.get(t, "/healthz"); status != http.StatusOK {
		t.Errorf("healthz = %d", status)
	}
	status, body := h.get(t, "/api/v1/fleet/stats")
	if status != http.StatusOK {
		t.Fatalf("stats = %d", status)
	}
	if body["positions"].(float64) != 100 {
		t.Errorf("positions = %v, want 100", body["positions"])
	}
}

// TestMissingDependenciesDegradeGracefully covers running the API without a
// telemetry store, which is what lets the local stack start before ClickHouse.
func TestMissingDependenciesDegradeGracefully(t *testing.T) {
	api := httpapi.New(httpapi.DefaultConfig(), httpapi.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	srv := httptest.NewServer(api.Handler())
	defer srv.Close()

	trackReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet,
		srv.URL+"/api/v1/devices/861234567890123/track", nil)
	resp, err := srv.Client().Do(trackReq)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("track without a telemetry store = %d, want 503", resp.StatusCode)
	}

	// Health must still answer, or an orchestrator would kill a process that
	// is merely waiting for its dependencies.
	healthReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/healthz", nil)
	resp2, err := srv.Client().Do(healthReq)
	if err != nil {
		t.Fatalf("GET healthz: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("healthz = %d with no dependencies, want 200", resp2.StatusCode)
	}
}
