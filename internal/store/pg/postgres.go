// Package pg holds the relational state of record: devices, fleets, users,
// alarms and the command audit trail.
//
// Anything transactional and low-volume lives here; anything append-only and
// high-volume lives in ClickHouse. The split is by access pattern rather than
// by taste — 864 million position rows a day is not a workload Postgres should
// be asked to carry, and a command audit trail is not one ClickHouse serves
// well.
package pg

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// ErrNotFound means no row matched.
var ErrNotFound = errors.New("pg: not found")

// Store is a Postgres-backed relational store.
type Store struct {
	pool *pgxpool.Pool
}

// New connects a Store from a libpq-style URL.
func New(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("pg: parse dsn: %w", err)
	}
	// The gateway touches this on registration and authentication only, so a
	// modest pool is right; the API is the heavier reader.
	cfg.MaxConns = 16
	cfg.MinConns = 2
	cfg.MaxConnIdleTime = 5 * time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("pg: connect: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Ping verifies connectivity at startup.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Close releases the pool.
func (s *Store) Close() { s.pool.Close() }

// Schema is the DDL this package expects. It is idempotent.
const Schema = `
CREATE TABLE IF NOT EXISTS tenants (
	id          TEXT PRIMARY KEY,
	name        TEXT NOT NULL,
	created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
	-- Snapshot ingest is opt-in per tenant. A tenant that has not asked for it
	-- gets no allowance, so the feature cannot cost anything by accident.
	snapshot_images_per_hour  INTEGER NOT NULL DEFAULT 0,
	snapshot_min_interval_sec INTEGER NOT NULL DEFAULT 60,
	snapshot_max_image_bytes  INTEGER NOT NULL DEFAULT 2097152
);

CREATE TABLE IF NOT EXISTS devices (
	imei        TEXT PRIMARY KEY,
	tenant_id   TEXT NOT NULL REFERENCES tenants(id),
	wire_id     TEXT NOT NULL,
	-- The JT/T 1078 identifier is recorded rather than derived: it holds twelve
	-- digits, an IMEI is fifteen, and what a terminal puts there is
	-- vendor-dependent. See docs/02-protocol/jt1078/device-identity.md.
	sim_1078    TEXT,
	variant     TEXT NOT NULL DEFAULT 'front',
	profile     TEXT NOT NULL DEFAULT 'default',
	plate       TEXT,
	msisdn      TEXT,
	auth_code   TEXT,
	firmware    TEXT,
	disabled    BOOLEAN NOT NULL DEFAULT false,
	created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
	updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS devices_wire_id_idx ON devices(wire_id);
CREATE INDEX IF NOT EXISTS devices_tenant_idx ON devices(tenant_id);

-- Added after the devices table existed, so as columns rather than in it. The
-- ICCID and the version strings arrive from 0x0107, which is the only way to
-- ask a terminal what it is; the requirement documents ask for exactly this.
ALTER TABLE devices ADD COLUMN IF NOT EXISTS iccid TEXT;
ALTER TABLE devices ADD COLUMN IF NOT EXISTS hardware TEXT;
ALTER TABLE devices ADD COLUMN IF NOT EXISTS attributes_at TIMESTAMPTZ;

-- Who was driving, from 0x0702. A fatigue alarm attached to a vehicle rather
-- than to a person is most of the way to useless, and this is the join.
--
-- Every column below except the device and the timestamps is personal data
-- under the DPDP Act. It is never logged, never a metric label, and this table
-- is the only place it lands.
CREATE TABLE IF NOT EXISTS driver_sessions (
	id            BIGSERIAL PRIMARY KEY,
	device        TEXT NOT NULL,
	-- 1 = card inserted (on duty), 2 = card removed (off duty).
	state         SMALLINT NOT NULL,
	driver_name   TEXT,
	cert_code     TEXT,
	authority     TEXT,
	id_number     TEXT,
	cert_expires  DATE,
	occurred_at   TIMESTAMPTZ NOT NULL,
	ingested_at   TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS driver_sessions_device_idx
	ON driver_sessions(device, occurred_at DESC);
-- Partial, because most devices have no recorded media identifier until the
-- vendor question is settled, and a unique index over many NULLs is wasteful.
CREATE UNIQUE INDEX IF NOT EXISTS devices_sim1078_idx ON devices(sim_1078) WHERE sim_1078 IS NOT NULL;

CREATE TABLE IF NOT EXISTS commands (
	id            TEXT PRIMARY KEY,
	device        TEXT NOT NULL,
	msg_id        INTEGER NOT NULL,
	source        TEXT NOT NULL,
	state         TEXT NOT NULL,
	result        SMALLINT NOT NULL DEFAULT 0,
	gateway_id    TEXT,
	serial        INTEGER,
	epoch         BIGINT,
	destructive   BOOLEAN NOT NULL DEFAULT false,
	issued_at     TIMESTAMPTZ NOT NULL,
	sent_at       TIMESTAMPTZ,
	completed_at  TIMESTAMPTZ,
	error         TEXT
);

CREATE INDEX IF NOT EXISTS commands_device_idx ON commands(device, issued_at DESC);
CREATE INDEX IF NOT EXISTS commands_state_idx ON commands(state) WHERE state IN ('pending','sent');

CREATE TABLE IF NOT EXISTS alarm_events (
	id           BIGSERIAL PRIMARY KEY,
	device       TEXT NOT NULL,
	kind         TEXT NOT NULL,
	alarm_bits   BIGINT NOT NULL,
	occurred_at  TIMESTAMPTZ,
	ingested_at  TIMESTAMPTZ NOT NULL,
	latitude     DOUBLE PRECISION,
	longitude    DOUBLE PRECISION,
	acknowledged BOOLEAN NOT NULL DEFAULT false,
	acknowledged_by TEXT,
	note         TEXT
);

CREATE INDEX IF NOT EXISTS alarm_events_device_idx ON alarm_events(device, ingested_at DESC);
CREATE INDEX IF NOT EXISTS alarm_events_open_idx ON alarm_events(ingested_at DESC) WHERE NOT acknowledged;

CREATE TABLE IF NOT EXISTS device_status (
	device       TEXT PRIMARY KEY,
	online       BOOLEAN NOT NULL DEFAULT false,
	gateway_id   TEXT,
	last_seen    TIMESTAMPTZ,
	last_lat     DOUBLE PRECISION,
	last_lon     DOUBLE PRECISION,
	last_speed   REAL,
	last_heading INTEGER,
	updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
`

// DefaultTenant is the tenant a device is provisioned into when none is named.
//
// It exists because devices carry a foreign key to tenants and nothing else
// creates one: without a seeded tenant a fresh database accepts no devices at
// all, and the platform is unusable until somebody writes SQL by hand. The
// seed makes a single-tenant deployment — which is every deployment until it
// is not — work out of the box.
const DefaultTenant = "default"

// Migrate applies the schema and seeds the default tenant.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, Schema); err != nil {
		return fmt.Errorf("pg: migrate: %w", err)
	}
	// Idempotent, and deliberately does not overwrite: an operator who has
	// edited the default tenant's snapshot allowance must not have it reset by
	// the next deploy.
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO tenants (id, name) VALUES ($1, $2)
		ON CONFLICT (id) DO NOTHING`, DefaultTenant, "Default"); err != nil {
		return fmt.Errorf("pg: seed default tenant: %w", err)
	}
	return nil
}

// Tenant is an account devices belong to.
type Tenant struct {
	ID   string
	Name string
	// SnapshotImagesPerHour is the hourly ceiling for uploaded stills. Zero
	// means the feature is off, so it cannot cost anything by accident.
	SnapshotImagesPerHour  int
	SnapshotMinIntervalSec int
	SnapshotMaxImageBytes  int
}

// UpsertTenant creates or updates a tenant.
func (s *Store) UpsertTenant(ctx context.Context, t Tenant) error {
	if t.ID == "" {
		return errors.New("pg: a tenant needs an identifier")
	}
	if t.Name == "" {
		t.Name = t.ID
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO tenants (id, name, snapshot_images_per_hour,
		                     snapshot_min_interval_sec, snapshot_max_image_bytes)
		VALUES ($1,$2,$3,COALESCE(NULLIF($4,0),60),COALESCE(NULLIF($5,0),2097152))
		ON CONFLICT (id) DO UPDATE SET
			name                      = EXCLUDED.name,
			snapshot_images_per_hour  = EXCLUDED.snapshot_images_per_hour,
			snapshot_min_interval_sec = EXCLUDED.snapshot_min_interval_sec,
			snapshot_max_image_bytes  = EXCLUDED.snapshot_max_image_bytes`,
		t.ID, t.Name, t.SnapshotImagesPerHour,
		t.SnapshotMinIntervalSec, t.SnapshotMaxImageBytes)
	if err != nil {
		return fmt.Errorf("pg: upsert tenant %s: %w", t.ID, err)
	}
	return nil
}

// Tenants lists every tenant.
func (s *Store) Tenants(ctx context.Context) ([]Tenant, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, snapshot_images_per_hour,
		       snapshot_min_interval_sec, snapshot_max_image_bytes
		FROM tenants ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("pg: list tenants: %w", err)
	}
	defer rows.Close()

	var out []Tenant
	for rows.Next() {
		var t Tenant
		if err := rows.Scan(&t.ID, &t.Name, &t.SnapshotImagesPerHour,
			&t.SnapshotMinIntervalSec, &t.SnapshotMaxImageBytes); err != nil {
			return nil, fmt.Errorf("pg: scan tenant: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Device is a provisioned terminal.
type Device struct {
	IMEI     jtid.IMEI
	TenantID string
	WireID   jtid.DeviceID808
	SIM1078  jtid.SIM1078
	Variant  string
	Profile  string
	Plate    string
	MSISDN   string
	AuthCode string
	Firmware string
	Hardware string
	ICCID    string
	Disabled bool
}

// UpsertDevice provisions or updates a device.
func (s *Store) UpsertDevice(ctx context.Context, d Device) error {
	// An unnamed tenant means the single-tenant case, which is every
	// deployment until it is not. Leaving it empty would fail the foreign key
	// with a message about a constraint rather than about provisioning.
	if d.TenantID == "" {
		d.TenantID = DefaultTenant
	}
	_, err := s.pool.Exec(ctx, `
INSERT INTO devices (imei, tenant_id, wire_id, sim_1078, variant, profile, plate, msisdn, firmware, disabled)
VALUES ($1,$2,$3,NULLIF($4,''),$5,$6,NULLIF($7,''),NULLIF($8,''),NULLIF($9,''),$10)
ON CONFLICT (imei) DO UPDATE SET
	tenant_id = EXCLUDED.tenant_id,
	wire_id   = EXCLUDED.wire_id,
	sim_1078  = EXCLUDED.sim_1078,
	variant   = EXCLUDED.variant,
	profile   = EXCLUDED.profile,
	plate     = EXCLUDED.plate,
	msisdn    = EXCLUDED.msisdn,
	firmware  = EXCLUDED.firmware,
	disabled  = EXCLUDED.disabled,
	updated_at = now()`,
		string(d.IMEI), d.TenantID, string(d.WireID), string(d.SIM1078),
		d.Variant, d.Profile, d.Plate, d.MSISDN, d.Firmware, d.Disabled)
	if err != nil {
		return fmt.Errorf("pg: upsert device %s: %w", d.IMEI, err)
	}
	return nil
}

// DeviceByWireID resolves the identifier a terminal puts in its header.
func (s *Store) DeviceByWireID(ctx context.Context, wire jtid.DeviceID808) (Device, error) {
	return s.scanDevice(ctx, `WHERE wire_id = $1`, string(wire))
}

// DeviceByIMEI resolves a canonical identity.
func (s *Store) DeviceByIMEI(ctx context.Context, imei jtid.IMEI) (Device, error) {
	return s.scanDevice(ctx, `WHERE imei = $1`, string(imei))
}

func (s *Store) scanDevice(ctx context.Context, where string, arg any) (Device, error) {
	var d Device
	var imei, wire, variant, profile string
	var sim, plate, msisdn, auth, firmware, hardware, iccid *string

	err := s.pool.QueryRow(ctx, `
SELECT imei, tenant_id, wire_id, sim_1078, variant, profile, plate, msisdn,
       auth_code, firmware, hardware, iccid, disabled
FROM devices `+where, arg).Scan(
		&imei, &d.TenantID, &wire, &sim, &variant, &profile, &plate, &msisdn,
		&auth, &firmware, &hardware, &iccid, &d.Disabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return Device{}, ErrNotFound
	}
	if err != nil {
		return Device{}, fmt.Errorf("pg: query device: %w", err)
	}

	d.IMEI = jtid.IMEI(imei)
	d.WireID = jtid.DeviceID808(wire)
	d.Variant, d.Profile = variant, profile
	d.SIM1078 = jtid.SIM1078(deref(sim))
	d.Plate, d.MSISDN, d.AuthCode, d.Firmware = deref(plate), deref(msisdn), deref(auth), deref(firmware)
	d.Hardware, d.ICCID = deref(hardware), deref(iccid)
	return d, nil
}

// SetAuthCode records the credential issued at registration.
func (s *Store) SetAuthCode(ctx context.Context, wire jtid.DeviceID808, code string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE devices SET auth_code = $2, updated_at = now() WHERE wire_id = $1`,
		string(wire), code)
	if err != nil {
		return fmt.Errorf("pg: set auth code: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SetFirmware records the version a terminal reported at authentication, which
// is what makes a fleet-wide rollout visible.
func (s *Store) SetFirmware(ctx context.Context, wire jtid.DeviceID808, version string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE devices SET firmware = NULLIF($2,''), updated_at = now() WHERE wire_id = $1`,
		string(wire), version)
	if err != nil {
		return fmt.Errorf("pg: set firmware: %w", err)
	}
	return nil
}

// RecordAttributes stores what a terminal reported about itself in 0x0107.
//
// Keyed by canonical device rather than by wire identifier, because this
// arrives on an event from the worker, which has already resolved identity —
// unlike SetFirmware, which runs at authentication when only the wire
// identifier is known.
func (s *Store) RecordAttributes(ctx context.Context, a DeviceAttributes) error {
	// COALESCE on each field: a terminal that reports a firmware version and
	// omits the ICCID must not blank the ICCID recorded from a previous
	// answer. Empty is "did not say", not "does not have".
	_, err := s.pool.Exec(ctx, `
		UPDATE devices SET
			firmware      = COALESCE(NULLIF($2,''), firmware),
			hardware      = COALESCE(NULLIF($3,''), hardware),
			iccid         = COALESCE(NULLIF($4,''), iccid),
			attributes_at = $5,
			updated_at    = now()
		WHERE imei = $1`,
		string(a.Device), a.Firmware, a.Hardware, a.ICCID, a.At)
	if err != nil {
		return fmt.Errorf("pg: record attributes: %w", err)
	}
	return nil
}

// RecordDriverSession appends a driver card event.
//
// Append-only rather than a current-driver column: the question asked of this
// data is "who was driving when this alarm fired", which needs the history, not
// the present.
func (s *Store) RecordDriverSession(ctx context.Context, d DriverSession) error {
	var expires any
	if !d.CertExpires.IsZero() {
		expires = d.CertExpires
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO driver_sessions
			(device, state, driver_name, cert_code, authority, id_number,
			 cert_expires, occurred_at, ingested_at)
		VALUES ($1,$2,NULLIF($3,''),NULLIF($4,''),NULLIF($5,''),NULLIF($6,''),$7,$8,$9)`,
		string(d.Device), int16(d.State), d.Name, d.CertificateCode, d.Authority,
		d.IDNumber, expires, d.OccurredAt, d.IngestedAt)
	if err != nil {
		return fmt.Errorf("pg: record driver session: %w", err)
	}
	return nil
}

// DeviceAttributes is what a terminal answered about itself in 0x0107.
//
// A struct rather than five positional strings, because four of the five are
// strings and transposing two of them at a call site is invisible.
type DeviceAttributes struct {
	Device   jtid.CanonicalID
	Firmware string
	Hardware string
	ICCID    string
	// At is the server receive time of the answer.
	At time.Time
}

// DriverSession is one driver card event.
type DriverSession struct {
	Device          jtid.CanonicalID
	State           uint8
	Name            string
	CertificateCode string
	Authority       string
	IDNumber        string
	CertExpires     time.Time
	OccurredAt      time.Time
	IngestedAt      time.Time
}

// DriversForDevice returns a device's recent driver card events, newest first.
func (s *Store) DriversForDevice(
	ctx context.Context, device jtid.CanonicalID, limit int,
) ([]DriverSession, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
		SELECT device, state,
		       COALESCE(driver_name,''), COALESCE(cert_code,''),
		       COALESCE(authority,''), COALESCE(id_number,''),
		       cert_expires, occurred_at, ingested_at
		FROM driver_sessions WHERE device = $1
		ORDER BY occurred_at DESC LIMIT $2`, string(device), limit)
	if err != nil {
		return nil, fmt.Errorf("pg: drivers for device: %w", err)
	}
	defer rows.Close()

	var out []DriverSession
	for rows.Next() {
		var d DriverSession
		var dev string
		var state int16
		var expires *time.Time
		if err := rows.Scan(&dev, &state, &d.Name, &d.CertificateCode,
			&d.Authority, &d.IDNumber, &expires, &d.OccurredAt, &d.IngestedAt); err != nil {
			return nil, fmt.Errorf("pg: scan driver session: %w", err)
		}
		d.Device = jtid.CanonicalID(dev)
		//nolint:gosec // G115: the column holds 1 or 2
		d.State = uint8(state)
		if expires != nil {
			d.CertExpires = *expires
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ListDevices returns a tenant's devices, or every device when tenant is empty.
func (s *Store) ListDevices(ctx context.Context, tenant string, limit, offset int) ([]Device, error) {
	if limit <= 0 {
		limit = 100
	}
	where, args := "", []any{limit, offset}
	if tenant != "" {
		where = "WHERE tenant_id = $3"
		args = append(args, tenant)
	}

	// The same columns scanDevice reads. A list and a detail view that disagree
	// about which fields a device has is worse than either being wrong: an
	// operator sees the ICCID on one screen, no ICCID on the next, and
	// concludes the query failed.
	rows, err := s.pool.Query(ctx, `
SELECT imei, tenant_id, wire_id, sim_1078, variant, profile, plate, msisdn,
       auth_code, firmware, hardware, iccid, disabled
FROM devices `+where+` ORDER BY imei LIMIT $1 OFFSET $2`, args...)
	if err != nil {
		return nil, fmt.Errorf("pg: list devices: %w", err)
	}
	defer rows.Close()

	var out []Device
	for rows.Next() {
		var d Device
		var imei, wire, variant, profile string
		var sim, plate, msisdn, auth, firmware, hardware, iccid *string
		if err := rows.Scan(&imei, &d.TenantID, &wire, &sim, &variant, &profile,
			&plate, &msisdn, &auth, &firmware, &hardware, &iccid, &d.Disabled); err != nil {
			return nil, fmt.Errorf("pg: scan device: %w", err)
		}
		d.IMEI = jtid.IMEI(imei)
		d.WireID = jtid.DeviceID808(wire)
		d.Variant, d.Profile = variant, profile
		d.SIM1078 = jtid.SIM1078(deref(sim))
		d.Plate, d.MSISDN, d.AuthCode, d.Firmware = deref(plate), deref(msisdn), deref(auth), deref(firmware)
		d.Hardware, d.ICCID = deref(hardware), deref(iccid)
		out = append(out, d)
	}
	return out, rows.Err()
}

// Media1078Mapping returns every recorded twelve-digit media identifier, for
// building the relay's identity registry.
func (s *Store) Media1078Mapping(ctx context.Context) (map[jtid.SIM1078]jtid.CanonicalID, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT sim_1078, imei FROM devices WHERE sim_1078 IS NOT NULL AND NOT disabled`)
	if err != nil {
		return nil, fmt.Errorf("pg: query media mapping: %w", err)
	}
	defer rows.Close()

	out := make(map[jtid.SIM1078]jtid.CanonicalID)
	for rows.Next() {
		var sim, imei string
		if err := rows.Scan(&sim, &imei); err != nil {
			return nil, fmt.Errorf("pg: scan media mapping: %w", err)
		}
		out[jtid.SIM1078(sim)] = jtid.CanonicalID(imei)
	}
	return out, rows.Err()
}

// SaveCommand implements command.Store.
func (s *Store) SaveCommand(ctx context.Context, c *command.Command) error {
	_, err := s.pool.Exec(ctx, `
INSERT INTO commands (id, device, msg_id, source, state, result, gateway_id,
                      serial, epoch, destructive, issued_at, sent_at, completed_at, error)
VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8,$9,$10,$11,$12,$13,NULLIF($14,''))
ON CONFLICT (id) DO UPDATE SET
	state = EXCLUDED.state, result = EXCLUDED.result,
	gateway_id = EXCLUDED.gateway_id, serial = EXCLUDED.serial, epoch = EXCLUDED.epoch,
	sent_at = EXCLUDED.sent_at, completed_at = EXCLUDED.completed_at, error = EXCLUDED.error`,
		c.ID, string(c.Device), int(c.MsgID), string(c.Source), c.State.String(),
		int(c.Result), c.GatewayID, int(c.Serial), int64(c.Epoch), c.Destructive,
		c.IssuedAt, nullTime(c.SentAt), nullTime(c.CompletedAt), c.Err)
	if err != nil {
		return fmt.Errorf("pg: save command %s: %w", c.ID, err)
	}
	return nil
}

// Save implements command.Store.
func (s *Store) Save(ctx context.Context, c *command.Command) error { return s.SaveCommand(ctx, c) }

// Update implements command.Store.
func (s *Store) Update(ctx context.Context, c *command.Command) error { return s.SaveCommand(ctx, c) }

// CommandRecord is one row of the audit trail.
type CommandRecord struct {
	ID          string
	Device      jtid.CanonicalID
	MsgID       jt808.MsgID
	Source      string
	State       string
	Result      uint8
	Destructive bool
	IssuedAt    time.Time
	SentAt      *time.Time
	CompletedAt *time.Time
	Err         string
}

// CommandsForDevice returns a device's audit trail, newest first.
func (s *Store) CommandsForDevice(ctx context.Context, device jtid.CanonicalID, limit int) ([]CommandRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
SELECT id, device, msg_id, source, state, result, destructive, issued_at, sent_at, completed_at, error
FROM commands WHERE device = $1 ORDER BY issued_at DESC LIMIT $2`, string(device), limit)
	if err != nil {
		return nil, fmt.Errorf("pg: query commands: %w", err)
	}
	defer rows.Close()

	var out []CommandRecord
	for rows.Next() {
		var r CommandRecord
		var dev string
		var msgID, result int
		var errText *string
		if err := rows.Scan(&r.ID, &dev, &msgID, &r.Source, &r.State, &result,
			&r.Destructive, &r.IssuedAt, &r.SentAt, &r.CompletedAt, &errText); err != nil {
			return nil, fmt.Errorf("pg: scan command: %w", err)
		}
		r.Device = jtid.CanonicalID(dev)
		//nolint:gosec // G115: a message identifier is 16-bit by definition
		r.MsgID = jt808.MsgID(msgID)
		//nolint:gosec // G115: a result code is a single byte by definition
		r.Result = uint8(result)
		r.Err = deref(errText)
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecordAlarm appends to the alarm feed.
func (s *Store) RecordAlarm(
	ctx context.Context, device jtid.CanonicalID, kind string,
	bits uint32, occurred, ingested time.Time, lat, lon float64,
) error {
	_, err := s.pool.Exec(ctx, `
INSERT INTO alarm_events (device, kind, alarm_bits, occurred_at, ingested_at, latitude, longitude)
VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		string(device), kind, int64(bits), nullTime(occurred), ingested, lat, lon)
	if err != nil {
		return fmt.Errorf("pg: record alarm: %w", err)
	}
	return nil
}

// AlarmRecord is one entry in the alarm feed.
type AlarmRecord struct {
	ID           int64
	Device       jtid.CanonicalID
	Kind         string
	AlarmBits    uint32
	OccurredAt   *time.Time
	IngestedAt   time.Time
	Latitude     float64
	Longitude    float64
	Acknowledged bool
}

// RecentAlarms returns the newest alarms, optionally only unacknowledged ones.
func (s *Store) RecentAlarms(ctx context.Context, openOnly bool, limit int) ([]AlarmRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	where := ""
	if openOnly {
		where = "WHERE NOT acknowledged"
	}
	rows, err := s.pool.Query(ctx, `
SELECT id, device, kind, alarm_bits, occurred_at, ingested_at, latitude, longitude, acknowledged
FROM alarm_events `+where+` ORDER BY ingested_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("pg: query alarms: %w", err)
	}
	defer rows.Close()

	var out []AlarmRecord
	for rows.Next() {
		var a AlarmRecord
		var dev string
		var bits int64
		if err := rows.Scan(&a.ID, &dev, &a.Kind, &bits, &a.OccurredAt,
			&a.IngestedAt, &a.Latitude, &a.Longitude, &a.Acknowledged); err != nil {
			return nil, fmt.Errorf("pg: scan alarm: %w", err)
		}
		a.Device = jtid.CanonicalID(dev)
		//nolint:gosec // G115: alarm bits originate as uint32 and round-trip through bigint
		a.AlarmBits = uint32(bits)
		out = append(out, a)
	}
	return out, rows.Err()
}

// AcknowledgeAlarm marks an alarm handled.
func (s *Store) AcknowledgeAlarm(ctx context.Context, id int64, by, note string) error {
	tag, err := s.pool.Exec(ctx, `
UPDATE alarm_events SET acknowledged = true, acknowledged_by = $2, note = NULLIF($3,'')
WHERE id = $1`, id, by, note)
	if err != nil {
		return fmt.Errorf("pg: acknowledge alarm: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateStatus records a device's latest known position and liveness.
//
// This is a small hot table rather than a query over the telemetry store: "where
// is every vehicle right now" is asked constantly by the map, and answering it
// from 315 billion rows would be absurd.
func (s *Store) UpdateStatus(
	ctx context.Context, device jtid.CanonicalID, online bool,
	gatewayID string, seen time.Time, lat, lon float64, speed float32, heading uint16,
) error {
	_, err := s.pool.Exec(ctx, `
INSERT INTO device_status (device, online, gateway_id, last_seen, last_lat, last_lon, last_speed, last_heading, updated_at)
VALUES ($1,$2,NULLIF($3,''),$4,$5,$6,$7,$8, now())
ON CONFLICT (device) DO UPDATE SET
	online = EXCLUDED.online, gateway_id = EXCLUDED.gateway_id,
	last_seen = EXCLUDED.last_seen, last_lat = EXCLUDED.last_lat,
	last_lon = EXCLUDED.last_lon, last_speed = EXCLUDED.last_speed,
	last_heading = EXCLUDED.last_heading, updated_at = now()`,
		string(device), online, gatewayID, seen, lat, lon, speed, int(heading))
	if err != nil {
		return fmt.Errorf("pg: update status: %w", err)
	}
	return nil
}

// SetOffline marks a device disconnected without touching its last position.
func (s *Store) SetOffline(ctx context.Context, device jtid.CanonicalID) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE device_status SET online = false, updated_at = now() WHERE device = $1`,
		string(device))
	if err != nil {
		return fmt.Errorf("pg: set offline: %w", err)
	}
	return nil
}

// Status is a device's latest known state.
type Status struct {
	Device    jtid.CanonicalID
	Online    bool
	GatewayID string
	LastSeen  *time.Time
	Latitude  float64
	Longitude float64
	SpeedKPH  float32
	Heading   uint16
	Plate     string
	Variant   string
}

// FleetStatus returns every device's latest state, which is what the map draws.
func (s *Store) FleetStatus(ctx context.Context, tenant string, limit int) ([]Status, error) {
	if limit <= 0 {
		limit = 5000
	}
	where, args := "", []any{limit}
	if tenant != "" {
		where = "WHERE d.tenant_id = $2"
		args = append(args, tenant)
	}

	rows, err := s.pool.Query(ctx, `
SELECT d.imei, COALESCE(s.online,false), COALESCE(s.gateway_id,''), s.last_seen,
       COALESCE(s.last_lat,0), COALESCE(s.last_lon,0), COALESCE(s.last_speed,0),
       COALESCE(s.last_heading,0), COALESCE(d.plate,''), d.variant
FROM devices d LEFT JOIN device_status s ON s.device = d.imei
`+where+` ORDER BY d.imei LIMIT $1`, args...)
	if err != nil {
		return nil, fmt.Errorf("pg: query fleet status: %w", err)
	}
	defer rows.Close()

	var out []Status
	for rows.Next() {
		var st Status
		var dev string
		var heading int
		if err := rows.Scan(&dev, &st.Online, &st.GatewayID, &st.LastSeen,
			&st.Latitude, &st.Longitude, &st.SpeedKPH, &heading, &st.Plate, &st.Variant); err != nil {
			return nil, fmt.Errorf("pg: scan fleet status: %w", err)
		}
		st.Device = jtid.CanonicalID(dev)
		//nolint:gosec // G115: a heading is 0-359 by definition
		st.Heading = uint16(heading)
		out = append(out, st)
	}
	return out, rows.Err()
}

// Register implements gateway.Provisioner.
//
// A terminal absent from this table is refused. On a protocol with no transport
// security this whitelist is the primary control available.
func (s *Store) Register(ctx context.Context, req gateway.RegistrationRequest) (gateway.RegistrationResult, error) {
	dev, err := s.DeviceByWireID(ctx, req.WireID)
	if errors.Is(err, ErrNotFound) {
		return gateway.RegistrationResult{Result: jt808.RegisterNoSuchTerminal}, nil
	}
	if err != nil {
		return gateway.RegistrationResult{}, err
	}
	if dev.Disabled {
		return gateway.RegistrationResult{Result: jt808.RegisterNoSuchTerminal}, nil
	}

	// The credential is rotated on every registration. A terminal that
	// re-registers has usually been factory reset, and rotating means a
	// captured code stops working the next time it does.
	code, err := newAuthCode()
	if err != nil {
		return gateway.RegistrationResult{}, err
	}
	if err := s.SetAuthCode(ctx, req.WireID, code); err != nil {
		return gateway.RegistrationResult{}, err
	}
	return gateway.RegistrationResult{Result: jt808.RegisterOK, AuthCode: code}, nil
}

// Authenticate implements gateway.Provisioner.
func (s *Store) Authenticate(ctx context.Context, req gateway.AuthRequest) (gateway.AuthResult, error) {
	dev, err := s.DeviceByWireID(ctx, req.WireID)
	if errors.Is(err, ErrNotFound) {
		return gateway.AuthResult{}, nil
	}
	if err != nil {
		return gateway.AuthResult{}, err
	}
	if dev.Disabled || dev.AuthCode == "" || dev.AuthCode != req.AuthCode {
		return gateway.AuthResult{}, nil
	}
	// Where a terminal supplies an IMEI it must match provisioning: a device
	// presenting a valid credential with somebody else's identity is the
	// spoofing case this check exists for.
	if req.IMEI != "" && jtid.IMEI(req.IMEI) != dev.IMEI {
		return gateway.AuthResult{}, nil
	}
	if req.SoftwareVersion != "" {
		_ = s.SetFirmware(ctx, req.WireID, req.SoftwareVersion)
	}
	return gateway.AuthResult{OK: true, Device: jtid.CanonicalID(dev.IMEI)}, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
