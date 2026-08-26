package session_test

import (
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway/session"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

func TestServerTimeIsAnsweredFromTheReceiveTime(t *testing.T) {
	t.Parallel()

	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	acts := m.Step(frame(jt808.MsgQueryServerTime, 10, &jt808.QueryServerTime{}))

	send := findAction[session.Send](acts)
	if send == nil {
		t.Fatal("a terminal asking for the time got no answer")
	}
	resp, ok := send.Body.(*jt808.QueryServerTimeResp)
	if !ok {
		t.Fatalf("answered with %T, want *jt808.QueryServerTimeResp", send.Body)
	}
	// Server receive time, not the terminal's clock and not the machine
	// calling a clock of its own: the machine is pure, and the time arrives on
	// the event. This is invariant 10 at its smallest.
	if !resp.Time.Equal(at) {
		t.Errorf("answered with %v, want the frame's receive time %v", resp.Time, at)
	}
}

func TestServerTimeIsAnsweredBeforeAuthentication(t *testing.T) {
	t.Parallel()

	// A terminal whose clock is wrong may be unable to authenticate at all, so
	// refusing to tell it the time until it authenticates is a deadlock. This
	// is the one query answered from any state.
	m := session.New(session.DefaultConfig)
	m.Start()

	acts := m.Step(frame(jt808.MsgQueryServerTime, 1, &jt808.QueryServerTime{}))
	if findAction[session.Send](acts) == nil {
		t.Fatal("an unauthenticated terminal was refused the time")
	}
}

func TestAQueryReplyCarriesItsPayloadBackToTheCaller(t *testing.T) {
	t.Parallel()

	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	want := &jt808.QueryParamsResp{
		AckSerial: 42,
		Params:    []jt808.Param{{ID: jt808.ParamHeartbeatInterval, Value: []byte{0, 0, 0, 30}}},
	}
	acts := m.Step(frame(jt808.MsgQueryParamsResp, 11, want))

	done := findAction[session.CompleteCommand](acts)
	if done == nil {
		t.Fatal("a parameter query reply completed no command")
	}
	if done.Serial != 42 {
		t.Errorf("correlated on serial %d, want 42", done.Serial)
	}
	// The point of a query is the answer. A completion carrying only a result
	// code turns "read this device's parameters" into "it worked".
	if done.Response != want {
		t.Errorf("completion carried %v, want the decoded reply", done.Response)
	}
}

func TestRepliesWithNoSerialNameTheCommandTheyAnswer(t *testing.T) {
	t.Parallel()

	// 0x0107, 0x0108, 0x0608 and 0x0702 echo nothing of the request, so there
	// is no serial to correlate on. Each names its query instead.
	cases := []struct {
		name  string
		id    jt808.MsgID
		body  jt808.Body
		query jt808.MsgID
	}{
		{
			name: "terminal attributes", id: jt808.MsgQueryAttributesResp,
			body:  &jt808.QueryAttributesResp{Manufacturer: "IKIO", FirmwareVersion: "2.3.11"},
			query: jt808.MsgQueryAttributes,
		},
		{
			name: "upgrade result", id: jt808.MsgUpgradeResult,
			body:  &jt808.UpgradeResult{Type: jt808.UpgradeTerminal, Result: jt808.UpgradeSuccess},
			query: jt808.MsgUpgradePackage,
		},
		{
			name: "area readback", id: jt808.MsgQueryAreaOrRouteResp,
			body:  &jt808.QueryAreaOrRouteResp{Shape: jt808.ShapeCircular},
			query: jt808.MsgQueryAreaOrRoute,
		},
		{
			name: "driver identity", id: jt808.MsgDriverIdentity,
			body:  &jt808.DriverIdentity{State: jt808.DriverCardInserted, At: at, Result: jt808.CardReadOK},
			query: jt808.MsgQueryDriverIdentity,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := session.New(session.DefaultConfig)
			authenticate(t, m)

			acts := m.Step(frame(tc.id, 20, tc.body))

			done := findAction[session.CompleteCommand](acts)
			if done == nil {
				t.Fatalf("%s completed no command", tc.name)
			}
			if done.AnswersMsgID != tc.query {
				t.Errorf("named %s as the query, want %s", done.AnswersMsgID, tc.query)
			}
			if done.Serial != 0 {
				t.Errorf("correlated on serial %d; this reply carries none", done.Serial)
			}
			if done.Response == nil {
				t.Error("completion carried no payload")
			}
		})
	}
}

func TestDeviceStateIsPublishedSoItSurvivesATimedOutCommand(t *testing.T) {
	t.Parallel()

	// An upgrade result arrives minutes later and on the far side of a reboot,
	// by which time the command that caused it has long since timed out. The
	// published event is what records that the upgrade happened at all.
	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	acts := m.Step(frame(jt808.MsgUpgradeResult, 21,
		&jt808.UpgradeResult{Type: jt808.UpgradeTerminal, Result: jt808.UpgradeSuccess}))

	pub := findAction[session.Publish](acts)
	if pub == nil {
		t.Fatal("an upgrade result published nothing")
	}
	if pub.Kind != session.EventDeviceState {
		t.Errorf("published as %q, want %q", pub.Kind, session.EventDeviceState)
	}
	if findAction[session.Send](acts) == nil {
		t.Error("the terminal was not acknowledged")
	}
}

func TestNewQueriesAreRefusedBeforeAuthentication(t *testing.T) {
	t.Parallel()

	// Everything except the time query. A device that has not authenticated
	// must not be able to write to the platform's record of it.
	for _, tc := range []struct {
		name string
		id   jt808.MsgID
		body jt808.Body
	}{
		{"driver identity", jt808.MsgDriverIdentity, &jt808.DriverIdentity{At: at}},
		{"camera shot result", jt808.MsgCameraShotResp, &jt808.CameraShotResp{}},
		{"stored media index", jt808.MsgStoredMediaQueryResp, &jt808.StoredMediaQueryResp{}},
		{"terminal attributes", jt808.MsgQueryAttributesResp, &jt808.QueryAttributesResp{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := session.New(session.DefaultConfig)
			m.Start()

			acts := m.Step(frame(tc.id, 1, tc.body))
			if findAction[session.Publish](acts) != nil {
				t.Error("an unauthenticated device published an event")
			}
			if findAction[session.CompleteCommand](acts) != nil {
				t.Error("an unauthenticated device completed a command")
			}
		})
	}
}

func TestASnapshotResultIsPublishedAsWellAsReturned(t *testing.T) {
	t.Parallel()

	// A snapshot triggered by a schedule has no caller waiting on it, so the
	// identifiers needed to fetch the image have to reach storage too.
	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	acts := m.Step(frame(jt808.MsgCameraShotResp, 22, &jt808.CameraShotResp{
		AckSerial: 9, Result: jt808.ShotOK, MediaIDs: []uint32{1001},
	}))

	if done := findAction[session.CompleteCommand](acts); done == nil {
		t.Error("completed no command")
	} else if done.Serial != 9 {
		t.Errorf("correlated on serial %d, want 9", done.Serial)
	}
	if pub := findAction[session.Publish](acts); pub == nil {
		t.Error("published nothing")
	} else if pub.Kind != session.EventMultimedia {
		t.Errorf("published as %q, want %q", pub.Kind, session.EventMultimedia)
	}
}

func TestAnAttachmentManifestIsAnnounced(t *testing.T) {
	t.Parallel()

	m := session.New(session.DefaultConfig)
	authenticate(t, m)

	payload := []byte{0xde, 0xad, 0xbe, 0xef}
	acts := m.Step(frame(jt808.MsgAttachmentInfo, 30, &jt808.AttachmentInfo{Payload: payload}))

	// Without this the entire active-safety attachment path is dead: the
	// attachment server refuses a file whose alarm was never announced, and
	// nothing else announces.
	ann := findAction[session.AnnounceAttachment](acts)
	if ann == nil {
		t.Fatal("a 0x1210 announced nothing")
	}
	if string(ann.Payload) != string(payload) {
		t.Errorf("payload = %x, want %x", ann.Payload, payload)
	}
	// The machine passes bytes rather than decoding them: T/JSATL12's framing
	// is unconfirmed against hardware, and the pure machine does not depend on
	// an extension that may still change.
	if findAction[session.Publish](acts) == nil {
		t.Error("the alarm manifest was not published")
	}
	if findAction[session.Send](acts) == nil {
		t.Error("the terminal was not acknowledged")
	}
}

func TestAnUnauthenticatedDeviceCannotAnnounceAnAttachment(t *testing.T) {
	t.Parallel()

	m := session.New(session.DefaultConfig)
	m.Start()

	acts := m.Step(frame(jt808.MsgAttachmentInfo, 1, &jt808.AttachmentInfo{Payload: []byte{1}}))
	if findAction[session.AnnounceAttachment](acts) != nil {
		t.Error("an unauthenticated device reserved attachment budget")
	}
}
