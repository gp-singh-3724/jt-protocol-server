package worker_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/ch"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/kafka"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/pg"
	"github.com/gurpreetsingh/jt-protocol-server/internal/worker"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const device = jtid.CanonicalID("861234567890123")

var epoch = time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)

// fakeTelemetry records batches instead of writing them, and can be made to
// fail so the failure path is exercised.
type fakeTelemetry struct {
	mu        sync.Mutex
	positions []ch.Position
	alarms    []ch.Alarm
	batches   int
	failNext  bool
}

func (f *fakeTelemetry) WritePositions(_ context.Context, rows []ch.Position) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failNext {
		f.failNext = false
		return errors.New("clickhouse unavailable")
	}
	f.positions = append(f.positions, rows...)
	f.batches++
	return nil
}

func (f *fakeTelemetry) WriteAlarms(_ context.Context, rows []ch.Alarm) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.alarms = append(f.alarms, rows...)
	return nil
}

func (f *fakeTelemetry) snapshot() ([]ch.Position, []ch.Alarm, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ch.Position(nil), f.positions...), append([]ch.Alarm(nil), f.alarms...), f.batches
}

type statusWrite struct {
	device jtid.CanonicalID
	online bool
	lat    float64
	lon    float64
}

type fakeState struct {
	mu         sync.Mutex
	statuses   []statusWrite
	alarms     []string
	offline    []jtid.CanonicalID
	attributes []pg.DeviceAttributes
	drivers    []pg.DriverSession
}

func (f *fakeState) UpdateStatus(_ context.Context, d jtid.CanonicalID, online bool,
	_ string, _ time.Time, lat, lon float64, _ float32, _ uint16,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses = append(f.statuses, statusWrite{device: d, online: online, lat: lat, lon: lon})
	return nil
}

func (f *fakeState) SetOffline(_ context.Context, d jtid.CanonicalID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offline = append(f.offline, d)
	return nil
}

func (f *fakeState) RecordAlarm(_ context.Context, _ jtid.CanonicalID, kind string,
	_ uint32, _, _ time.Time, _, _ float64,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.alarms = append(f.alarms, kind)
	return nil
}

func (f *fakeState) RecordAttributes(_ context.Context, a pg.DeviceAttributes) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attributes = append(f.attributes, a)
	return nil
}

func (f *fakeState) RecordDriverSession(_ context.Context, d pg.DriverSession) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drivers = append(f.drivers, d)
	return nil
}

func (f *fakeState) recorded() (attrs []pg.DeviceAttributes, drivers []pg.DriverSession) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pg.DeviceAttributes(nil), f.attributes...),
		append([]pg.DriverSession(nil), f.drivers...)
}

func (f *fakeState) counts() (statuses int, alarms []string, offline int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.statuses), append([]string(nil), f.alarms...), len(f.offline)
}

func newWorker(t *testing.T, cfg worker.Config) (*worker.Worker, *fakeTelemetry, *fakeState) {
	t.Helper()
	tel, state := &fakeTelemetry{}, &fakeState{}
	w, err := worker.New(cfg, worker.Options{
		Telemetry: tel, State: state,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return epoch },
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return w, tel, state
}

func locationEnvelope(kind string, at time.Time, loc *jt808.LocationReport) kafka.Envelope {
	body, _ := json.Marshal(loc)
	return kafka.Envelope{
		Kind: kind, Device: string(device), GatewayID: "gw-test",
		MsgID: uint16(jt808.MsgLocationReport), OccurredAt: at.Add(-2 * time.Second),
		IngestedAt: at, Body: body,
	}
}

func position(alarm uint32) *jt808.LocationReport {
	return &jt808.LocationReport{
		Alarm: alarm, Status: jt808.StatusACCOn | jt808.StatusPositioned,
		LatRaw: 28613900, LonRaw: 77209000, Altitude: 216,
		SpeedDeci: 425, Heading: 271, Time: epoch,
		Extras: []jt808.Extra{
			{ID: jt808.ExtraSatellites, Value: []byte{11}},
			{ID: jt808.ExtraSignalStrength, Value: []byte{24}},
			{ID: jt808.ExtraMileage, Value: []byte{0x00, 0x01, 0x86, 0xa0}},
		},
	}
}

func TestLocationBecomesARow(t *testing.T) {
	w, tel, _ := newWorker(t, worker.Config{BatchRows: 1})
	w.Handle(context.Background(), locationEnvelope("location", epoch, position(0)))

	positions, _, _ := tel.snapshot()
	if len(positions) != 1 {
		t.Fatalf("wrote %d positions, want 1", len(positions))
	}

	p := positions[0]
	if p.Device != device {
		t.Errorf("Device = %q, want %q", p.Device, device)
	}
	if p.Latitude < 28.6 || p.Latitude > 28.7 {
		t.Errorf("Latitude = %v, want ~28.61", p.Latitude)
	}
	if p.SpeedKPH != 42.5 {
		t.Errorf("SpeedKPH = %v, want 42.5", p.SpeedKPH)
	}
	if p.Satellites != 11 || p.Signal != 24 {
		t.Errorf("extensions lost: satellites=%d signal=%d", p.Satellites, p.Signal)
	}
	if p.MileageKM != 10000 {
		t.Errorf("MileageKM = %v, want 10000", p.MileageKM)
	}
	// Both clocks must survive into storage. Ordering uses server time; device
	// time is retained as data.
	if !p.OccurredAt.Before(p.IngestedAt) {
		t.Error("device time and server time were conflated in the row")
	}
}

// TestAlarmsAreDecomposed pins the label set. A collision routinely raises
// several bits at once, and all of them are recorded rather than one being
// picked arbitrarily.
func TestAlarmsAreDecomposed(t *testing.T) {
	w, tel, state := newWorker(t, worker.Config{BatchRows: 1})

	bits := jt808.AlarmCollision | jt808.AlarmEmergency
	w.Handle(context.Background(), locationEnvelope("alarm", epoch, position(bits)))

	_, alarms, _ := tel.snapshot()
	if len(alarms) != 1 {
		t.Fatalf("wrote %d alarm rows, want 1", len(alarms))
	}
	kinds := alarms[0].Kinds
	if len(kinds) != 2 {
		t.Fatalf("decomposed into %v, want two kinds", kinds)
	}

	// The alarm feed is written immediately rather than batched: somebody is
	// waiting to be told about a collision.
	_, fed, _ := state.counts()
	if len(fed) != 1 {
		t.Errorf("alarm feed received %d entries, want 1", len(fed))
	}
}

func TestUnknownAlarmBitsAreKept(t *testing.T) {
	kinds := worker.AlarmKinds(1 << 17) // a bit this build does not name
	if len(kinds) != 1 {
		t.Fatalf("AlarmKinds returned %v", kinds)
	}
	// Reporting the raw value beats dropping it: newer firmware raising an
	// unknown alarm is still raising an alarm.
	if kinds[0] == "" || kinds[0] == "unknown" {
		t.Errorf("unknown bit rendered as %q, want the raw value", kinds[0])
	}
}

func TestSevereAlarmsAreDistinguished(t *testing.T) {
	if !worker.Severe(jt808.AlarmCollision) {
		t.Error("a collision is not severe")
	}
	if !worker.Severe(jt808.AlarmRollover) {
		t.Error("a rollover is not severe")
	}
	if worker.Severe(jt808.AlarmTTSFault) {
		t.Error("a TTS fault is severe; that would page somebody at 3am for a broken speaker")
	}
}

// TestStatusWritesAreThrottled covers the hot row. Every position would
// otherwise be an upsert into one row per device, which at fleet scale is
// thousands of writes a second into a table nobody needs sub-second freshness
// from.
func TestStatusWritesAreThrottled(t *testing.T) {
	w, _, state := newWorker(t, worker.Config{BatchRows: 1000, StatusInterval: 5 * time.Second})
	ctx := context.Background()

	// Ten positions one second apart. Only the first and the one past the
	// interval should reach the status table.
	for i := range 10 {
		at := epoch.Add(time.Duration(i) * time.Second)
		w.Handle(ctx, locationEnvelope("location", at, position(0)))
	}

	writes, _, _ := state.counts()
	if writes > 3 {
		t.Errorf("status written %d times for 10 positions; throttling is not working", writes)
	}
	if writes == 0 {
		t.Error("status never written")
	}
	if w.Stats().StatusThrottled == 0 {
		t.Error("throttled writes were not counted")
	}
}

// TestUnpositionedReportDoesNotMoveTheVehicle covers a subtle correctness
// point: an unpositioned report carries a stale or zero coordinate, and
// drawing it would teleport the vehicle across the map.
func TestUnpositionedReportDoesNotMoveTheVehicle(t *testing.T) {
	w, tel, state := newWorker(t, worker.Config{BatchRows: 1})

	loc := position(0)
	loc.Status = jt808.StatusACCOn // positioned bit deliberately clear
	loc.LatRaw, loc.LonRaw = 0, 0
	w.Handle(context.Background(), locationEnvelope("location", epoch, loc))

	// The row is still stored — an unpositioned report is data.
	positions, _, _ := tel.snapshot()
	if len(positions) != 1 {
		t.Fatalf("wrote %d positions, want 1", len(positions))
	}
	if positions[0].Positioned {
		t.Error("row marked positioned when the status bit was clear")
	}

	// But it must not update the map.
	writes, _, _ := state.counts()
	if writes != 0 {
		t.Errorf("status written %d times for an unpositioned report, want 0", writes)
	}
}

func TestLifecycleUpdatesLiveness(t *testing.T) {
	w, _, state := newWorker(t, worker.Config{BatchRows: 1})
	ctx := context.Background()

	w.Handle(ctx, kafka.Envelope{
		Kind: "online", Device: string(device), GatewayID: "gw-test", IngestedAt: epoch,
	})
	w.Handle(ctx, kafka.Envelope{
		Kind: "offline", Device: string(device), IngestedAt: epoch.Add(time.Minute),
	})

	writes, _, offline := state.counts()
	if writes != 1 {
		t.Errorf("online writes = %d, want 1", writes)
	}
	if offline != 1 {
		t.Errorf("offline writes = %d, want 1", offline)
	}
}

// TestBatchingFlushesOnSizeAndAge covers both triggers. Size alone would leave
// a quiet fleet's last partial batch unwritten; age alone would produce tiny
// parts under load.
func TestBatchingFlushesOnSizeAndAge(t *testing.T) {
	tel, state := &fakeTelemetry{}, &fakeState{}
	now := epoch
	w, err := worker.New(worker.Config{BatchRows: 5, BatchAge: time.Second},
		worker.Options{
			Telemetry: tel, State: state,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Now:    func() time.Time { return now },
		})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	ctx := context.Background()

	for range 5 {
		w.Handle(ctx, locationEnvelope("location", epoch, position(0)))
	}
	if p, _ := w.Pending(); p != 0 {
		t.Errorf("Pending() = %d after reaching the size threshold, want 0", p)
	}

	// Two more rows, below the size threshold.
	w.Handle(ctx, locationEnvelope("location", epoch, position(0)))
	w.Handle(ctx, locationEnvelope("location", epoch, position(0)))
	if p, _ := w.Pending(); p != 2 {
		t.Fatalf("Pending() = %d, want 2", p)
	}
	if w.Due() {
		t.Error("Due() true before the age threshold")
	}

	now = now.Add(2 * time.Second)
	if !w.Due() {
		t.Error("Due() false after the age threshold; a quiet fleet would never flush")
	}
	w.Flush(ctx)
	if p, _ := w.Pending(); p != 0 {
		t.Errorf("Pending() = %d after flush, want 0", p)
	}
}

// TestUndecodableEventIsDeadLettered pins the choice not to retry. Retrying
// something that cannot be decoded blocks the partition behind it forever.
func TestUndecodableEventIsDeadLettered(t *testing.T) {
	w, tel, _ := newWorker(t, worker.Config{BatchRows: 1})

	w.Handle(context.Background(), kafka.Envelope{
		Kind: "location", Device: string(device),
		MsgID: uint16(jt808.MsgLocationReport), IngestedAt: epoch,
		Body: json.RawMessage(`{"this":"is not a location report`),
	})

	positions, _, _ := tel.snapshot()
	if len(positions) != 0 {
		t.Errorf("wrote %d positions for an undecodable event", len(positions))
	}
	if w.Stats().Undecodable != 1 {
		t.Errorf("Undecodable = %d, want 1", w.Stats().Undecodable)
	}
	if len(w.DeadLetters()) != 1 {
		t.Errorf("dead letters = %d, want 1", len(w.DeadLetters()))
	}
}

func TestEventWithoutDeviceIsDeadLettered(t *testing.T) {
	w, _, _ := newWorker(t, worker.Config{BatchRows: 1})
	w.Handle(context.Background(), kafka.Envelope{Kind: "location", IngestedAt: epoch})

	if len(w.DeadLetters()) != 1 {
		t.Error("an event with no device was not dead-lettered")
	}
}

// TestDeadLetterQueueIsBounded covers invariant 6. A queue that grew without
// bound would take the worker down over events it already could not process.
func TestDeadLetterQueueIsBounded(t *testing.T) {
	w, _, _ := newWorker(t, worker.Config{BatchRows: 1, DLQDepth: 10})

	for range 50 {
		w.Handle(context.Background(), kafka.Envelope{Kind: "location", IngestedAt: epoch})
	}
	if got := len(w.DeadLetters()); got > 10 {
		t.Errorf("dead letters = %d, beyond the configured depth of 10", got)
	}
	if w.Stats().DeadLettered != 50 {
		t.Errorf("DeadLettered = %d, want every occurrence counted", w.Stats().DeadLettered)
	}
}

// TestWriteFailureDoesNotRetainRows pins the behaviour that keeps a storage
// outage from becoming a worker outage: a failed batch is reported and dropped
// rather than held and retried, which would grow memory without bound.
func TestWriteFailureDoesNotRetainRows(t *testing.T) {
	w, tel, _ := newWorker(t, worker.Config{BatchRows: 2})

	tel.mu.Lock()
	tel.failNext = true
	tel.mu.Unlock()

	ctx := context.Background()
	w.Handle(ctx, locationEnvelope("location", epoch, position(0)))
	w.Handle(ctx, locationEnvelope("location", epoch, position(0)))

	if p, _ := w.Pending(); p != 0 {
		t.Errorf("Pending() = %d after a failed write, want 0 — rows must not accumulate", p)
	}
	if w.Stats().WriteFailures == 0 {
		t.Error("the failure was not counted")
	}

	// And the next batch still gets through.
	w.Handle(ctx, locationEnvelope("location", epoch, position(0)))
	w.Handle(ctx, locationEnvelope("location", epoch, position(0)))
	positions, _, _ := tel.snapshot()
	if len(positions) != 2 {
		t.Errorf("wrote %d positions after recovery, want 2", len(positions))
	}
}

// TestPruneBoundsThrottlingState covers invariant 6 for the per-device map.
func TestPruneBoundsThrottlingState(t *testing.T) {
	tel, state := &fakeTelemetry{}, &fakeState{}
	now := epoch
	w, err := worker.New(worker.Config{BatchRows: 1000, StatusInterval: time.Second},
		worker.Options{
			Telemetry: tel, State: state,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Now:    func() time.Time { return now },
		})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	ctx := context.Background()
	for i := range 5 {
		env := locationEnvelope("location", epoch, position(0))
		env.Device = string(device) + string(rune('0'+i))
		w.Handle(ctx, env)
	}
	if w.TrackedDevices() != 5 {
		t.Fatalf("TrackedDevices() = %d, want 5", w.TrackedDevices())
	}

	now = now.Add(2 * time.Hour)
	if n := w.PruneStatus(time.Hour); n != 5 {
		t.Errorf("PruneStatus removed %d, want 5", n)
	}
	if w.TrackedDevices() != 0 {
		t.Errorf("TrackedDevices() = %d after pruning, want 0", w.TrackedDevices())
	}
}

func TestUnknownEventKindIsIgnored(t *testing.T) {
	w, tel, _ := newWorker(t, worker.Config{BatchRows: 1})

	// Adding a producer must not require every consumer to be redeployed
	// first, so an unrecognised kind is skipped rather than dead-lettered.
	w.Handle(context.Background(), kafka.Envelope{
		Kind: "some-future-event", Device: string(device), IngestedAt: epoch,
	})

	positions, _, _ := tel.snapshot()
	if len(positions) != 0 {
		t.Error("an unrecognised kind produced a row")
	}
	if len(w.DeadLetters()) != 0 {
		t.Error("an unrecognised kind was dead-lettered; that would break forward compatibility")
	}
}
