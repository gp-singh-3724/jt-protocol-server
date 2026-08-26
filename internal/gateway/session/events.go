package session

import (
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Event is something that happened to a session. Events are values; the shell
// constructs them from sockets, timers and the command bus.
type Event interface{ isEvent() }

// FrameReceived carries a decoded inbound message.
type FrameReceived struct {
	// Msg is the decoded frame. Its Body is nil for an unrecognised identifier
	// or an unreassembled sub-package, both of which the machine handles.
	Msg jt808.Message
	// At is the server's receive time, which is authoritative for ordering.
	// The terminal's own clock travels inside the body as data.
	At time.Time
}

// RegistrationResolved carries the outcome of a provisioning lookup for a
// 0x0100. The shell performs the lookup so the machine stays pure.
type RegistrationResolved struct {
	// Result is one of the jt808.Register* codes.
	Result uint8
	// AuthCode is issued when Result is jt808.RegisterOK.
	AuthCode string
}

// AuthResolved carries the outcome of an authentication decision for a 0x0102.
type AuthResolved struct {
	// OK reports whether the credential was accepted.
	OK bool
	// Device is the canonical identity, set when OK.
	Device jtid.CanonicalID
}

// DownlinkRequested asks for a platform-issued message to be sent.
type DownlinkRequested struct {
	// CommandID correlates this request with its eventual result.
	CommandID string
	// Body is the message to send.
	Body jt808.Body
}

// TimerFired reports that a timer the shell was holding has elapsed.
type TimerFired struct {
	ID TimerID
	At time.Time
}

// PeerClosed reports that the connection ended.
type PeerClosed struct {
	// Err is the cause, or nil for an orderly close.
	Err error
}

// DrainRequested asks the session to wind down for a deploy or shutdown.
type DrainRequested struct {
	// Grace is how long in-flight work may take before the session is closed.
	Grace time.Duration
}

func (FrameReceived) isEvent()        {}
func (RegistrationResolved) isEvent() {}
func (AuthResolved) isEvent()         {}
func (DownlinkRequested) isEvent()    {}
func (TimerFired) isEvent()           {}
func (PeerClosed) isEvent()           {}
func (DrainRequested) isEvent()       {}

// Action is something the shell should do. Actions are values, never calls:
// that is what lets a test assert on intent rather than on side effects.
type Action interface{ isAction() }

// Send writes a message to the terminal. Serial is pre-allocated by the machine
// so that the correlation key is known before the write is attempted.
type Send struct {
	// Body is the message to encode and write.
	Body jt808.Body
	// Serial is the platform serial assigned to this message.
	Serial uint16
	// Epoch is the serial wrap counter at assignment time. Correlation keys
	// combine Serial and Epoch, because Serial alone recurs every 65,536
	// messages on a long-lived connection.
	Epoch uint32
	// CommandID is set when this message answers a DownlinkRequested.
	CommandID string
}

// ResolveRegistration asks the shell to look up a terminal in provisioning.
type ResolveRegistration struct {
	// Serial is the 0x0100 serial, echoed in the eventual reply.
	Serial uint16
	// Manufacturer, Model and TerminalID identify the hardware and select the
	// vendor quirk profile.
	Manufacturer string
	Model        string
	TerminalID   string
	Plate        string
	WireID       jtid.DeviceID808
}

// ResolveAuth asks the shell to decide whether a credential is valid.
type ResolveAuth struct {
	Serial          uint16
	AuthCode        string
	IMEI            string
	SoftwareVersion string
	WireID          jtid.DeviceID808
}

// Publish emits a domain event onto the backbone.
type Publish struct {
	// Kind names the event.
	Kind string
	// Device is the canonical identity, used as the partition key so that
	// per-device ordering is preserved.
	Device jtid.CanonicalID
	// Msg is the decoded message the event derives from.
	Msg jt808.Message
	// At is the server receive time.
	At time.Time
}

// Event kinds emitted by [Publish].
const (
	EventLocation    = "location"
	EventAlarm       = "alarm"
	EventOnline      = "online"
	EventOffline     = "offline"
	EventMultimedia  = "multimedia"
	EventPassthrough = "passthrough"
	// EventDeviceState covers what a device reports about itself rather than
	// about the world: firmware after an upgrade, SIM and version attributes,
	// the driver holding the card, the geofences it is actually enforcing.
	// It shares the lifecycle topic because it is the same kind of fact as
	// coming online, and because per-device ordering across all of them
	// matters: a firmware version from before a reboot must not overtake the
	// one from after it.
	EventDeviceState = "device-state"
	// EventAttachment covers an active-safety alarm's file manifest. It shares
	// the multimedia topic, because what it describes is media.
	EventAttachment = "attachment"
)

// SetTimer arms or re-arms a timer.
type SetTimer struct {
	ID    TimerID
	After time.Duration
}

// CancelTimer disarms a timer.
type CancelTimer struct {
	ID TimerID
}

// Register places the session in the registry so commands can be routed to it.
type Register struct {
	Device jtid.CanonicalID
	WireID jtid.DeviceID808
	TTL    time.Duration
}

// RefreshRegistry extends the registry lease.
type RefreshRegistry struct {
	Device jtid.CanonicalID
	TTL    time.Duration
}

// Unregister removes the session from the registry.
//
// This runs on close rather than being left to the lease expiring, because a
// rolling deploy that left thousands of stale entries behind would misroute
// commands for the length of the TTL.
type Unregister struct {
	Device jtid.CanonicalID
}

// Close ends the connection.
type Close struct {
	// Reason is a low-cardinality label suitable for a metric.
	Reason string
}

// Anomaly reports something worth counting but not worth failing on: an
// unknown message identifier, a frame in the wrong direction, a protocol
// version that changed mid-session.
type Anomaly struct {
	// Kind is a low-cardinality label suitable for a metric.
	Kind string
	// Detail is free text for a log line. It must never carry an identifier
	// that would become a metric label — see invariant 13.
	Detail string
}

// AnnounceAttachment registers what a terminal is about to upload for an
// active-safety alarm.
//
// The payload stays as bytes here because decoding it belongs to pkg/jtsatl,
// and this machine deliberately does not depend on an extension whose framing
// is still unconfirmed against hardware. The shell decodes it.
type AnnounceAttachment struct {
	Device jtid.CanonicalID
	// Payload is the 0x1210 body, copied.
	Payload []byte
	At      time.Time
}

func (AnnounceAttachment) isAction() {}

// CompleteCommand reports the outcome of a correlated command.
type CompleteCommand struct {
	CommandID string
	Serial    uint16
	Epoch     uint32
	Result    uint8
	// Response is the terminal's answer, when the answer is more than a result
	// code. A general response carries nothing here; a query answers with the
	// thing that was asked for, and discarding it would make every query
	// command return "it worked" and nothing else.
	Response jt808.Body
	// AnswersMsgID names the command this reply answers, for the replies that
	// carry no serial to correlate on.
	//
	// Several 2019 responses — terminal attributes, upgrade result, area
	// readback — echo nothing of the request. Correlating them by serial is
	// impossible, so they are matched to the oldest command of that identifier
	// still in flight for the device. That is a heuristic, and it is the only
	// one available: without it every such query times out while the terminal
	// is answering it correctly.
	AnswersMsgID jt808.MsgID
}

func (Send) isAction()                {}
func (ResolveRegistration) isAction() {}
func (ResolveAuth) isAction()         {}
func (Publish) isAction()             {}
func (SetTimer) isAction()            {}
func (CancelTimer) isAction()         {}
func (Register) isAction()            {}
func (RefreshRegistry) isAction()     {}
func (Unregister) isAction()          {}
func (Close) isAction()               {}
func (Anomaly) isAction()             {}
func (CompleteCommand) isAction()     {}
