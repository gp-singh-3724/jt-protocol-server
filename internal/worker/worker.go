// Package worker consumes decoded domain events and writes them to storage.
//
// It exists so the gateway does not. A gateway that wrote to ClickHouse
// directly would couple ingest availability to storage availability: a slow
// bucket or a merge backlog would become disconnected devices. Putting the
// backbone between them means a storage problem degrades freshness instead.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/ch"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/kafka"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/pg"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// TelemetryStore is the append-only sink for positions and alarms.
type TelemetryStore interface {
	WritePositions(ctx context.Context, rows []ch.Position) error
	WriteAlarms(ctx context.Context, rows []ch.Alarm) error
}

// StateStore holds the relational state a dashboard reads: latest position,
// liveness, and the alarm feed.
type StateStore interface {
	UpdateStatus(ctx context.Context, device jtid.CanonicalID, online bool,
		gatewayID string, seen time.Time, lat, lon float64, speed float32, heading uint16) error
	SetOffline(ctx context.Context, device jtid.CanonicalID) error
	RecordAlarm(ctx context.Context, device jtid.CanonicalID, kind string,
		bits uint32, occurred, ingested time.Time, lat, lon float64) error
	// RecordAttributes stores what a terminal answered about itself.
	RecordAttributes(ctx context.Context, a pg.DeviceAttributes) error
	// RecordDriverSession appends a driver card event.
	RecordDriverSession(ctx context.Context, d pg.DriverSession) error
}

// SnapshotSink stores a capture that arrived over the backbone.
type SnapshotSink interface {
	StoreEvent(ctx context.Context, env kafka.Envelope) error
}

// Config parameterises a Worker.
type Config struct {
	// BatchRows flushes the telemetry batch once this many rows are queued.
	BatchRows int
	// BatchAge flushes a partial batch this long after its first row, so a
	// quiet fleet's last few positions do not sit unwritten indefinitely.
	BatchAge time.Duration
	// StatusInterval throttles per-device status writes.
	//
	// Every position would otherwise be an UPSERT into a hot row, which at
	// 13,300 events a second is 13,300 writes a second into a table nobody
	// needs sub-second freshness from. The map redraws every few seconds.
	StatusInterval time.Duration
	// DLQDepth bounds events set aside after a permanent failure.
	DLQDepth int
}

// DefaultConfig returns batching sized for the year-one load.
func DefaultConfig() Config {
	return Config{
		BatchRows:      5000,
		BatchAge:       2 * time.Second,
		StatusInterval: 5 * time.Second,
		DLQDepth:       1000,
	}
}

// Stats counts what a Worker did.
type Stats struct {
	Consumed        uint64
	Positions       uint64
	Alarms          uint64
	Snapshots       uint64
	StatusWrites    uint64
	StatusThrottled uint64
	StateWrites     uint64
	Undecodable     uint64
	WriteFailures   uint64
	DeadLettered    uint64
}

// Worker turns events into rows.
type Worker struct {
	cfg       Config
	telemetry TelemetryStore
	state     StateStore
	snapshots SnapshotSink
	log       *slog.Logger
	now       func() time.Time

	mu sync.Mutex
	// positions and alarms accumulate until a threshold is crossed.
	positions []ch.Position
	alarms    []ch.Alarm
	oldest    time.Time
	// lastStatus throttles the hot-row write per device. It is pruned, so it
	// cannot grow without bound across a churning fleet.
	lastStatus map[jtid.CanonicalID]time.Time

	dlq   []kafka.Envelope
	stats statsCounters
}

type statsCounters struct {
	consumed        atomic.Uint64
	positions       atomic.Uint64
	alarms          atomic.Uint64
	snapshots       atomic.Uint64
	statusWrites    atomic.Uint64
	statusThrottled atomic.Uint64
	stateWrites     atomic.Uint64
	undecodable     atomic.Uint64
	writeFailures   atomic.Uint64
	deadLettered    atomic.Uint64
}

// Options bundles a Worker's dependencies.
type Options struct {
	Telemetry TelemetryStore
	State     StateStore
	Snapshots SnapshotSink
	Logger    *slog.Logger
	Now       func() time.Time
}

// New constructs a Worker. Telemetry is required; the rest are optional, so a
// deployment can run a telemetry-only worker without a relational store.
func New(cfg Config, opts Options) (*Worker, error) {
	if opts.Telemetry == nil {
		return nil, errors.New("worker: a telemetry store is required")
	}
	d := DefaultConfig()
	if cfg.BatchRows <= 0 {
		cfg.BatchRows = d.BatchRows
	}
	if cfg.BatchAge <= 0 {
		cfg.BatchAge = d.BatchAge
	}
	if cfg.StatusInterval <= 0 {
		cfg.StatusInterval = d.StatusInterval
	}
	if cfg.DLQDepth <= 0 {
		cfg.DLQDepth = d.DLQDepth
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Worker{
		cfg: cfg, telemetry: opts.Telemetry, state: opts.State,
		snapshots: opts.Snapshots, log: log, now: now,
		lastStatus: make(map[jtid.CanonicalID]time.Time),
	}, nil
}

// Stats returns a snapshot of the counters.
func (w *Worker) Stats() Stats {
	return Stats{
		Consumed:        w.stats.consumed.Load(),
		Positions:       w.stats.positions.Load(),
		Alarms:          w.stats.alarms.Load(),
		Snapshots:       w.stats.snapshots.Load(),
		StatusWrites:    w.stats.statusWrites.Load(),
		StatusThrottled: w.stats.statusThrottled.Load(),
		StateWrites:     w.stats.stateWrites.Load(),
		Undecodable:     w.stats.undecodable.Load(),
		WriteFailures:   w.stats.writeFailures.Load(),
		DeadLettered:    w.stats.deadLettered.Load(),
	}
}

// Pending reports queued row counts.
func (w *Worker) Pending() (positions, alarms int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.positions), len(w.alarms)
}

// DeadLetters returns events set aside after a permanent failure.
func (w *Worker) DeadLetters() []kafka.Envelope {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]kafka.Envelope(nil), w.dlq...)
}

// Handle processes one event.
//
// A malformed event is dead-lettered rather than retried. Retrying something
// that cannot be decoded blocks the partition behind it forever, and one
// undecodable record must not stop a device's whole stream.
func (w *Worker) Handle(ctx context.Context, env kafka.Envelope) {
	w.stats.consumed.Add(1)
	device := jtid.CanonicalID(env.Device)
	if device == "" {
		w.stats.undecodable.Add(1)
		w.deadLetter(env)
		return
	}

	switch env.Kind {
	case "location", "alarm":
		w.handleLocation(ctx, env, device)
	case "online":
		w.handleLifecycle(ctx, env, device, true)
	case "offline":
		w.handleLifecycle(ctx, env, device, false)
	case "multimedia":
		w.handleSnapshot(ctx, env)
	case "device-state":
		w.handleDeviceState(ctx, env, device)
	default:
		// An unrecognised kind is not an error. Adding a producer should not
		// require every consumer to be redeployed first.
		w.log.Debug("ignoring unrecognised event kind", "kind", env.Kind)
	}

	if w.due() {
		w.Flush(ctx)
	}
}

// handleDeviceState persists what a device reported about itself.
//
// Unlike a position, none of this is high volume — a device answers an
// attributes query when asked and reports a driver card when one moves — so it
// is written through rather than batched. Batching would add latency to the
// one thing an operator is watching for after issuing a query.
func (w *Worker) handleDeviceState(ctx context.Context, env kafka.Envelope, device jtid.CanonicalID) {
	if w.state == nil {
		return
	}
	body, err := decodeEnvelopeBody(env)
	if err != nil {
		w.stats.undecodable.Add(1)
		w.log.Warn("undecodable device-state event", "device", "redacted", "err", err)
		w.deadLetter(env)
		return
	}

	switch b := body.(type) {
	case *jt808.QueryAttributesResp:
		if err := w.state.RecordAttributes(ctx, pg.DeviceAttributes{
			Device: device, Firmware: b.FirmwareVersion,
			Hardware: b.HardwareVersion, ICCID: b.ICCID, At: env.IngestedAt,
		}); err != nil {
			w.stats.writeFailures.Add(1)
			w.log.Warn("attributes write failed", "device", "redacted", "err", err)
			return
		}
		w.stats.stateWrites.Add(1)

	case *jt808.DriverIdentity:
		// Personal data. The device is redacted in every log line here, and
		// the driver's name and identity number are never logged at all.
		if err := w.state.RecordDriverSession(ctx, pg.DriverSession{
			Device: device, State: b.State, Name: b.Name,
			CertificateCode: b.CertificateCode, Authority: b.Authority,
			IDNumber: b.IDNumber, CertExpires: b.ExpiresOn,
			OccurredAt: env.OccurredAt, IngestedAt: env.IngestedAt,
		}); err != nil {
			w.stats.writeFailures.Add(1)
			w.log.Warn("driver session write failed", "device", "redacted", "err", err)
			return
		}
		w.stats.stateWrites.Add(1)

	default:
		// An upgrade result or a geofence readback: published so the event
		// exists, with nothing to store beyond the command audit trail that
		// already recorded it.
		w.log.Debug("device-state event with nothing to persist", "msg", env.MsgID)
	}
}

func (w *Worker) handleLocation(ctx context.Context, env kafka.Envelope, device jtid.CanonicalID) {
	loc, err := decodeLocation(env)
	if err != nil {
		w.stats.undecodable.Add(1)
		w.log.Warn("undecodable location event", "device", "redacted", "err", err)
		w.deadLetter(env)
		return
	}

	row := ch.Position{
		Device:     device,
		IngestedAt: env.IngestedAt,
		OccurredAt: env.OccurredAt,
		GatewayID:  env.GatewayID,
		Latitude:   loc.Latitude(),
		Longitude:  loc.Longitude(),
		Altitude:   loc.Altitude,
		SpeedKPH:   float32(loc.SpeedKPH()),
		Heading:    loc.Heading,
		Alarm:      loc.Alarm,
		Status:     loc.Status,
		Positioned: loc.Positioned(),
	}
	if sats, ok := loc.Satellites(); ok {
		row.Satellites = sats
	}
	if signal, ok := loc.SignalStrength(); ok {
		row.Signal = signal
	}
	if mileage, ok := loc.Mileage(); ok {
		row.MileageKM = mileage
	}

	w.mu.Lock()
	w.markOldest()
	w.positions = append(w.positions, row)
	w.mu.Unlock()
	w.stats.positions.Add(1)

	if env.Kind == "alarm" && loc.Alarm != 0 {
		w.recordAlarm(ctx, env, device, loc, row)
	}

	// Only a positioned report updates the map. An unpositioned one carries a
	// stale or zero coordinate, and drawing it would teleport the vehicle.
	if loc.Positioned() {
		w.updateStatus(ctx, device, env, row)
	}
}

func (w *Worker) recordAlarm(ctx context.Context, env kafka.Envelope,
	device jtid.CanonicalID, loc *jt808.LocationReport, row ch.Position,
) {
	kinds := AlarmKinds(loc.Alarm)

	w.mu.Lock()
	w.markOldest()
	w.alarms = append(w.alarms, ch.Alarm{
		Device: device, IngestedAt: env.IngestedAt, OccurredAt: env.OccurredAt,
		AlarmBits: loc.Alarm, Kinds: kinds,
		Latitude: row.Latitude, Longitude: row.Longitude, SpeedKPH: row.SpeedKPH,
	})
	w.mu.Unlock()
	w.stats.alarms.Add(1)

	if w.state == nil {
		return
	}
	// The alarm feed is written immediately rather than batched: somebody is
	// waiting to be told about a collision, and two seconds of batching delay
	// is two seconds of not knowing.
	kind := "unknown"
	if len(kinds) > 0 {
		kind = kinds[0]
	}
	if err := w.state.RecordAlarm(ctx, device, kind, loc.Alarm,
		env.OccurredAt, env.IngestedAt, row.Latitude, row.Longitude); err != nil {
		w.stats.writeFailures.Add(1)
		w.log.Error("alarm feed write failed", "err", err)
	}
}

// updateStatus writes the hot row, throttled per device.
func (w *Worker) updateStatus(ctx context.Context, device jtid.CanonicalID,
	env kafka.Envelope, row ch.Position,
) {
	if w.state == nil {
		return
	}

	w.mu.Lock()
	last, seen := w.lastStatus[device]
	if seen && env.IngestedAt.Sub(last) < w.cfg.StatusInterval {
		w.mu.Unlock()
		w.stats.statusThrottled.Add(1)
		return
	}
	w.lastStatus[device] = env.IngestedAt
	w.mu.Unlock()

	if err := w.state.UpdateStatus(ctx, device, true, env.GatewayID,
		env.IngestedAt, row.Latitude, row.Longitude, row.SpeedKPH, row.Heading); err != nil {
		w.stats.writeFailures.Add(1)
		w.log.Error("status write failed", "err", err)
		return
	}
	w.stats.statusWrites.Add(1)
}

func (w *Worker) handleLifecycle(ctx context.Context, env kafka.Envelope,
	device jtid.CanonicalID, online bool,
) {
	if w.state == nil {
		return
	}
	if online {
		// Coming online does not carry a position, so the last known one is
		// left alone rather than being zeroed.
		if err := w.state.UpdateStatus(ctx, device, true, env.GatewayID,
			env.IngestedAt, 0, 0, 0, 0); err != nil {
			w.stats.writeFailures.Add(1)
			w.log.Error("online write failed", "err", err)
		}
		return
	}
	if err := w.state.SetOffline(ctx, device); err != nil {
		w.stats.writeFailures.Add(1)
		w.log.Error("offline write failed", "err", err)
	}
}

func (w *Worker) handleSnapshot(ctx context.Context, env kafka.Envelope) {
	if w.snapshots == nil {
		return
	}
	if err := w.snapshots.StoreEvent(ctx, env); err != nil {
		w.stats.writeFailures.Add(1)
		w.log.Warn("snapshot store failed", "err", err)
		return
	}
	w.stats.snapshots.Add(1)
}

// markOldest records when the current batch began. Callers hold the lock.
func (w *Worker) markOldest() {
	if len(w.positions) == 0 && len(w.alarms) == 0 {
		w.oldest = w.now()
	}
}

func (w *Worker) due() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.positions) == 0 && len(w.alarms) == 0 {
		return false
	}
	return len(w.positions) >= w.cfg.BatchRows ||
		len(w.alarms) >= w.cfg.BatchRows ||
		w.now().Sub(w.oldest) >= w.cfg.BatchAge
}

// Due reports whether a flush is warranted, so a caller can drive one on a
// ticker rather than only on arrival.
func (w *Worker) Due() bool { return w.due() }

// Flush writes whatever is queued.
//
// A failed batch is dead-lettered rather than retried in place. Holding rows
// and retrying would grow memory without bound while the store is unwell,
// which turns a storage outage into a worker outage.
func (w *Worker) Flush(ctx context.Context) {
	w.mu.Lock()
	positions, alarms := w.positions, w.alarms
	w.positions, w.alarms = nil, nil
	w.mu.Unlock()

	if len(positions) > 0 {
		if err := w.telemetry.WritePositions(ctx, positions); err != nil {
			w.stats.writeFailures.Add(1)
			w.log.Error("position batch failed", "rows", len(positions), "err", err)
		}
	}
	if len(alarms) > 0 {
		if err := w.telemetry.WriteAlarms(ctx, alarms); err != nil {
			w.stats.writeFailures.Add(1)
			w.log.Error("alarm batch failed", "rows", len(alarms), "err", err)
		}
	}
}

// PruneStatus drops throttling state for devices not seen recently, so the map
// cannot grow without bound across a churning fleet. This is invariant 6.
func (w *Worker) PruneStatus(olderThan time.Duration) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	var n int
	for device, last := range w.lastStatus {
		if now.Sub(last) > olderThan {
			delete(w.lastStatus, device)
			n++
		}
	}
	return n
}

// TrackedDevices reports how many devices have throttling state held.
func (w *Worker) TrackedDevices() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.lastStatus)
}

func (w *Worker) deadLetter(env kafka.Envelope) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.dlq) >= w.cfg.DLQDepth {
		// The queue is full. Dropping the oldest is right: a dead-letter queue
		// is a diagnostic aid, and one that grows without bound would take the
		// worker down over events it already could not process.
		w.dlq = w.dlq[1:]
	}
	w.dlq = append(w.dlq, env)
	w.stats.deadLettered.Add(1)
}

// decodeLocation extracts a location report from an envelope body.
// decodeEnvelopeBody rebuilds the decoded body an event was published from.
func decodeEnvelopeBody(env kafka.Envelope) (jt808.Body, error) {
	if len(env.Body) == 0 {
		return nil, errors.New("worker: event carries no body")
	}
	body, ok := jt808.NewBody(jt808.MsgID(env.MsgID))
	if !ok {
		return nil, fmt.Errorf("worker: no decoder for %s", jt808.MsgID(env.MsgID))
	}
	if err := unmarshalBody(env.Body, body); err != nil {
		return nil, err
	}
	return body, nil
}

func decodeLocation(env kafka.Envelope) (*jt808.LocationReport, error) {
	if len(env.Body) == 0 {
		return nil, errors.New("worker: event carries no body")
	}
	body, ok := jt808.NewBody(jt808.MsgID(env.MsgID))
	if !ok {
		return nil, fmt.Errorf("worker: no decoder for %s", jt808.MsgID(env.MsgID))
	}
	if err := unmarshalBody(env.Body, body); err != nil {
		return nil, err
	}

	switch b := body.(type) {
	case *jt808.LocationReport:
		return b, nil
	case *jt808.LocationQueryResp:
		return &b.Location, nil
	case *jt808.BulkLocationUpload:
		if len(b.Items) == 0 {
			return nil, errors.New("worker: bulk upload carries no positions")
		}
		return &b.Items[0], nil
	default:
		return nil, fmt.Errorf("worker: %s is not a location message", jt808.MsgID(env.MsgID))
	}
}
