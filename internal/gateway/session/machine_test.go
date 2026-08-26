package session_test

import (
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway/session"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const (
	testIMEI   = jtid.DeviceID808("861234567890123")
	testDevice = jtid.CanonicalID("861234567890123")
)

var at = time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)

func frame(id jt808.MsgID, serial uint16, body jt808.Body) session.FrameReceived {
	return session.FrameReceived{
		Msg: jt808.Message{
			Header: jt808.Header{
				MsgID: id, Version: jt808.Version2019,
				DeviceID: testIMEI, Serial: serial,
			},
			Body: body,
		},
		At: at,
	}
}

// authenticate drives a machine through the full handshake and returns it in
// StateActive, so that tests of steady-state behaviour do not restate it.
func authenticate(t *testing.T, m *session.Machine) {
	t.Helper()
	m.Step(frame(jt808.MsgTerminalRegister, 1, &jt808.TerminalRegister{
		Manufacturer: "IKIO", Model: "DC-FR-2026", TerminalID: "SN1",
	}))
	m.Step(session.RegistrationResolved{Result: jt808.RegisterOK, AuthCode: "AUTH1"})
	m.Step(frame(jt808.MsgTerminalAuth, 2, &jt808.TerminalAuth{
		AuthCode: "AUTH1", IMEI: string(testIMEI),
	}))
	m.Step(session.AuthResolved{OK: true, Device: testDevice})
	if m.State() != session.StateActive {
		t.Fatalf("handshake left the machine in %v, want active", m.State())
	}
}

func TestHandshake(t *testing.T) {
	m := session.New(session.DefaultConfig)

	if got := findAction[session.SetTimer](m.Start()); got == nil {
		t.Fatal("Start() did not arm the registration deadline")
	}

	// 0x0100 must not be answered from the machine: provisioning is I/O, so
	// the machine asks the shell and waits.
	acts := m.Step(frame(jt808.MsgTerminalRegister, 1, &jt808.TerminalRegister{
		Manufacturer: "IKIO", Model: "DC-FR-2026", TerminalID: "SN1",
	}))
	resolve := findAction[session.ResolveRegistration](acts)
	if resolve == nil {
		t.Fatal("registration did not request a provisioning lookup")
	}
	if resolve.Manufacturer != "IKIO" {
		t.Errorf("Manufacturer = %q, want IKIO", resolve.Manufacturer)
	}
	if findAction[session.Send](acts) != nil {
		t.Error("machine answered registration before provisioning resolved")
	}

	acts = m.Step(session.RegistrationResolved{Result: jt808.RegisterOK, AuthCode: "AUTH1"})
	send := findAction[session.Send](acts)
	if send == nil {
		t.Fatal("no registration response emitted")
	}
	resp, ok := send.Body.(*jt808.TerminalRegisterResp)
	if !ok {
		t.Fatalf("response body is %T, want *TerminalRegisterResp", send.Body)
	}
	if resp.AuthCode != "AUTH1" || resp.AckSerial != 1 {
		t.Errorf("response = %+v, want auth code AUTH1 echoing serial 1", resp)
	}

	m.Step(frame(jt808.MsgTerminalAuth, 2, &jt808.TerminalAuth{AuthCode: "AUTH1"}))
	acts = m.Step(session.AuthResolved{OK: true, Device: testDevice})

	if m.State() != session.StateActive {
		t.Errorf("State() = %v, want active", m.State())
	}
	if reg := findAction[session.Register](acts); reg == nil {
		t.Error("session was not registered for command routing")
	} else if reg.Device != testDevice {
		t.Errorf("registered %q, want %q", reg.Device, testDevice)
	}
	if pub := findAction[session.Publish](acts); pub == nil || pub.Kind != session.EventOnline {
		t.Error("no online event published")
	}
	if findAction[session.CancelTimer](acts) == nil {
		t.Error("registration deadline was not cancelled after authentication")
	}
}

func TestRejectedRegistrationClosesConnection(t *testing.T) {
	m := session.New(session.DefaultConfig)
	m.Step(frame(jt808.MsgTerminalRegister, 1, &jt808.TerminalRegister{Manufacturer: "UNKNOWN"}))
	acts := m.Step(session.RegistrationResolved{Result: jt808.RegisterNoSuchTerminal})

	if send := findAction[session.Send](acts); send == nil {
		t.Error("terminal was not told why it was refused")
	}
	closed := findAction[session.Close](acts)
	if closed == nil {
		t.Fatal("an unprovisioned terminal was left holding a connection")
	}
	if closed.Reason != "registration-rejected" {
		t.Errorf("Close.Reason = %q", closed.Reason)
	}
}

func TestFailedAuthClosesConnection(t *testing.T) {
	m := session.New(session.DefaultConfig)
	m.Step(frame(jt808.MsgTerminalAuth, 1, &jt808.TerminalAuth{AuthCode: "WRONG"}))
	acts := m.Step(session.AuthResolved{OK: false})

	if findAction[session.Close](acts) == nil {
		t.Error("failed authentication did not close the connection")
	}
	if findAction[session.Register](acts) != nil {
		t.Error("a failed authentication registered the session for command routing")
	}
}

// TestUnauthenticatedTrafficIsRefused covers firmware that reconnects and
// resumes reporting without re-authenticating. Answering with a failure prompts
// a well-behaved terminal to re-register; dropping silently would leave it
// retrying forever.
func TestUnauthenticatedTrafficIsRefused(t *testing.T) {
	m := session.New(session.DefaultConfig)
	acts := m.Step(frame(jt808.MsgLocationReport, 1, &jt808.LocationReport{}))

	send := findAction[session.Send](acts)
	if send == nil {
		t.Fatal("unauthenticated traffic was silently dropped")
	}
	resp, ok := send.Body.(*jt808.PlatformGeneralResp)
	if !ok || resp.Result != jt808.ResultFailure {
		t.Errorf("response = %+v, want a failure result", send.Body)
	}
	if findAction[session.Publish](acts) != nil {
		t.Error("unauthenticated traffic reached the event backbone")
	}
	if a := findAction[session.Anomaly](acts); a == nil || a.Kind != "unauthenticated" {
		t.Error("unauthenticated traffic was not counted")
	}
}

func TestLocationPublishes(t *testing.T) {
	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	acts := m.Step(frame(jt808.MsgLocationReport, 3, &jt808.LocationReport{
		Status: jt808.StatusPositioned, LatRaw: 28613900, LonRaw: 77209000,
	}))

	kinds := publishKinds(acts)
	if len(kinds) != 1 || kinds[0] != session.EventLocation {
		t.Errorf("published %v, want exactly one location event", kinds)
	}
	if findAction[session.Send](acts) == nil {
		t.Error("location report was not acknowledged")
	}
	if findAction[session.RefreshRegistry](acts) == nil {
		t.Error("inbound traffic did not refresh the registry lease")
	}
}

// TestAlarmPublishesToBothStreams pins the policy that makes alarms
// shed-proof: they travel on their own topic as well as the location stream, so
// backpressure can drop positions without dropping alarms.
func TestAlarmPublishesToBothStreams(t *testing.T) {
	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	acts := m.Step(frame(jt808.MsgLocationReport, 3, &jt808.LocationReport{
		Alarm: jt808.AlarmCollision, Status: jt808.StatusPositioned,
	}))

	kinds := publishKinds(acts)
	var sawLocation, sawAlarm bool
	for _, k := range kinds {
		switch k {
		case session.EventLocation:
			sawLocation = true
		case session.EventAlarm:
			sawAlarm = true
		}
	}
	if !sawLocation || !sawAlarm {
		t.Errorf("published %v, want both a location and an alarm event", kinds)
	}
}

func TestIdleTimeoutClosesAndUnregisters(t *testing.T) {
	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	acts := m.Step(session.TimerFired{ID: session.TimerIdle, At: at.Add(90 * time.Second)})

	if findAction[session.Close](acts) == nil {
		t.Error("idle timeout did not close the connection")
	}
	if findAction[session.Unregister](acts) == nil {
		t.Error("idle timeout left a stale registry entry")
	}
	if pub := findAction[session.Publish](acts); pub == nil || pub.Kind != session.EventOffline {
		t.Error("idle timeout did not publish an offline event")
	}
}

// TestDrainUnregistersImmediately pins the behaviour that makes a rolling
// deploy safe: a draining instance stops receiving new commands at once, rather
// than at the end of its grace window.
func TestDrainUnregistersImmediately(t *testing.T) {
	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	acts := m.Step(session.DrainRequested{Grace: 30 * time.Second})
	if m.State() != session.StateDraining {
		t.Errorf("State() = %v, want draining", m.State())
	}
	if findAction[session.Unregister](acts) == nil {
		t.Error("draining session stayed in the registry and would still receive commands")
	}
	if findAction[session.Close](acts) != nil {
		t.Error("drain closed the connection immediately instead of allowing a grace window")
	}

	acts = m.Step(session.TimerFired{ID: session.TimerDrainDeadline, At: at.Add(30 * time.Second)})
	if findAction[session.Close](acts) == nil {
		t.Error("drain deadline did not close the connection")
	}
}

// TestSerialWrapAdvancesEpoch is the guard against cross-talk. Serials are
// 16-bit, so on a long-lived connection the same value recurs every 65,536
// messages; without an epoch a reply would be matched to a much older command.
func TestSerialWrapAdvancesEpoch(t *testing.T) {
	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	if m.Epoch() != 0 {
		t.Fatalf("Epoch() = %d at the start, want 0", m.Epoch())
	}

	// Each heartbeat consumes one platform serial for its acknowledgement.
	var lastSerial uint16
	for i := range 70000 {
		acts := m.Step(frame(jt808.MsgHeartbeat, uint16(i), &jt808.Heartbeat{}))
		if send := findAction[session.Send](acts); send != nil {
			lastSerial = send.Serial
		}
	}

	if m.Epoch() == 0 {
		t.Error("Epoch() still 0 after more than 65,536 messages; correlation keys would alias")
	}
	t.Logf("after 70,000 messages: serial=%d epoch=%d", lastSerial, m.Epoch())
}

func TestCommandRefusedWhenNotActive(t *testing.T) {
	m := session.New(session.DefaultConfig)

	acts := m.Step(session.DownlinkRequested{CommandID: "cmd-1", Body: &jt808.QueryParams{}})

	done := findAction[session.CompleteCommand](acts)
	if done == nil {
		t.Fatal("a command to an unauthenticated session neither sent nor completed")
	}
	if done.Result != jt808.ResultFailure {
		t.Errorf("Result = %d, want a failure", done.Result)
	}
	if findAction[session.Send](acts) != nil {
		t.Error("a command was written to an unauthenticated connection")
	}
}

func TestDownlinkCarriesCommandID(t *testing.T) {
	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	acts := m.Step(session.DownlinkRequested{CommandID: "cmd-42", Body: &jt808.QueryParams{}})
	send := findAction[session.Send](acts)
	if send == nil {
		t.Fatal("command was not sent")
	}
	if send.CommandID != "cmd-42" {
		t.Errorf("CommandID = %q, want cmd-42", send.CommandID)
	}
}

// TestWrongDirectionIsAnomalous covers a terminal echoing a platform
// identifier, or a stream that has desynchronised into looking like one.
func TestWrongDirectionIsAnomalous(t *testing.T) {
	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	acts := m.Step(frame(jt808.MsgSetParams, 9, &jt808.SetParams{}))
	a := findAction[session.Anomaly](acts)
	if a == nil || a.Kind != "wrong-direction" {
		t.Errorf("actions = %#v, want a wrong-direction anomaly", acts)
	}
}

func TestUnknownMessageIsCountedNotFatal(t *testing.T) {
	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	ev := session.FrameReceived{
		Msg: jt808.Message{
			Header: jt808.Header{MsgID: 0x0abc, Version: jt808.Version2019, DeviceID: testIMEI},
			Raw:    []byte{1, 2, 3},
		},
		At: at,
	}
	acts := m.Step(ev)

	if a := findAction[session.Anomaly](acts); a == nil || a.Kind != "unknown-message" {
		t.Error("an unknown identifier was not counted")
	}
	if findAction[session.Close](acts) != nil {
		t.Error("an unknown identifier closed the connection; vendors invent these freely")
	}
}

func TestPeerClosePublishesOffline(t *testing.T) {
	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	acts := m.Step(session.PeerClosed{})
	if pub := findAction[session.Publish](acts); pub == nil || pub.Kind != session.EventOffline {
		t.Error("peer close did not publish an offline event")
	}
	if findAction[session.Unregister](acts) == nil {
		t.Error("peer close left a stale registry entry")
	}
	if m.State() != session.StateClosed {
		t.Errorf("State() = %v, want closed", m.State())
	}
}

func TestClosedMachineIgnoresEverything(t *testing.T) {
	m := session.New(session.DefaultConfig)
	authenticate(t, m)
	m.Step(session.PeerClosed{})

	if acts := m.Step(frame(jt808.MsgHeartbeat, 5, &jt808.Heartbeat{})); acts != nil {
		t.Errorf("a closed machine produced %#v", acts)
	}
}

// findAction returns the first action of type T, or nil.
func findAction[T session.Action](acts []session.Action) *T {
	for _, a := range acts {
		if typed, ok := a.(T); ok {
			return &typed
		}
	}
	return nil
}

func publishKinds(acts []session.Action) []string {
	var out []string
	for _, a := range acts {
		if p, ok := a.(session.Publish); ok {
			out = append(out, p.Kind)
		}
	}
	return out
}
