// Package ch writes telemetry to ClickHouse.
//
// There is no repository pattern here. ClickHouse is an append-only analytics
// sink with batch semantics that no generic interface models well, so this
// exposes concrete methods shaped like the queries the platform actually runs.
//
// Volume is what drives every decision below: 864 million rows a day at a
// hundred thousand devices, 315 billion a year. Anything that costs a
// millisecond per row costs fifteen minutes a day.
package ch

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Options configures a Store.
type Options struct {
	// Addrs is the server list.
	Addrs []string
	// Database, Username and Password authenticate.
	Database string
	Username string
	Password string
	// DialTimeout bounds connection setup.
	DialTimeout time.Duration
	// MaxOpenConns bounds concurrency. ClickHouse prefers few large inserts to
	// many small ones, so this is deliberately low.
	MaxOpenConns int
	// Compression halves the wire volume of a batch for a little CPU.
	Compression bool
}

// DefaultOptions returns a local development configuration.
func DefaultOptions(addrs ...string) Options {
	if len(addrs) == 0 {
		addrs = []string{"127.0.0.1:9000"}
	}
	return Options{
		Addrs:        addrs,
		Database:     "jt",
		Username:     "default",
		DialTimeout:  5 * time.Second,
		MaxOpenConns: 8,
		Compression:  true,
	}
}

// Store writes and reads telemetry.
type Store struct {
	conn driver.Conn
	db   string
}

// New connects a Store.
func New(opts Options) (*Store, error) {
	if len(opts.Addrs) == 0 {
		return nil, errors.New("ch: at least one address is required")
	}
	d := DefaultOptions()
	if opts.Database == "" {
		opts.Database = d.Database
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = d.DialTimeout
	}
	if opts.MaxOpenConns <= 0 {
		opts.MaxOpenConns = d.MaxOpenConns
	}

	cfg := &clickhouse.Options{
		Addr: opts.Addrs,
		Auth: clickhouse.Auth{
			Database: opts.Database,
			Username: opts.Username,
			Password: opts.Password,
		},
		DialTimeout:  opts.DialTimeout,
		MaxOpenConns: opts.MaxOpenConns,
	}
	if opts.Compression {
		cfg.Compression = &clickhouse.Compression{Method: clickhouse.CompressionLZ4}
	}

	conn, err := clickhouse.Open(cfg)
	if err != nil {
		return nil, fmt.Errorf("ch: connect: %w", err)
	}
	return &Store{conn: conn, db: opts.Database}, nil
}

// Ping verifies connectivity at startup.
func (s *Store) Ping(ctx context.Context) error { return s.conn.Ping(ctx) }

// Close releases the connection pool.
func (s *Store) Close() error { return s.conn.Close() }

// Schema is the DDL this package expects.
//
// Three choices in it are load-bearing:
//
//   - ORDER BY (device, ingested_at) — every query this platform runs is "one
//     vehicle over a time range", and that ordering makes it a range scan
//     rather than a table scan.
//   - PARTITION BY month — a retention drop is then a partition drop rather
//     than a mutation over billions of rows.
//   - Codecs per column — Delta for monotonic values, DoubleDelta for
//     timestamps, and the coordinates compress far better than a blended
//     figure suggests because a vehicle's positions are highly correlated.
func Schema(database string) []string {
	return []string{
		"CREATE DATABASE IF NOT EXISTS " + database,

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.positions (
	device        LowCardinality(String),
	ingested_at   DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)),
	occurred_at   DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)),
	gateway_id    LowCardinality(String),
	latitude      Float64 CODEC(Gorilla, ZSTD(1)),
	longitude     Float64 CODEC(Gorilla, ZSTD(1)),
	altitude      UInt16  CODEC(Delta, ZSTD(1)),
	speed_kph     Float32 CODEC(Gorilla, ZSTD(1)),
	heading       UInt16  CODEC(Delta, ZSTD(1)),
	alarm         UInt32,
	status        UInt32,
	positioned    UInt8,
	satellites    UInt8,
	signal        UInt8,
	mileage_km    Float64 CODEC(Delta, ZSTD(1))
) ENGINE = MergeTree
PARTITION BY toYYYYMM(ingested_at)
ORDER BY (device, ingested_at)
TTL toDateTime(ingested_at) + INTERVAL 13 MONTH
SETTINGS index_granularity = 8192`, database),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.alarms (
	device       LowCardinality(String),
	ingested_at  DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)),
	occurred_at  DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)),
	alarm_bits   UInt32,
	kinds        Array(LowCardinality(String)),
	latitude     Float64 CODEC(Gorilla, ZSTD(1)),
	longitude    Float64 CODEC(Gorilla, ZSTD(1)),
	speed_kph    Float32
) ENGINE = MergeTree
PARTITION BY toYYYYMM(ingested_at)
ORDER BY (device, ingested_at)
TTL toDateTime(ingested_at) + INTERVAL 25 MONTH`, database),

		// Application logs live here too. Adding Loki would mean a second
		// query language and a second thing to debug at three in the morning,
		// for a workload ClickHouse already handles.
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.logs (
	at         DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)),
	level      LowCardinality(String),
	component  LowCardinality(String),
	message    String,
	fields     Map(LowCardinality(String), String)
) ENGINE = MergeTree
PARTITION BY toYYYYMMDD(at)
ORDER BY (component, at)
TTL toDateTime(at) + INTERVAL 30 DAY`, database),
	}
}

// Migrate applies the schema. It is idempotent.
func (s *Store) Migrate(ctx context.Context) error {
	for _, stmt := range Schema(s.db) {
		if err := s.conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("ch: migrate: %w", err)
		}
	}
	return nil
}

// Position is one telemetry row.
type Position struct {
	Device     jtid.CanonicalID
	IngestedAt time.Time
	OccurredAt time.Time
	GatewayID  string
	Latitude   float64
	Longitude  float64
	Altitude   uint16
	SpeedKPH   float32
	Heading    uint16
	Alarm      uint32
	Status     uint32
	Positioned bool
	Satellites uint8
	Signal     uint8
	MileageKM  float64
}

// Alarm is one alarm row.
type Alarm struct {
	Device     jtid.CanonicalID
	IngestedAt time.Time
	OccurredAt time.Time
	AlarmBits  uint32
	Kinds      []string
	Latitude   float64
	Longitude  float64
	SpeedKPH   float32
}

// WritePositions inserts a batch.
//
// Batching is not an optimisation here, it is the only workable shape:
// ClickHouse creates a part per insert, and one part per position across a
// hundred thousand devices would bury the merge scheduler within minutes.
func (s *Store) WritePositions(ctx context.Context, rows []Position) error {
	if len(rows) == 0 {
		return nil
	}
	batch, err := s.conn.PrepareBatch(ctx, fmt.Sprintf("INSERT INTO %s.positions", s.db))
	if err != nil {
		return fmt.Errorf("ch: prepare positions batch: %w", err)
	}
	for _, r := range rows {
		var positioned uint8
		if r.Positioned {
			positioned = 1
		}
		if err := batch.Append(
			string(r.Device), r.IngestedAt, r.OccurredAt, r.GatewayID,
			r.Latitude, r.Longitude, r.Altitude, r.SpeedKPH, r.Heading,
			r.Alarm, r.Status, positioned, r.Satellites, r.Signal, r.MileageKM,
		); err != nil {
			return fmt.Errorf("ch: append position: %w", err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("ch: send positions batch: %w", err)
	}
	return nil
}

// WriteAlarms inserts a batch of alarms.
func (s *Store) WriteAlarms(ctx context.Context, rows []Alarm) error {
	if len(rows) == 0 {
		return nil
	}
	batch, err := s.conn.PrepareBatch(ctx, fmt.Sprintf("INSERT INTO %s.alarms", s.db))
	if err != nil {
		return fmt.Errorf("ch: prepare alarms batch: %w", err)
	}
	for _, r := range rows {
		if err := batch.Append(
			string(r.Device), r.IngestedAt, r.OccurredAt,
			r.AlarmBits, r.Kinds, r.Latitude, r.Longitude, r.SpeedKPH,
		); err != nil {
			return fmt.Errorf("ch: append alarm: %w", err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("ch: send alarms batch: %w", err)
	}
	return nil
}

// Track returns one device's positions over a window, oldest first.
func (s *Store) Track(ctx context.Context, device jtid.CanonicalID, from, to time.Time, limit int) ([]Position, error) {
	if limit <= 0 {
		limit = 5000
	}
	rows, err := s.conn.Query(ctx, fmt.Sprintf(`
SELECT device, ingested_at, occurred_at, gateway_id,
       latitude, longitude, altitude, speed_kph, heading,
       alarm, status, positioned, satellites, signal, mileage_km
FROM %s.positions
WHERE device = ? AND ingested_at BETWEEN ? AND ?
ORDER BY ingested_at
LIMIT ?`, s.db), string(device), from, to, limit)
	if err != nil {
		return nil, fmt.Errorf("ch: query track: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Position
	for rows.Next() {
		var p Position
		var dev string
		var positioned uint8
		if err := rows.Scan(&dev, &p.IngestedAt, &p.OccurredAt, &p.GatewayID,
			&p.Latitude, &p.Longitude, &p.Altitude, &p.SpeedKPH, &p.Heading,
			&p.Alarm, &p.Status, &positioned, &p.Satellites, &p.Signal, &p.MileageKM); err != nil {
			return nil, fmt.Errorf("ch: scan track: %w", err)
		}
		p.Device = jtid.CanonicalID(dev)
		p.Positioned = positioned == 1
		out = append(out, p)
	}
	return out, rows.Err()
}

// FleetStats is the aggregate a health dashboard needs.
type FleetStats struct {
	Devices      uint64
	Positions    uint64
	Alarms       uint64
	LastIngested time.Time
}

// Stats returns fleet-wide counters over a window.
func (s *Store) Stats(ctx context.Context, since time.Time) (FleetStats, error) {
	var st FleetStats
	row := s.conn.QueryRow(ctx, fmt.Sprintf(`
SELECT uniqExact(device), count(), max(ingested_at)
FROM %s.positions WHERE ingested_at >= ?`, s.db), since)
	if err := row.Scan(&st.Devices, &st.Positions, &st.LastIngested); err != nil {
		return st, fmt.Errorf("ch: query stats: %w", err)
	}

	row = s.conn.QueryRow(ctx, fmt.Sprintf(`
SELECT count() FROM %s.alarms WHERE ingested_at >= ?`, s.db), since)
	if err := row.Scan(&st.Alarms); err != nil {
		return st, fmt.Errorf("ch: query alarm count: %w", err)
	}
	return st, nil
}

// Batcher accumulates rows and flushes them on size or age.
//
// Both triggers are needed. Size alone would leave a quiet fleet's last partial
// batch unwritten indefinitely; age alone would produce tiny parts under load.
type Batcher struct {
	store   *Store
	maxRows int
	maxAge  time.Duration
	onError func(error)

	mu        sync.Mutex
	positions []Position
	alarms    []Alarm
	oldest    time.Time
}

// NewBatcher returns a Batcher. onError may be nil.
func NewBatcher(store *Store, maxRows int, maxAge time.Duration, onError func(error)) *Batcher {
	if maxRows <= 0 {
		maxRows = 10000
	}
	if maxAge <= 0 {
		maxAge = 2 * time.Second
	}
	if onError == nil {
		onError = func(error) {}
	}
	return &Batcher{store: store, maxRows: maxRows, maxAge: maxAge, onError: onError}
}

// AddPosition queues a row, flushing when a threshold is crossed.
func (b *Batcher) AddPosition(ctx context.Context, p Position) {
	b.mu.Lock()
	if len(b.positions) == 0 && len(b.alarms) == 0 {
		b.oldest = time.Now()
	}
	b.positions = append(b.positions, p)
	full := len(b.positions) >= b.maxRows
	b.mu.Unlock()

	if full {
		b.Flush(ctx)
	}
}

// AddAlarm queues an alarm row.
func (b *Batcher) AddAlarm(ctx context.Context, a Alarm) {
	b.mu.Lock()
	if len(b.positions) == 0 && len(b.alarms) == 0 {
		b.oldest = time.Now()
	}
	b.alarms = append(b.alarms, a)
	full := len(b.alarms) >= b.maxRows
	b.mu.Unlock()

	if full {
		b.Flush(ctx)
	}
}

// Due reports whether the oldest queued row has aged past the limit.
func (b *Batcher) Due() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.positions) == 0 && len(b.alarms) == 0 {
		return false
	}
	return time.Since(b.oldest) >= b.maxAge
}

// Pending reports queued row counts.
func (b *Batcher) Pending() (positions, alarms int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.positions), len(b.alarms)
}

// Flush writes whatever is queued.
func (b *Batcher) Flush(ctx context.Context) {
	b.mu.Lock()
	positions, alarms := b.positions, b.alarms
	b.positions, b.alarms = nil, nil
	b.mu.Unlock()

	if err := b.store.WritePositions(ctx, positions); err != nil {
		b.onError(err)
	}
	if err := b.store.WriteAlarms(ctx, alarms); err != nil {
		b.onError(err)
	}
}
