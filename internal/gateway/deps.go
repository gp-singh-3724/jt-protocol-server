// Package gateway terminates JT/T 808 connections and executes the actions its
// session state machine produces.
//
// The division of labour is deliberate: internal/gateway/session decides what
// should happen, this package makes it happen. Everything interesting is
// therefore testable without a socket.
package gateway

import (
	"context"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// The interfaces below are declared here, by the consumer, rather than beside
// their implementations. That is what lets the gateway be tested against
// in-memory fakes without the storage packages knowing this package exists.

// RegistrationRequest carries what a terminal presented at 0x0100.
type RegistrationRequest struct {
	Manufacturer string
	Model        string
	TerminalID   string
	Plate        string
	WireID       jtid.DeviceID808
}

// RegistrationResult is the provisioning decision.
type RegistrationResult struct {
	// Result is one of the jt808.Register* codes.
	Result uint8
	// AuthCode is issued when Result is jt808.RegisterOK.
	AuthCode string
}

// AuthRequest carries what a terminal presented at 0x0102.
type AuthRequest struct {
	AuthCode        string
	IMEI            string
	SoftwareVersion string
	WireID          jtid.DeviceID808
}

// AuthResult is the authentication decision.
type AuthResult struct {
	OK bool
	// Device is the canonical identity everything above the codec uses.
	Device jtid.CanonicalID
}

// Provisioner answers whether a terminal is known and whether its credential is
// valid.
//
// A terminal absent from provisioning is refused. On a protocol with no
// transport security this whitelist is the primary defence against rogue or
// spoofed devices, so it is a required dependency rather than an optional one.
type Provisioner interface {
	Register(ctx context.Context, req RegistrationRequest) (RegistrationResult, error)
	Authenticate(ctx context.Context, req AuthRequest) (AuthResult, error)
}

// SessionInfo is what the registry stores about a live session.
type SessionInfo struct {
	// GatewayID identifies the instance holding the socket. A command is
	// routed by looking this up and addressing that instance's stream.
	GatewayID string
	// WireID is the identity used to address the terminal on the wire, which
	// differs from the canonical identity.
	WireID jtid.DeviceID808
	// Version is the protocol revision negotiated for this session.
	Version jt808.Version
	// ConnectedAt is when the session authenticated.
	ConnectedAt time.Time
}

// Registry maps a device to the gateway instance holding its connection.
//
// Entries are leases: they expire, and they are removed on close rather than
// left to expire, because a rolling deploy that abandoned thousands of stale
// entries would misroute commands for the length of the TTL.
type Registry interface {
	Register(ctx context.Context, device jtid.CanonicalID, info SessionInfo, ttl time.Duration) error
	Refresh(ctx context.Context, device jtid.CanonicalID, ttl time.Duration) error
	Unregister(ctx context.Context, device jtid.CanonicalID) error
}

// DeviceEvent is a decoded domain event bound for the backbone.
type DeviceEvent struct {
	// Kind names the event; see the session.Event* constants.
	Kind string
	// Device is the partition key. Per-device ordering is a correctness
	// requirement, so this is never empty for a published event.
	Device jtid.CanonicalID
	// Msg is the decoded message the event derives from.
	Msg jt808.Message
	// OccurredAt is the terminal's own clock reading, which is data.
	OccurredAt time.Time
	// IngestedAt is the server receive time, which is authoritative.
	IngestedAt time.Time
	// GatewayID identifies the instance that decoded the frame.
	GatewayID string
}

// Publisher emits domain events.
//
// Publish must not block the caller indefinitely: it is called from the
// session loop, and a stalled backbone must degrade throughput rather than
// disconnect the fleet. Implementations buffer and apply an explicit
// drop-or-block policy.
type Publisher interface {
	Publish(ctx context.Context, ev DeviceEvent) error
}

// CommandSent reports that a command reached the socket, carrying the
// correlation key the terminal will echo back.
//
// The serial is only known at write time, which is why this is a separate
// notification rather than something the issuer could record itself.
type CommandSent struct {
	CommandID string
	Device    jtid.CanonicalID
	Serial    uint16
	Epoch     uint32
}

// CommandResult reports the outcome of a correlated command.
type CommandResult struct {
	CommandID string
	Device    jtid.CanonicalID
	Serial    uint16
	Epoch     uint32
	Result    uint8
	// Response is the terminal's answer for commands that return data rather
	// than only a result code.
	Response jt808.Body
	// AnswersMsgID names the command a serial-less reply answers. See
	// session.CompleteCommand for why this exists.
	AnswersMsgID jt808.MsgID
}

// CommandSink receives command progress so the issuing API can report it.
type CommandSink interface {
	// Sent is called once a command has been written to the terminal.
	Sent(ctx context.Context, ev CommandSent)
	// Complete is called when the command reaches a terminal state.
	Complete(ctx context.Context, res CommandResult)
}

// AttachmentAnnouncer registers what a terminal is about to upload for an
// active-safety alarm.
//
// The gateway and the attachment server are separate processes, so this is a
// store rather than a direct call. The manifest is short-lived state keyed by
// alarm identifier, which is exactly the shape the session registry already
// has, and any gateway must be able to announce for any attachment server.
type AttachmentAnnouncer interface {
	Announce(ctx context.Context, m AttachmentManifest) error
}

// AttachmentManifest is what a 0x1210 announced.
type AttachmentManifest struct {
	Device jtid.CanonicalID
	// Identifier is the alarm's identity, in its canonical string form. It is
	// the key the attachment server looks a manifest up by.
	Identifier string
	// AlarmNumber is the platform-side alarm number, when the terminal
	// supplies one.
	AlarmNumber string
	// Files is what the terminal said it would send.
	Files []AttachmentFile
	// AnnouncedAt is the server receive time.
	AnnouncedAt time.Time
}

// AttachmentFile is one file in a manifest.
type AttachmentFile struct {
	Name string
	Type uint8
	Size uint32
}

// WireLogger records raw frames for later promotion into test fixtures.
//
// A firmware quirk that was not recorded cannot be reproduced, and a truck in
// another state cannot be asked to resend the frame. Sampling keeps the volume
// affordable; see docs/04-operations/observability.md.
type WireLogger interface {
	Record(device jtid.DeviceID808, inbound bool, frame []byte, at time.Time)
}
