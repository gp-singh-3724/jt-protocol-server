package gateway_test

import (
	"context"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/simulator"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// oneDevice starts a gateway with a single simulated terminal attached and
// returns its canonical identity, ready to be commanded.
func oneDevice(t *testing.T) (*harness, jtid.CanonicalID, context.Context) {
	t.Helper()

	fleetCfg := simulator.DefaultFleetConfig()
	fleetCfg.Devices = 1
	fleetCfg.LocationInterval = time.Hour // nothing to report; this is a read test
	fleet := simulator.NewFleet(fleetCfg)

	h := newHarness(t, testConfig(), fleet.IMEIs())

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	go fleet.Run(ctx, h.addr)

	waitFor(t, 3*time.Second, func() bool { return h.registry.Len() == 1 })
	return h, jtid.CanonicalID(fleet.IMEIs()[0]), ctx
}

// ask sends a command and waits for the terminal's answer.
func ask(t *testing.T, h *harness, ctx context.Context, device jtid.CanonicalID, body jt808.Body) *command.Command {
	t.Helper()

	cmd, err := h.commands.Send(ctx, device, body, command.SourceAPI)
	if err != nil {
		t.Fatalf("send %s: %v", body.MsgID(), err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	done, err := h.commands.Wait(waitCtx, cmd.ID)
	if err != nil {
		t.Fatalf("wait for %s: %v", body.MsgID(), err)
	}
	if !done.OK() {
		t.Fatalf("%s failed: result %d, %s", body.MsgID(), done.Result, done.Err)
	}
	return done
}

// The read path end to end: a command leaves the platform, a simulated
// terminal answers it, and the answer arrives back at the caller with its
// payload intact.
//
// Every piece of this has unit tests. What they cannot show is whether the
// pieces agree — whether the serial the machine correlates on is the one the
// terminal echoes, whether the response survives the trip through the session
// machine and the dispatcher, and whether a reply that echoes no serial finds
// its command at all.

func TestQueryReturnsItsAnswer(t *testing.T) {
	h, device, ctx := oneDevice(t)

	done := ask(t, h, ctx, device, &jt808.QueryParams{})

	resp, ok := done.Response.(*jt808.QueryParamsResp)
	if !ok {
		t.Fatalf("response is %T, want *jt808.QueryParamsResp", done.Response)
	}
	if len(resp.Params) == 0 {
		t.Fatal("the terminal answered with no parameters")
	}

	// The answer is the point. A completion carrying only a result code turns
	// "read this device's parameters" into "it worked".
	var found bool
	for _, p := range resp.Params {
		if p.ID == jt808.ParamHeartbeatInterval {
			found = true
		}
	}
	if !found {
		t.Errorf("answer has no heartbeat interval: %+v", resp.Params)
	}
}

func TestAReplyWithNoSerialStillFindsItsCommand(t *testing.T) {
	h, device, ctx := oneDevice(t)

	// 0x0107 echoes nothing of the request, so correlation falls back to
	// matching the oldest in-flight command of that identifier. Without that
	// fallback this command times out while the terminal answers it correctly.
	done := ask(t, h, ctx, device, &jt808.QueryAttributes{})

	resp, ok := done.Response.(*jt808.QueryAttributesResp)
	if !ok {
		t.Fatalf("response is %T, want *jt808.QueryAttributesResp", done.Response)
	}
	// The requirement documents ask for the SIM's ICCID by platform query, and
	// this message is the only one that carries it.
	if resp.ICCID == "" {
		t.Error("no ICCID in the answer")
	}
	if resp.FirmwareVersion == "" {
		t.Error("no firmware version in the answer")
	}
}

func TestASnapshotCommandReturnsTheMediaIdentifiers(t *testing.T) {
	h, device, ctx := oneDevice(t)

	done := ask(t, h, ctx, device,
		&jt808.CameraShot{Channel: 1, Count: 1, Resolution: 3, Quality: 6})

	resp, ok := done.Response.(*jt808.CameraShotResp)
	if !ok {
		t.Fatalf("response is %T, want *jt808.CameraShotResp", done.Response)
	}
	// Without these the image cannot be fetched, which is what made the
	// missing 0x0805 decoder a real gap rather than a tidiness one.
	if len(resp.MediaIDs) == 0 {
		t.Error("a successful snapshot returned no media identifiers")
	}
}

func TestNamedParameterQueryReturnsOnlyWhatWasAsked(t *testing.T) {
	h, device, ctx := oneDevice(t)

	done := ask(t, h, ctx, device, &jt808.QuerySpecificParams{
		IDs: []uint32{jt808.ParamDefaultInterval},
	})

	resp, ok := done.Response.(*jt808.QueryParamsResp)
	if !ok {
		t.Fatalf("response is %T, want *jt808.QueryParamsResp", done.Response)
	}
	// Asking for a subset is the whole reason 0x8106 exists: a full parameter
	// dump from 100,000 terminals is a lot of bytes to move to read one value.
	if len(resp.Params) != 1 || resp.Params[0].ID != jt808.ParamDefaultInterval {
		t.Errorf("answered with %+v, want only the reporting interval", resp.Params)
	}
}

func TestDriverIdentityIsReturnedAndPublished(t *testing.T) {
	h, device, ctx := oneDevice(t)

	done := ask(t, h, ctx, device, &jt808.QueryDriverIdentity{})

	resp, ok := done.Response.(*jt808.DriverIdentity)
	if !ok {
		t.Fatalf("response is %T, want *jt808.DriverIdentity", done.Response)
	}
	if resp.Name == "" || resp.CertificateCode == "" {
		t.Errorf("driver identity is empty: %+v", resp)
	}

	// Also published, because a card going in or out happens without anyone
	// asking, and the record of who was driving has to exist either way.
	waitFor(t, 2*time.Second, func() bool {
		return len(h.sink.ByKind("device-state")) > 0
	})
}

func TestAnUpgradeReportsItsOutcomeSeparately(t *testing.T) {
	h, device, ctx := oneDevice(t)

	// A terminal acknowledges the package and reports the result afterwards,
	// which for a real device is minutes later and across a reboot. The
	// platform has to cope with the outcome arriving detached from the command.
	cmd, err := h.commands.Send(ctx, device, &jt808.UpgradePackage{
		Type: jt808.UpgradeTerminal, Manufacturer: "IKIO", Version: "2.9.0",
		Package: []byte{0x7f, 0x45, 0x4c, 0x46},
	}, command.SourceAPI)
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := h.commands.Wait(waitCtx, cmd.ID); err != nil {
		t.Fatalf("wait: %v", err)
	}

	// The upgrade result is device state, published so it survives whether or
	// not a command was still waiting for it.
	waitFor(t, 3*time.Second, func() bool {
		for _, ev := range h.sink.ByKind("device-state") {
			if ev.Msg.Header.MsgID == jt808.MsgUpgradeResult {
				return true
			}
		}
		return false
	})

	// And the terminal now reports the new version, so a rollout is visible.
	attrs := ask(t, h, ctx, device, &jt808.QueryAttributes{})
	resp, ok := attrs.Response.(*jt808.QueryAttributesResp)
	if !ok {
		t.Fatalf("response is %T", attrs.Response)
	}
	if resp.FirmwareVersion != "2.9.0" {
		t.Errorf("firmware = %q after upgrading to 2.9.0", resp.FirmwareVersion)
	}
}
