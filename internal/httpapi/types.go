package httpapi

import (
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/pg"
)

// The response shapes below are the API's contract. They are deliberately
// separate from the storage types: a column rename must not become a breaking
// change for the console, and a storage row must not leak a field nobody meant
// to publish.

// fleetEntry is one vehicle's latest known state, as the map draws it.
type fleetEntry struct {
	Device    string     `json:"device"`
	Plate     string     `json:"plate,omitempty"`
	Variant   string     `json:"variant,omitempty"`
	Online    bool       `json:"online"`
	GatewayID string     `json:"gateway_id,omitempty"`
	LastSeen  *time.Time `json:"last_seen,omitempty"`
	Latitude  float64    `json:"lat"`
	Longitude float64    `json:"lon"`
	SpeedKPH  float32    `json:"speed_kph"`
	Heading   uint16     `json:"heading"`
}

// deviceEntry is a device's provisioning record.
//
// The authentication code is deliberately absent. It is a bearer credential on
// a protocol with no transport security, and nothing on this surface has any
// use for it.
type deviceEntry struct {
	IMEI     string `json:"imei"`
	TenantID string `json:"tenant_id"`
	WireID   string `json:"wire_id"`
	SIM1078  string `json:"sim_1078,omitempty"`
	Variant  string `json:"variant"`
	Profile  string `json:"profile"`
	Plate    string `json:"plate,omitempty"`
	MSISDN   string `json:"msisdn,omitempty"`
	Firmware string `json:"firmware,omitempty"`
	// Hardware and ICCID come from 0x0107, which is the only way to ask a
	// terminal what it is. Empty until something has asked.
	Hardware string `json:"hardware,omitempty"`
	ICCID    string `json:"iccid,omitempty"`
	Disabled bool   `json:"disabled"`
	// MediaReady reports whether this device can stream. Without a recorded
	// twelve-digit identifier the relay cannot resolve it and every stream
	// would be refused, so the console shows this rather than letting somebody
	// click a live-view button that can only fail.
	MediaReady bool `json:"media_ready"`
}

func newDeviceEntry(d pg.Device) deviceEntry {
	return deviceEntry{
		IMEI: string(d.IMEI), TenantID: d.TenantID, WireID: string(d.WireID),
		SIM1078: string(d.SIM1078), Variant: d.Variant, Profile: d.Profile,
		Plate: d.Plate, MSISDN: d.MSISDN, Firmware: d.Firmware,
		Hardware: d.Hardware, ICCID: d.ICCID,
		Disabled: d.Disabled, MediaReady: d.SIM1078 != "",
	}
}

// trackPoint is one position in a history query.
type trackPoint struct {
	At         time.Time `json:"at"`
	OccurredAt time.Time `json:"occurred_at,omitzero"`
	Latitude   float64   `json:"lat"`
	Longitude  float64   `json:"lon"`
	SpeedKPH   float32   `json:"speed_kph"`
	Heading    uint16    `json:"heading"`
	Alarm      uint32    `json:"alarm,omitempty"`
	Positioned bool      `json:"positioned"`
}

// alarmEntry is one entry in the alarm feed.
type alarmEntry struct {
	ID           int64      `json:"id"`
	Device       string     `json:"device"`
	Kind         string     `json:"kind"`
	AlarmBits    uint32     `json:"alarm_bits"`
	OccurredAt   *time.Time `json:"occurred_at,omitempty"`
	IngestedAt   time.Time  `json:"ingested_at"`
	Latitude     float64    `json:"lat"`
	Longitude    float64    `json:"lon"`
	Acknowledged bool       `json:"acknowledged"`
}

// commandEntry is one row of the command audit trail.
type commandEntry struct {
	ID          string     `json:"id"`
	Device      string     `json:"device"`
	MsgID       string     `json:"msg_id"`
	Source      string     `json:"source"`
	State       string     `json:"state"`
	Result      uint8      `json:"result"`
	Destructive bool       `json:"destructive"`
	IssuedAt    time.Time  `json:"issued_at"`
	SentAt      *time.Time `json:"sent_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	Error       string     `json:"error,omitempty"`
}

func newCommandEntry(r pg.CommandRecord) commandEntry {
	return commandEntry{
		ID: r.ID, Device: string(r.Device), MsgID: r.MsgID.String(),
		Source: r.Source, State: r.State, Result: r.Result,
		Destructive: r.Destructive, IssuedAt: r.IssuedAt,
		SentAt: r.SentAt, CompletedAt: r.CompletedAt, Error: r.Err,
	}
}
