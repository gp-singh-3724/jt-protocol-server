// Package snapshot ingests periodic camera captures and bounds what they cost.
//
// The requirement documents allow a capture interval as short as five seconds.
// Across a hundred thousand devices that is twenty thousand images a second —
// on the order of a hundred and seventy terabytes a day — which would exhaust
// the storage budget on its own before anyone noticed. This feature therefore
// ships with admission control or it does not ship. See
// docs/03-capacity/GENERATED-capacity.md for the arithmetic.
package snapshot

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Admission errors. Callers branch on these to decide whether to count a
// rejection as a tenant problem or a device problem.
var (
	// ErrTenantQuota means the tenant has used its allowance for the window.
	ErrTenantQuota = errors.New("snapshot: tenant quota exhausted")
	// ErrDeviceRate means one device is uploading faster than its interval
	// allows, which usually means misconfigured firmware rather than abuse.
	ErrDeviceRate = errors.New("snapshot: device exceeding its configured interval")
	// ErrTooLarge means the image exceeds the per-image ceiling.
	ErrTooLarge = errors.New("snapshot: image exceeds the size limit")
	// ErrNoTenant means the device is not mapped to a tenant, so no quota
	// applies to it and it cannot be admitted.
	ErrNoTenant = errors.New("snapshot: device has no tenant")
)

// Quota is one tenant's allowance.
type Quota struct {
	// ImagesPerHour caps how many captures the tenant may store per hour.
	// Zero disables snapshot ingest for that tenant entirely, which is the
	// right default for a tenant that has not asked for the feature.
	ImagesPerHour int
	// MinDeviceInterval is the shortest capture interval any of the tenant's
	// devices may use. This bounds the per-device rate independently of the
	// hourly total, so one misconfigured device cannot consume the whole
	// tenant's allowance in a minute.
	MinDeviceInterval time.Duration
	// MaxImageBytes caps a single image.
	MaxImageBytes int
}

// DefaultQuota is deliberately conservative: snapshot ingest is opt-in, and a
// tenant that has not been given an allowance gets none.
var DefaultQuota = Quota{
	ImagesPerHour:     0,
	MinDeviceInterval: 60 * time.Second,
	MaxImageBytes:     2 << 20,
}

// Tenants resolves a device to its tenant and that tenant's quota.
type Tenants interface {
	TenantFor(device jtid.CanonicalID) (tenant string, ok bool)
	Quota(tenant string) Quota
}

// Decision records why a capture was admitted or refused.
type Decision struct {
	Admitted bool
	Tenant   string
	Reason   error
	// UsedThisHour is the tenant's consumption after this decision.
	UsedThisHour int
	// Allowance is the tenant's hourly ceiling.
	Allowance int
}

// Stats counts admission outcomes. These map onto the metrics that tell an
// operator whether a tenant needs a larger allowance or a device needs
// reconfiguring.
type Stats struct {
	Admitted      uint64
	RefusedQuota  uint64
	RefusedRate   uint64
	RefusedSize   uint64
	RefusedTenant uint64
}

// Controller admits or refuses captures.
//
// It holds no clock: every method takes the current time, so tests advance time
// directly rather than sleeping through an hour-long window.
type Controller struct {
	tenants Tenants

	mu sync.Mutex
	// usage counts admissions per tenant in the current window.
	usage map[string]*window
	// lastSeen bounds the per-device rate. It is pruned as devices age out, so
	// it cannot grow without limit across a fleet that churns.
	lastSeen map[jtid.CanonicalID]time.Time
	stats    Stats
}

type window struct {
	startedAt time.Time
	count     int
}

// NewController returns a Controller.
func NewController(tenants Tenants) *Controller {
	return &Controller{
		tenants:  tenants,
		usage:    make(map[string]*window),
		lastSeen: make(map[jtid.CanonicalID]time.Time),
	}
}

// Stats returns a snapshot of the counters.
func (c *Controller) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats
}

// Admit decides whether one capture may be stored.
//
// Refusals are cheap and deliberate. The alternative — accepting everything and
// discovering the cost on an invoice — is how a feature that was meant to be
// occasional becomes the largest line in the storage budget.
func (c *Controller) Admit(device jtid.CanonicalID, size int, now time.Time) Decision {
	tenant, ok := c.tenants.TenantFor(device)
	if !ok {
		c.mu.Lock()
		c.stats.RefusedTenant++
		c.mu.Unlock()
		return Decision{Reason: ErrNoTenant}
	}
	quota := c.tenants.Quota(tenant)

	if quota.MaxImageBytes > 0 && size > quota.MaxImageBytes {
		c.mu.Lock()
		c.stats.RefusedSize++
		c.mu.Unlock()
		return Decision{
			Tenant: tenant,
			Reason: fmt.Errorf("%w: %d bytes, limit %d", ErrTooLarge, size, quota.MaxImageBytes),
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	// Per-device rate first: one device uploading every second must not be
	// able to consume the tenant's whole hourly allowance before any other
	// device gets a look in.
	if quota.MinDeviceInterval > 0 {
		if last, seen := c.lastSeen[device]; seen && now.Sub(last) < quota.MinDeviceInterval {
			c.stats.RefusedRate++
			return Decision{
				Tenant: tenant,
				Reason: fmt.Errorf("%w: %s since the last capture, minimum %s",
					ErrDeviceRate, now.Sub(last).Round(time.Second), quota.MinDeviceInterval),
			}
		}
	}

	w, exists := c.usage[tenant]
	if !exists || now.Sub(w.startedAt) >= time.Hour {
		w = &window{startedAt: now}
		c.usage[tenant] = w
	}

	if w.count >= quota.ImagesPerHour {
		c.stats.RefusedQuota++
		return Decision{
			Tenant:       tenant,
			Reason:       fmt.Errorf("%w: %d of %d this hour", ErrTenantQuota, w.count, quota.ImagesPerHour),
			UsedThisHour: w.count,
			Allowance:    quota.ImagesPerHour,
		}
	}

	w.count++
	c.lastSeen[device] = now
	c.stats.Admitted++
	return Decision{
		Admitted:     true,
		Tenant:       tenant,
		UsedThisHour: w.count,
		Allowance:    quota.ImagesPerHour,
	}
}

// Prune drops per-device state older than the given age.
//
// Without this the rate-limiting map would retain an entry for every device
// that ever uploaded, which across a churning fleet is an unbounded map — the
// exact shape invariant 6 forbids.
func (c *Controller) Prune(now time.Time, olderThan time.Duration) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var n int
	for device, last := range c.lastSeen {
		if now.Sub(last) > olderThan {
			delete(c.lastSeen, device)
			n++
		}
	}
	return n
}

// Tracked reports how many devices have per-device state held.
func (c *Controller) Tracked() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.lastSeen)
}

// StaticTenants is a fixed device-to-tenant mapping for the local stack and
// tests. Production reads this from the provisioning database.
type StaticTenants struct {
	mu       sync.RWMutex
	byDevice map[jtid.CanonicalID]string
	quotas   map[string]Quota
	fallback Quota
}

// NewStaticTenants returns a mapping whose unlisted tenants get fallback.
func NewStaticTenants(fallback Quota) *StaticTenants {
	return &StaticTenants{
		byDevice: make(map[jtid.CanonicalID]string),
		quotas:   make(map[string]Quota),
		fallback: fallback,
	}
}

// Assign maps a device to a tenant.
func (s *StaticTenants) Assign(device jtid.CanonicalID, tenant string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byDevice[device] = tenant
}

// SetQuota sets a tenant's allowance.
func (s *StaticTenants) SetQuota(tenant string, q Quota) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quotas[tenant] = q
}

// TenantFor implements [Tenants].
func (s *StaticTenants) TenantFor(device jtid.CanonicalID) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.byDevice[device]
	return t, ok
}

// Quota implements [Tenants].
func (s *StaticTenants) Quota(tenant string) Quota {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if q, ok := s.quotas[tenant]; ok {
		return q
	}
	return s.fallback
}
