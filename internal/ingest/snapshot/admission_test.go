package snapshot_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/internal/ingest/snapshot"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const (
	device = jtid.CanonicalID("861234567890123")
	other  = jtid.CanonicalID("861234567890124")
	tenant = "fleet-acme"
)

var epoch = time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)

func newController(q snapshot.Quota, devices ...jtid.CanonicalID) *snapshot.Controller {
	tenants := snapshot.NewStaticTenants(snapshot.DefaultQuota)
	for _, d := range devices {
		tenants.Assign(d, tenant)
	}
	tenants.SetQuota(tenant, q)
	return snapshot.NewController(tenants)
}

// TestDefaultQuotaAdmitsNothing pins the opt-in default. A tenant that has not
// asked for periodic capture gets no allowance, so enabling the feature by
// accident cannot cost anything.
func TestDefaultQuotaAdmitsNothing(t *testing.T) {
	tenants := snapshot.NewStaticTenants(snapshot.DefaultQuota)
	tenants.Assign(device, tenant)
	c := snapshot.NewController(tenants)

	d := c.Admit(device, 100_000, epoch)
	if d.Admitted {
		t.Error("a tenant with the default quota had a capture admitted")
	}
	if !errors.Is(d.Reason, snapshot.ErrTenantQuota) {
		t.Errorf("Reason = %v, want ErrTenantQuota", d.Reason)
	}
}

func TestUnmappedDeviceIsRefused(t *testing.T) {
	c := newController(snapshot.Quota{ImagesPerHour: 100})

	d := c.Admit("999999999999999", 1000, epoch)
	if d.Admitted {
		t.Error("a device with no tenant had a capture admitted")
	}
	if !errors.Is(d.Reason, snapshot.ErrNoTenant) {
		t.Errorf("Reason = %v, want ErrNoTenant", d.Reason)
	}
}

// TestHourlyQuotaIsEnforced is the ceiling that keeps a tenant's storage cost
// predictable.
func TestHourlyQuotaIsEnforced(t *testing.T) {
	c := newController(snapshot.Quota{ImagesPerHour: 3, MaxImageBytes: 1 << 20}, device)

	for i := range 3 {
		// Spaced beyond any per-device minimum so the rate limit is not what
		// is being measured here.
		if d := c.Admit(device, 1000, epoch.Add(time.Duration(i)*time.Minute)); !d.Admitted {
			t.Fatalf("capture %d refused: %v", i, d.Reason)
		}
	}

	d := c.Admit(device, 1000, epoch.Add(4*time.Minute))
	if d.Admitted {
		t.Error("the fourth capture was admitted against a quota of three")
	}
	if !errors.Is(d.Reason, snapshot.ErrTenantQuota) {
		t.Errorf("Reason = %v, want ErrTenantQuota", d.Reason)
	}
	if d.UsedThisHour != 3 || d.Allowance != 3 {
		t.Errorf("Decision reports %d of %d, want 3 of 3", d.UsedThisHour, d.Allowance)
	}
}

func TestQuotaWindowRolls(t *testing.T) {
	c := newController(snapshot.Quota{ImagesPerHour: 1, MaxImageBytes: 1 << 20}, device)

	if d := c.Admit(device, 1000, epoch); !d.Admitted {
		t.Fatalf("first capture refused: %v", d.Reason)
	}
	if d := c.Admit(device, 1000, epoch.Add(30*time.Minute)); d.Admitted {
		t.Error("a second capture was admitted inside the same window")
	}
	if d := c.Admit(device, 1000, epoch.Add(61*time.Minute)); !d.Admitted {
		t.Errorf("a capture was refused after the window rolled: %v", d.Reason)
	}
}

// TestDeviceRateLimitProtectsTheTenant covers the case the hourly quota alone
// does not: one misconfigured device uploading every second would otherwise
// consume the tenant's whole allowance in a minute, starving every other
// vehicle.
func TestDeviceRateLimitProtectsTheTenant(t *testing.T) {
	c := newController(snapshot.Quota{
		ImagesPerHour: 1000, MinDeviceInterval: 60 * time.Second, MaxImageBytes: 1 << 20,
	}, device, other)

	if d := c.Admit(device, 1000, epoch); !d.Admitted {
		t.Fatalf("first capture refused: %v", d.Reason)
	}
	d := c.Admit(device, 1000, epoch.Add(5*time.Second))
	if d.Admitted {
		t.Error("a capture five seconds after the last was admitted against a 60s minimum")
	}
	if !errors.Is(d.Reason, snapshot.ErrDeviceRate) {
		t.Errorf("Reason = %v, want ErrDeviceRate", d.Reason)
	}

	// A different device is unaffected: the limit is per device, not per tenant.
	if d := c.Admit(other, 1000, epoch.Add(5*time.Second)); !d.Admitted {
		t.Errorf("a second device was refused by another device's rate limit: %v", d.Reason)
	}

	// And the first device is admitted again once its interval has elapsed.
	if d := c.Admit(device, 1000, epoch.Add(61*time.Second)); !d.Admitted {
		t.Errorf("refused after the interval elapsed: %v", d.Reason)
	}
}

func TestOversizedImageIsRefused(t *testing.T) {
	c := newController(snapshot.Quota{ImagesPerHour: 100, MaxImageBytes: 1000}, device)

	d := c.Admit(device, 5000, epoch)
	if d.Admitted {
		t.Error("an oversized image was admitted")
	}
	if !errors.Is(d.Reason, snapshot.ErrTooLarge) {
		t.Errorf("Reason = %v, want ErrTooLarge", d.Reason)
	}
	if c.Stats().RefusedSize != 1 {
		t.Errorf("Stats().RefusedSize = %d, want 1", c.Stats().RefusedSize)
	}
}

// TestPruneBoundsPerDeviceState covers invariant 6. Without pruning, the
// rate-limiting map would retain an entry for every device that ever uploaded —
// an unbounded map across a churning fleet.
func TestPruneBoundsPerDeviceState(t *testing.T) {
	c := newController(snapshot.Quota{ImagesPerHour: 10000, MinDeviceInterval: time.Second}, device, other)

	c.Admit(device, 100, epoch)
	c.Admit(other, 100, epoch)
	if c.Tracked() != 2 {
		t.Fatalf("Tracked() = %d, want 2", c.Tracked())
	}

	if n := c.Prune(epoch.Add(2*time.Hour), time.Hour); n != 2 {
		t.Errorf("Prune() removed %d entries, want 2", n)
	}
	if c.Tracked() != 0 {
		t.Errorf("Tracked() = %d after pruning, want 0", c.Tracked())
	}
}

// TestIngestStoresOnlyAdmitted is the end-to-end path: an admitted capture
// reaches object storage, a refused one does not.
func TestIngestStoresOnlyAdmitted(t *testing.T) {
	store := blob.NewMemory(func() time.Time { return epoch })
	c := newController(snapshot.Quota{
		ImagesPerHour: 1, MinDeviceInterval: time.Second, MaxImageBytes: 1 << 20,
	}, device)
	ing := snapshot.NewIngest(store, c, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)

	capture := snapshot.Capture{
		Device: device, MediaID: 90001, Channel: 1, Format: 0,
		At: epoch, Latitude: 28.6139, Longitude: 77.2090,
		Data: []byte{0xff, 0xd8, 0xff, 0xe0},
	}

	obj, decision, err := ing.Store(context.Background(), capture)
	if err != nil {
		t.Fatalf("Store() error = %v", err)
	}
	if !decision.Admitted {
		t.Fatalf("first capture refused: %v", decision.Reason)
	}
	if store.Len() != 1 {
		t.Errorf("store holds %d objects, want 1", store.Len())
	}
	if !strings.HasPrefix(obj.Key, "snapshots/2026/08/27/861234567890123/") {
		t.Errorf("Key = %q, want the kind/date/device layout", obj.Key)
	}

	// Coordinates must not travel in object metadata: location tied to an
	// identity is personal data, and object metadata is neither
	// access-controlled nor audited the way the telemetry store is.
	for k, v := range obj.Meta {
		if strings.Contains(strings.ToLower(k), "lat") || strings.Contains(strings.ToLower(k), "lon") {
			t.Errorf("object metadata carries a coordinate: %s=%s", k, v)
		}
	}

	// The second capture exceeds the hourly quota and must not be stored.
	second := capture
	second.At = epoch.Add(5 * time.Minute)
	second.MediaID = 90002
	_, decision, err = ing.Store(context.Background(), second)
	if err != nil {
		t.Fatalf("Store() error = %v", err)
	}
	if decision.Admitted {
		t.Error("a capture beyond the quota was admitted")
	}
	if store.Len() != 1 {
		t.Errorf("store holds %d objects after a refusal, want 1", store.Len())
	}

	stored, refused, _ := ing.Stats()
	if stored != 1 || refused != 1 {
		t.Errorf("Stats() = stored %d refused %d, want 1 and 1", stored, refused)
	}
}

// TestFromEventClosesTheLoop covers the seam between the event backbone and
// object storage: a gateway publishes what it decoded, and this consumer
// decides whether to keep it.
func TestFromEventClosesTheLoop(t *testing.T) {
	up := &jt808.MultimediaUpload{
		MediaID: 90001, Kind: jt808.MediaKindImage, Channel: 1,
		Event:   jt808.MediaEventCollision,
		Payload: []byte{0xff, 0xd8, 0xff, 0xe0},
	}
	ev := gateway.DeviceEvent{
		Kind: "multimedia", Device: device,
		Msg:        jt808.Message{Body: up},
		IngestedAt: epoch,
	}

	capture, ok := snapshot.FromEvent(ev)
	if !ok {
		t.Fatal("a multimedia upload event did not yield a capture")
	}
	if capture.Device != device || capture.MediaID != 90001 {
		t.Errorf("capture = %+v, want the event's device and media id", capture)
	}

	// A 0x0800 notice carries no payload and must not be mistaken for an upload.
	notice := gateway.DeviceEvent{
		Kind: "multimedia", Device: device,
		Msg: jt808.Message{Body: &jt808.MultimediaEvent{MediaID: 90001}},
	}
	if _, ok := snapshot.FromEvent(notice); ok {
		t.Error("a 0x0800 notice was treated as an upload")
	}

	// And a location event is not a capture at all.
	loc := gateway.DeviceEvent{
		Kind:   "location",
		Device: device,
		Msg:    jt808.Message{Body: &jt808.LocationReport{}},
	}
	if _, ok := snapshot.FromEvent(loc); ok {
		t.Error("a location event was treated as a capture")
	}
}
