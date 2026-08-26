// Package command dispatches platform-issued messages to terminals and
// correlates their acknowledgements.
//
// Two things make this harder than it looks. The connection lives on one
// gateway instance while the request arrives at another, so delivery is a
// lookup followed by a routed hand-off. And JT/T 808 serial numbers are 16-bit
// and wrap, so a correlation key built from the serial alone would match a
// reply to a command 65,536 messages older.
package command

import (
	"errors"
	"fmt"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// State is where a command has got to.
type State uint8

// Command lifecycle. The progression is Pending to Sent to one terminal state.
const (
	// StatePending means accepted and persisted, not yet on the wire.
	StatePending State = iota
	// StateSent means written to the terminal's socket, awaiting acknowledgement.
	StateSent
	// StateAcked means the terminal answered, whatever the answer was. Check
	// Result to learn whether it complied.
	StateAcked
	// StateTimedOut means no acknowledgement arrived in time.
	//
	// Deliberately distinct from StateFailed: a timeout means the outcome is
	// unknown, not that the command failed. A terminal that reboots on command
	// cannot acknowledge having rebooted.
	StateTimedOut
	// StateFailed means dispatch could not happen — the device was offline, or
	// the write queue was full.
	StateFailed
	// StateExpired means the command was still pending when its deadline
	// passed without ever reaching a socket.
	StateExpired
)

// String implements fmt.Stringer.
func (s State) String() string {
	switch s {
	case StatePending:
		return "pending"
	case StateSent:
		return "sent"
	case StateAcked:
		return "acked"
	case StateTimedOut:
		return "timed-out"
	case StateFailed:
		return "failed"
	case StateExpired:
		return "expired"
	default:
		return fmt.Sprintf("state(%d)", uint8(s))
	}
}

// Terminal reports whether no further transition is possible.
func (s State) Terminal() bool {
	return s == StateAcked || s == StateTimedOut || s == StateFailed || s == StateExpired
}

// Source records who issued a command. It is a small fixed set so it is safe as
// a metric label.
type Source string

// Command sources.
const (
	SourceAPI        Source = "api"
	SourceConsole    Source = "console"
	SourceSMS        Source = "sms"
	SourceAutomation Source = "automation"
)

// Dispatch errors.
var (
	// ErrDeviceOffline means the registry holds no live session for the device.
	ErrDeviceOffline = errors.New("command: device is not connected")
	// ErrUnroutable means the device is connected to an instance this one
	// cannot reach.
	ErrUnroutable = errors.New("command: no route to the owning gateway")
	// ErrNotFound means no command exists with that identifier.
	ErrNotFound = errors.New("command: not found")
)

// Command is one platform-issued message and its lifecycle.
type Command struct {
	// ID is assigned at acceptance and is how callers track the command.
	ID string
	// Device is the addressee.
	Device jtid.CanonicalID
	// MsgID is the message being sent.
	MsgID jt808.MsgID
	// Body is the message. It is not retained after the command reaches a
	// terminal state.
	Body jt808.Body
	// Source records who asked.
	Source Source
	// State is the current lifecycle position.
	State State
	// Result is the terminal's result code, valid once State is StateAcked.
	Result uint8
	// Response is what the terminal answered with, for commands that return
	// data. Nil for a command answered by a bare general response.
	Response jt808.Body
	// GatewayID is the instance that held the connection at dispatch.
	GatewayID string
	// Serial and Epoch are the correlation key assigned when the message was
	// written. Epoch is what keeps a reply from matching a much older command.
	Serial uint16
	Epoch  uint32

	// Destructive marks a command that loses state or interrupts service.
	// These are never retried automatically: resending "format SD card"
	// because an acknowledgement was slow is a support incident.
	Destructive bool

	IssuedAt    time.Time
	SentAt      time.Time
	CompletedAt time.Time
	// Deadline is when an unacknowledged command is given up on.
	Deadline time.Time
	// Err records why a command failed, for the audit trail.
	Err string
}

// Pending reports whether the command may still transition.
func (c *Command) Pending() bool { return !c.State.Terminal() }

// Latency reports how long the command took to complete.
func (c *Command) Latency() time.Duration {
	if c.CompletedAt.IsZero() || c.IssuedAt.IsZero() {
		return 0
	}
	return c.CompletedAt.Sub(c.IssuedAt)
}

// OK reports whether the terminal acknowledged and complied.
func (c *Command) OK() bool { return c.State == StateAcked && c.Result == jt808.ResultOK }

// correlationKey identifies an in-flight command by what the terminal will echo.
//
// The epoch is the load-bearing part. Serials are 16-bit and a busy connection
// exhausts them in hours; without the epoch a reply would resolve whichever
// command happened to share its serial.
type correlationKey struct {
	device jtid.CanonicalID
	serial uint16
	epoch  uint32
}

// IsDestructive reports whether a message loses state or interrupts service.
//
// Used to decide retry policy, so it is deliberately conservative: anything
// whose effect cannot be undone by sending it again counts.
func IsDestructive(body jt808.Body) bool {
	// A body that knows it is destructive says so. Asking beats a type switch
	// here: the alternative is a list in this package that has to be extended
	// every time a message is added, and the failure mode of forgetting is a
	// fleet-wide "format SD card" that skipped its confirmation.
	if d, ok := body.(interface{ Destructive() bool }); ok {
		return d.Destructive()
	}

	switch b := body.(type) {
	case *jt808.SetParams:
		// Changing the server address can strand a device permanently if it is
		// wrong, which is as destructive as it gets in this system.
		for _, p := range b.Params {
			if p.ID == jt808.ParamMainServerAddr || p.ID == jt808.ParamBackupServerAddr {
				return true
			}
		}
		return false
	default:
		return false
	}
}
