package gateway

import (
	"maps"
	"sync"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// Metrics counts gateway activity.
//
// Every label here is drawn from a small fixed set. No metric carries a device
// identifier, IMEI, IP address, or session identifier — per-device truth
// belongs in the telemetry store, reachable from a dashboard link. One
// high-cardinality label is enough to bring down a metrics database, so this is
// invariant 13 rather than a style preference.
//
// The message-identifier label is the one exception worth calling out: it has
// roughly eighty values, is bounded by messages.yaml, and a heatmap over it is
// how a fleet-wide firmware rollout becomes visible. It must never be crossed
// with another dimension.
type Metrics struct {
	mu sync.Mutex

	connsAccepted     uint64
	connsClosed       map[string]uint64
	admissionRefusals uint64
	sessionsOpened    uint64
	sessionsClosed    uint64
	framesByID        map[jt808.MsgID]uint64
	decodeErrors      map[string]uint64
	anomalies         map[string]uint64
	encodeErrors      uint64
	writeDrops        uint64
	publishFailures   map[string]uint64
	panics            uint64
}

// NewMetrics returns an empty counter set.
func NewMetrics() *Metrics {
	return &Metrics{
		connsClosed:     map[string]uint64{},
		framesByID:      map[jt808.MsgID]uint64{},
		decodeErrors:    map[string]uint64{},
		anomalies:       map[string]uint64{},
		publishFailures: map[string]uint64{},
	}
}

func (m *Metrics) connAccepted() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connsAccepted++
}

func (m *Metrics) connClosed(reason string) {
	if reason == "" {
		reason = "unknown"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connsClosed[reason]++
}

func (m *Metrics) admissionRefused() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.admissionRefusals++
}

func (m *Metrics) sessionOpened() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessionsOpened++
}

func (m *Metrics) sessionClosed() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessionsClosed++
}

func (m *Metrics) frame(id jt808.MsgID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.framesByID[id]++
}

func (m *Metrics) decodeError(kind string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.decodeErrors[kind]++
}

func (m *Metrics) anomaly(kind string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.anomalies[kind]++
}

func (m *Metrics) encodeError() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.encodeErrors++
}

func (m *Metrics) writeDropped() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writeDrops++
}

func (m *Metrics) publishFailed(kind string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.publishFailures[kind]++
}

func (m *Metrics) panicked() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.panics++
}

// Snapshot is a point-in-time copy of the counters.
type Snapshot struct {
	ConnsAccepted     uint64                 `json:"conns_accepted"`
	ConnsClosed       map[string]uint64      `json:"conns_closed"`
	AdmissionRefusals uint64                 `json:"admission_refusals"`
	SessionsOpened    uint64                 `json:"sessions_opened"`
	SessionsClosed    uint64                 `json:"sessions_closed"`
	FramesByID        map[jt808.MsgID]uint64 `json:"frames_by_msg_id"`
	DecodeErrors      map[string]uint64      `json:"decode_errors"`
	Anomalies         map[string]uint64      `json:"anomalies"`
	EncodeErrors      uint64                 `json:"encode_errors"`
	WriteDrops        uint64                 `json:"write_drops"`
	PublishFailures   map[string]uint64      `json:"publish_failures"`
	Panics            uint64                 `json:"panics"`
}

// Frames returns the total frames decoded across all identifiers.
func (s Snapshot) Frames() uint64 {
	var n uint64
	for _, v := range s.FramesByID {
		n += v
	}
	return n
}

// Errors returns the total decode errors across all classifications.
func (s Snapshot) Errors() uint64 {
	var n uint64
	for _, v := range s.DecodeErrors {
		n += v
	}
	return n
}

// Snapshot copies the current counters.
func (m *Metrics) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Snapshot{
		ConnsAccepted:     m.connsAccepted,
		ConnsClosed:       maps.Clone(m.connsClosed),
		AdmissionRefusals: m.admissionRefusals,
		SessionsOpened:    m.sessionsOpened,
		SessionsClosed:    m.sessionsClosed,
		FramesByID:        maps.Clone(m.framesByID),
		DecodeErrors:      maps.Clone(m.decodeErrors),
		Anomalies:         maps.Clone(m.anomalies),
		EncodeErrors:      m.encodeErrors,
		WriteDrops:        m.writeDrops,
		PublishFailures:   maps.Clone(m.publishFailures),
		Panics:            m.panics,
	}
}
