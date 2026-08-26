// Package session holds the device-to-gateway registry that command routing
// depends on.
//
// The registry answers one question: which gateway instance holds the socket
// for this device? It is explicitly not a source of truth — every entry is a
// lease that expires, and the whole thing is reconstructible from devices
// reconnecting. That is what keeps it off the critical recovery path.
package session

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Memory is an in-process registry.
//
// It backs single-instance deployments and the test suite. A multi-instance
// deployment replaces it with the Redis implementation, which has the same
// shape; the gateway declares the interface it needs and neither implementation
// knows about the other.
type Memory struct {
	mu      sync.RWMutex
	entries map[jtid.CanonicalID]entry
	now     func() time.Time
}

type entry struct {
	info      gateway.SessionInfo
	expiresAt time.Time
}

// NewMemory returns an empty registry. Pass nil for now to use the wall clock.
func NewMemory(now func() time.Time) *Memory {
	if now == nil {
		now = time.Now
	}
	return &Memory{entries: make(map[jtid.CanonicalID]entry), now: now}
}

// Register places or replaces a lease.
//
// A second registration for the same device replaces the first. That happens
// constantly during a rolling deploy — the device reconnects to a new instance
// while the old one has not yet noticed the socket is gone — and last-writer-
// wins is the only resolution that converges without coordination.
func (m *Memory) Register(_ context.Context, device jtid.CanonicalID, info gateway.SessionInfo, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[device] = entry{info: info, expiresAt: m.now().Add(ttl)}
	return nil
}

// Refresh extends an existing lease. Refreshing an absent device re-creates
// nothing: a lease that has already expired must be re-established by a full
// registration so that the gateway identifier is correct.
func (m *Memory) Refresh(_ context.Context, device jtid.CanonicalID, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[device]
	if !ok {
		return nil
	}
	e.expiresAt = m.now().Add(ttl)
	m.entries[device] = e
	return nil
}

// Unregister drops a lease.
func (m *Memory) Unregister(_ context.Context, device jtid.CanonicalID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, device)
	return nil
}

// Lookup resolves a device to the instance holding its connection. An expired
// lease is reported as absent.
func (m *Memory) Lookup(device jtid.CanonicalID) (gateway.SessionInfo, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	e, ok := m.entries[device]
	if !ok || !m.now().Before(e.expiresAt) {
		return gateway.SessionInfo{}, false
	}
	return e.info, true
}

// Len reports the number of unexpired leases.
func (m *Memory) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := m.now()
	var n int
	for _, e := range m.entries {
		if now.Before(e.expiresAt) {
			n++
		}
	}
	return n
}

// Devices returns the unexpired device identities.
func (m *Memory) Devices() []jtid.CanonicalID {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := m.now()
	out := make([]jtid.CanonicalID, 0, len(m.entries))
	for id, e := range m.entries {
		if now.Before(e.expiresAt) {
			out = append(out, id)
		}
	}
	return out
}

// Expire removes leases past their deadline and returns how many went.
func (m *Memory) Expire() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	var n int
	for id, e := range m.entries {
		if !now.Before(e.expiresAt) {
			delete(m.entries, id)
			n++
		}
	}
	return n
}

// Snapshot copies the current entries, for diagnostics.
func (m *Memory) Snapshot() map[jtid.CanonicalID]gateway.SessionInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[jtid.CanonicalID]gateway.SessionInfo, len(m.entries))
	for id, e := range m.entries {
		out[id] = e.info
	}
	return maps.Clone(out)
}
