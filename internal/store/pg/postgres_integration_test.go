//go:build integration

// These tests need a real Postgres. Run them with `make test-int` once a
// container runtime is available; `go test ./...` skips them entirely so the
// fast loop stays fast.
package pg_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/pg"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const testIMEI = jtid.IMEI("861234567890123")

func newStore(t *testing.T) *pg.Store {
	t.Helper()
	dsn := os.Getenv("JT_TEST_POSTGRES")
	if dsn == "" {
		dsn = "postgres://jt:jt@127.0.0.1:5432/jt?sslmode=disable"
	}
	ctx := context.Background()
	store, err := pg.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := store.Ping(ctx); err != nil {
		t.Skipf("no Postgres at %s: %v", dsn, err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// Devices carry a foreign key to tenants, so a test that provisions one
	// has to create the tenant it names — the same as an operator does.
	if err := store.UpsertTenant(context.Background(), pg.Tenant{
		ID: "t-test", Name: "Integration test",
	}); err != nil {
		t.Fatalf("UpsertTenant: %v", err)
	}
	t.Cleanup(store.Close)
	return store
}

// TestProvisioningRoundTrip covers the whitelist the gateway depends on: a
// device absent from this table is refused, and one present authenticates only
// with the credential it was issued.
func TestProvisioningRoundTrip(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()

	if err := store.UpsertDevice(ctx, pg.Device{
		IMEI: testIMEI, TenantID: "t-test", WireID: jtid.DeviceID808(testIMEI),
		Variant: "front-cabin",
	}); err != nil {
		t.Fatalf("UpsertDevice: %v", err)
	}

	// An unknown terminal is turned away.
	res, err := store.Register(ctx, gateway.RegistrationRequest{WireID: "999999999999999"})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if res.Result != jt808.RegisterNoSuchTerminal {
		t.Errorf("unknown device: result = %d, want RegisterNoSuchTerminal", res.Result)
	}

	// A known one gets a credential.
	res, err = store.Register(ctx, gateway.RegistrationRequest{WireID: jtid.DeviceID808(testIMEI)})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if res.Result != jt808.RegisterOK || res.AuthCode == "" {
		t.Fatalf("known device: result = %d, code = %q", res.Result, res.AuthCode)
	}

	auth, err := store.Authenticate(ctx, gateway.AuthRequest{
		WireID: jtid.DeviceID808(testIMEI), AuthCode: res.AuthCode, IMEI: string(testIMEI),
	})
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if !auth.OK || auth.Device != jtid.CanonicalID(testIMEI) {
		t.Errorf("Authenticate = %+v, want the canonical identity", auth)
	}

	// A valid credential presented with somebody else's identity is the
	// spoofing case the IMEI cross-check exists for.
	auth, err = store.Authenticate(ctx, gateway.AuthRequest{
		WireID: jtid.DeviceID808(testIMEI), AuthCode: res.AuthCode, IMEI: "999999999999999",
	})
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if auth.OK {
		t.Error("authenticated a device presenting a mismatched IMEI")
	}
}

// TestAuthCodeRotates checks that re-registering invalidates the old credential.
func TestAuthCodeRotates(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()

	if err := store.UpsertDevice(ctx, pg.Device{
		IMEI: testIMEI, TenantID: "t-test", WireID: jtid.DeviceID808(testIMEI),
	}); err != nil {
		t.Fatalf("UpsertDevice: %v", err)
	}

	first, _ := store.Register(ctx, gateway.RegistrationRequest{WireID: jtid.DeviceID808(testIMEI)})
	second, _ := store.Register(ctx, gateway.RegistrationRequest{WireID: jtid.DeviceID808(testIMEI)})
	if first.AuthCode == second.AuthCode {
		t.Fatal("re-registration reissued the same credential")
	}

	auth, _ := store.Authenticate(ctx, gateway.AuthRequest{
		WireID: jtid.DeviceID808(testIMEI), AuthCode: first.AuthCode,
	})
	if auth.OK {
		t.Error("the superseded credential still authenticates")
	}
}

func TestCommandAuditTrail(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()

	cmd := &command.Command{
		ID: "cmd-integration-1", Device: jtid.CanonicalID(testIMEI),
		MsgID: jt808.MsgTerminalControl, Source: command.SourceConsole,
		State: command.StatePending, Destructive: true, IssuedAt: time.Now(),
	}
	if err := store.Save(ctx, cmd); err != nil {
		t.Fatalf("Save: %v", err)
	}

	cmd.State = command.StateAcked
	cmd.CompletedAt = time.Now()
	if err := store.Update(ctx, cmd); err != nil {
		t.Fatalf("Update: %v", err)
	}

	records, err := store.CommandsForDevice(ctx, jtid.CanonicalID(testIMEI), 10)
	if err != nil {
		t.Fatalf("CommandsForDevice: %v", err)
	}
	var found bool
	for _, r := range records {
		if r.ID == cmd.ID {
			found = true
			if r.State != "acked" {
				t.Errorf("recorded state = %q, want acked", r.State)
			}
			if !r.Destructive {
				t.Error("a reboot was not recorded as destructive")
			}
		}
	}
	if !found {
		t.Error("command absent from the audit trail")
	}
}

func TestMissingDeviceIsNotFound(t *testing.T) {
	store := newStore(t)
	_, err := store.DeviceByIMEI(context.Background(), "000000000000001")
	if !errors.Is(err, pg.ErrNotFound) {
		t.Errorf("error = %v, want ErrNotFound", err)
	}
}

// TestAFreshDatabaseAcceptsADeviceImmediately is the first-run case.
//
// Devices carry a foreign key to tenants and nothing but Migrate creates one,
// so without the seeded default a fresh deployment accepts no devices at all
// and the platform is unusable until somebody writes SQL by hand. That is what
// this pins.
func TestAFreshDatabaseAcceptsADeviceImmediately(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()

	imei := jtid.IMEI("861234567890999")
	if err := store.UpsertDevice(ctx, pg.Device{
		IMEI: imei, WireID: jtid.DeviceID808(imei), Variant: "front",
	}); err != nil {
		t.Fatalf("provisioning into a fresh database: %v", err)
	}

	got, err := store.DeviceByIMEI(ctx, imei)
	if err != nil {
		t.Fatal(err)
	}
	if got.TenantID != pg.DefaultTenant {
		t.Errorf("tenant = %q, want the seeded default %q", got.TenantID, pg.DefaultTenant)
	}

	tenants, err := store.Tenants(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, tn := range tenants {
		if tn.ID == pg.DefaultTenant {
			found = true
			// Off by default: snapshot ingest costs money per image and must
			// be asked for.
			if tn.SnapshotImagesPerHour != 0 {
				t.Errorf("default tenant allows %d images/hour, want 0",
					tn.SnapshotImagesPerHour)
			}
		}
	}
	if !found {
		t.Error("Migrate did not seed the default tenant")
	}
}

// The list and the detail view must agree about which fields a device has.
// One screen showing an ICCID and the next showing none reads as a failed
// query, not as two code paths selecting different columns.
func TestListAndDetailAgreeOnDeviceAttributes(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()

	imei := jtid.IMEI("861234567890777")
	if err := store.UpsertDevice(ctx, pg.Device{
		IMEI: imei, TenantID: "t-test", WireID: jtid.DeviceID808(imei), Variant: "front",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordAttributes(ctx, pg.DeviceAttributes{
		Device: jtid.CanonicalID(imei), Firmware: "2.3.11",
		Hardware: "HW-1.2", ICCID: "89910390000012345678", At: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	detail, err := store.DeviceByIMEI(ctx, imei)
	if err != nil {
		t.Fatal(err)
	}
	if detail.ICCID == "" || detail.Hardware == "" {
		t.Fatalf("detail lost the attributes: %+v", detail)
	}

	list, err := store.ListDevices(ctx, "t-test", 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, d := range list {
		if d.IMEI != imei {
			continue
		}
		found = true
		if d.ICCID != detail.ICCID {
			t.Errorf("list ICCID = %q, detail = %q", d.ICCID, detail.ICCID)
		}
		if d.Hardware != detail.Hardware {
			t.Errorf("list hardware = %q, detail = %q", d.Hardware, detail.Hardware)
		}
	}
	if !found {
		t.Fatal("the device is missing from the list")
	}
}
