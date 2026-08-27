// Package session holds the terminal session state machine.
//
// The machine is pure: Step maps an Event and the current state onto a new
// state and a list of Actions, performing no I/O, holding no clock, and
// touching no socket. Actions are values describing what should happen, not
// calls that make it happen; a thin shell in the parent package executes them.
//
// That split is what makes the interesting behaviour — registration, authentication,
// heartbeat expiry, duplicate login, drain, malformed-frame policy — testable as
// a table of (state, event) to actions, in microseconds, with no goroutines and
// no sleeps. Collapsing it by having the machine call the Kafka producer or the
// socket directly would convert the whole suite to timing-dependent tests.
package session

import (
	"fmt"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// State is the lifecycle position of a terminal session.
type State uint8

// Session states.
const (
	// StateConnected is a fresh connection that has not identified itself.
	StateConnected State = iota
	// StateRegistering is awaiting a provisioning lookup for a 0x0100.
	StateRegistering
	// StateAuthenticating is awaiting an authentication decision for a 0x0102.
	StateAuthenticating
	// StateActive is authenticated and exchanging traffic.
	StateActive
	// StateDraining is shutting down; existing work finishes, nothing new starts.
	StateDraining
	// StateClosed is terminal.
	StateClosed
)

// String implements fmt.Stringer.
func (s State) String() string {
	switch s {
	case StateConnected:
		return "connected"
	case StateRegistering:
		return "registering"
	case StateAuthenticating:
		return "authenticating"
	case StateActive:
		return "active"
	case StateDraining:
		return "draining"
	case StateClosed:
		return "closed"
	default:
		return fmt.Sprintf("state(%d)", uint8(s))
	}
}

// TimerID names a timer the shell maintains on the machine's behalf.
type TimerID uint8

// Timers.
const (
	// TimerIdle fires when nothing has been received for the idle window. A
	// terminal that has gone silent without closing its TCP connection is
	// common enough — a half-open connection after a tunnel drops — that this
	// is the primary offline signal rather than a backstop.
	TimerIdle TimerID = iota
	// TimerRegistrationDeadline fires when a connection has not identified
	// itself in time, which bounds how long an unauthenticated socket may hold
	// resources.
	TimerRegistrationDeadline
	// TimerDrainDeadline fires when a draining session must be closed.
	TimerDrainDeadline
)

// String implements fmt.Stringer.
func (t TimerID) String() string {
	switch t {
	case TimerIdle:
		return "idle"
	case TimerRegistrationDeadline:
		return "registration-deadline"
	case TimerDrainDeadline:
		return "drain-deadline"
	default:
		return fmt.Sprintf("timer(%d)", uint8(t))
	}
}

// Config parameterises a machine. The durations are held here rather than read
// from a clock so that the machine stays pure and tests can choose them freely.
type Config struct {
	// IdleTimeout is how long a session may receive nothing before it is
	// closed. It should comfortably exceed the terminal's heartbeat interval.
	IdleTimeout time.Duration
	// RegistrationTimeout bounds how long an unidentified connection may live.
	RegistrationTimeout time.Duration
	// SessionTTL is the registry lease refreshed on each inbound frame.
	SessionTTL time.Duration
	// Version pins the protocol revision, or VersionAuto to detect it.
	Version jt808.Version
}

// DefaultConfig is sized for a fleet reporting every 10s and heartbeating
// every 30s.
var DefaultConfig = Config{
	IdleTimeout:         90 * time.Second,
	RegistrationTimeout: 30 * time.Second,
	SessionTTL:          90 * time.Second,
	Version:             jt808.VersionAuto,
}

// Machine is a terminal session state machine.
//
// It is owned by exactly one goroutine — the connection's read loop — and is
// not safe for concurrent use.
// outstandingSlots bounds what a connection remembers about the commands it
// has sent.
//
// A fixed ring indexed by the low bits of the serial, like the reassembly and
// acknowledgement tables elsewhere: platform-issued commands outstanding on one
// connection are few, serials are sequential, and overwriting a slot means the
// command 64 serials ago was never answered and its identity is worth nothing.
// Nothing to evict, nothing to leak.
const outstandingSlots = 64

type outstandingCommand struct {
	serial uint16
	id     string
	valid  bool
}

// Machine is a terminal session state machine.
//
// It is owned by exactly one goroutine — the connection's read loop — and is
// not safe for concurrent use.
type Machine struct {
	// outstanding maps recent serials back to the commands they carried.
	outstanding [outstandingSlots]outstandingCommand

	cfg Config

	state  State
	device jtid.CanonicalID
	// wire is the identity as it appears in the header, retained separately
	// because it is what addresses the terminal, while device is what the rest
	// of the platform uses.
	wire    jtid.DeviceID808
	version jt808.Version

	// serial counts platform-to-terminal messages. It is 16-bit and wraps, so
	// epoch increments on each wrap; correlation keys combine the two.
	serial uint16
	epoch  uint32

	authCode string
	lastSeen time.Time
	// pendingAuth holds the credentials from a 0x0102 while the decision is
	// outstanding, so the reply can be built once it arrives.
	pendingAuthSerial uint16
	pendingRegSerial  uint16
}

// New returns a machine in StateConnected.
func New(cfg Config) *Machine {
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = DefaultConfig.IdleTimeout
	}
	if cfg.RegistrationTimeout <= 0 {
		cfg.RegistrationTimeout = DefaultConfig.RegistrationTimeout
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = DefaultConfig.SessionTTL
	}
	return &Machine{cfg: cfg, state: StateConnected, version: cfg.Version}
}

// State returns the current lifecycle position.
func (m *Machine) State() State { return m.state }

// Device returns the canonical identity, empty until authentication succeeds.
func (m *Machine) Device() jtid.CanonicalID { return m.device }

// WireID returns the identity as it appears in message headers.
func (m *Machine) WireID() jtid.DeviceID808 { return m.wire }

// Version returns the protocol revision resolved for this session.
func (m *Machine) Version() jt808.Version { return m.version }

// LastSeen returns when the last inbound frame arrived.
func (m *Machine) LastSeen() time.Time { return m.lastSeen }

// Epoch returns the serial wrap counter. Correlation keys must include it:
// serials are 16-bit, so on a long-lived connection the same value recurs every
// 65,536 messages and would otherwise alias one command onto another's reply.
func (m *Machine) Epoch() uint32 { return m.epoch }

// nextSerial allocates the next platform-to-terminal serial, advancing the
// epoch on wrap.
func (m *Machine) nextSerial() uint16 {
	s := m.serial
	m.serial++
	if m.serial == 0 {
		m.epoch++
	}
	return s
}

// Start returns the actions that must run before the first event, namely the
// registration deadline that bounds an unidentified connection's lifetime.
func (m *Machine) Start() []Action {
	return []Action{SetTimer{ID: TimerRegistrationDeadline, After: m.cfg.RegistrationTimeout}}
}

// Step applies one event and returns the actions it produces.
//
// It never returns an error: a malformed or unexpected input is a normal
// condition on this protocol, and the response is an Action — an anomaly to
// count, a rejection to send, or a close — rather than an error for the caller
// to interpret.
func (m *Machine) Step(e Event) []Action {
	if m.state == StateClosed {
		return nil
	}

	switch ev := e.(type) {
	case FrameReceived:
		return m.onFrame(ev)
	case RegistrationResolved:
		return m.onRegistrationResolved(ev)
	case AuthResolved:
		return m.onAuthResolved(ev)
	case DownlinkRequested:
		return m.onDownlink(ev)
	case TimerFired:
		return m.onTimer(ev)
	case PeerClosed:
		return m.onPeerClosed(ev)
	case DrainRequested:
		return m.onDrain(ev)
	default:
		return []Action{Anomaly{Kind: "unknown-event", Detail: fmt.Sprintf("%T", e)}}
	}
}
