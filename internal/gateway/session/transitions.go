package session

import (
	"fmt"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// onFrame handles an inbound message.
func (m *Machine) onFrame(ev FrameReceived) []Action {
	m.lastSeen = ev.At
	h := ev.Msg.Header
	m.wire = h.DeviceID

	// The revision is fixed at the first frame. A terminal does not change
	// protocol version mid-connection, so an apparent change means we misframed
	// something — worth an anomaly rather than silent re-detection.
	switch {
	case m.version == jt808.VersionAuto || m.version == 0:
		m.version = h.Version
	case h.Version != m.version:
		return []Action{Anomaly{
			Kind:   "version-changed",
			Detail: fmt.Sprintf("session negotiated %s, frame declares %s", m.version, h.Version),
		}}
	}

	acts := []Action{SetTimer{ID: TimerIdle, After: m.cfg.IdleTimeout}}
	if m.state == StateActive {
		acts = append(acts, RefreshRegistry{Device: m.device, TTL: m.cfg.SessionTTL})
	}

	// A downlink identifier arriving on an inbound connection means either a
	// confused terminal or a misframed stream. Neither should be interpreted.
	if jt808.DirectionOf(h.MsgID) == jt808.Downlink {
		return append(acts, Anomaly{
			Kind:   "wrong-direction",
			Detail: h.MsgID.String(),
		})
	}

	// A sub-package fragment or an unrecognised identifier has no typed body.
	// Neither is an error: fragments are reassembled by the shell, and unknown
	// identifiers are counted and skipped because vendors invent them freely.
	if !ev.Msg.Decoded() {
		if h.Subpackage {
			return acts
		}
		return append(acts, Anomaly{Kind: "unknown-message", Detail: h.MsgID.String()})
	}

	return append(acts, m.dispatch(ev, h)...)
}

func (m *Machine) dispatch(ev FrameReceived, h jt808.Header) []Action {
	switch body := ev.Msg.Body.(type) {
	case *jt808.TerminalRegister:
		return m.onRegister(h, body)

	case *jt808.TerminalAuth:
		return m.onAuth(h, body)

	case *jt808.Heartbeat:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		return []Action{m.ack(h, jt808.ResultOK)}

	case *jt808.TerminalLogout:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		return []Action{
			m.ack(h, jt808.ResultOK),
			Publish{Kind: EventOffline, Device: m.device, Msg: ev.Msg, At: ev.At},
			Unregister{Device: m.device},
			Close{Reason: "logout"},
		}

	case *jt808.LocationReport:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		acts := []Action{
			m.ack(h, jt808.ResultOK),
			Publish{Kind: EventLocation, Device: m.device, Msg: ev.Msg, At: ev.At},
		}
		if body.Alarm != 0 {
			// An alarm is published on its own topic in addition to the
			// location stream. Alarms must never be shed under backpressure,
			// and a separate topic is what makes that policy expressible.
			acts = append(acts, Publish{Kind: EventAlarm, Device: m.device, Msg: ev.Msg, At: ev.At})
		}
		return acts

	case *jt808.BulkLocationUpload:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		return []Action{
			m.ack(h, jt808.ResultOK),
			Publish{Kind: EventLocation, Device: m.device, Msg: ev.Msg, At: ev.At},
		}

	case *jt808.LocationQueryResp:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		// Published and correlated: a position query is a command with an
		// answer, and the answer is also a position like any other.
		return append(m.answer(body.AckSerial, body),
			Publish{Kind: EventLocation, Device: m.device, Msg: ev.Msg, At: ev.At})

	case *jt808.TerminalGeneralResp:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		// The terminal is answering something we sent. Correlation is by the
		// serial it echoes, paired with the epoch current when we assigned it.
		return []Action{CompleteCommand{
			CommandID: m.commandFor(body.AckSerial),
			Serial:    body.AckSerial,
			Epoch:     m.epochFor(body.AckSerial),
			Result:    body.Result,
		}}

	case *jt808.MultimediaEvent, *jt808.MultimediaUpload:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		return []Action{
			m.ack(h, jt808.ResultOK),
			Publish{Kind: EventMultimedia, Device: m.device, Msg: ev.Msg, At: ev.At},
		}

	case *jt808.TransparentUp:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		return []Action{
			m.ack(h, jt808.ResultOK),
			Publish{Kind: EventPassthrough, Device: m.device, Msg: ev.Msg, At: ev.At},
		}

	case *jt808.AVAttributes:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		// What the terminal can encode. It carries no acknowledgement serial,
		// so it names the query it answers. Published too: whether a device
		// emits H.265 decides whether a browser can play its stream at all.
		return []Action{
			m.ack(h, jt808.ResultOK),
			m.answerUnserialised(jt808.MsgQueryAVAttributes, body),
			Publish{Kind: EventDeviceState, Device: m.device, Msg: ev.Msg, At: ev.At},
		}

	case *jt808.AVResourceList:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		return m.answer(body.AckSerial, body)

	case *jt808.FileUploadComplete:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		// A recording finished uploading. Published as multimedia, because
		// what arrived is a file and something has to know it is there.
		return append(m.answer(body.AckSerial, body),
			Publish{Kind: EventMultimedia, Device: m.device, Msg: ev.Msg, At: ev.At})

	case *jt808.AttachmentInfo:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		// The manifest for an active-safety alarm: what the terminal is about
		// to upload, announced on this connection before it opens a separate
		// one to the attachment server.
		//
		// Announcing is the whole point. The attachment server refuses a file
		// whose alarm was never announced — accepting one would mean storing
		// evidence with nothing to attach it to, and would let anything that
		// can reach that port write into object storage. Without this branch
		// the entire active-safety attachment path is dead.
		return []Action{
			m.ack(h, jt808.ResultOK),
			AnnounceAttachment{Device: m.device, Payload: body.Payload, At: ev.At},
			Publish{Kind: EventAttachment, Device: m.device, Msg: ev.Msg, At: ev.At},
		}

	case *jt808.AttachmentFileInfo, *jt808.AttachmentFileComplete:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		// These belong on the attachment connection, not this one. Some
		// firmware sends them here anyway; acknowledging beats refusing,
		// because a terminal that gets an "unsupported" for a file transfer
		// tends to retry the whole alarm.
		return []Action{
			m.ack(h, jt808.ResultOK),
			Anomaly{Kind: "attachment-message-on-control-connection", Detail: h.MsgID.String()},
		}

	case *jt808.QueryParamsResp:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		return m.answer(body.AckSerial, body)

	// A terminal asking for the time is answered from this frame's receive
	// time, which is the server clock and is authoritative. Handling it in the
	// machine rather than in the shell keeps the machine pure: the time is
	// already an input, carried on the event.
	case *jt808.QueryServerTime:
		return []Action{m.send(&jt808.QueryServerTimeResp{Time: ev.At}, "")}

	case *jt808.QueryAttributesResp:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		// Published as well as correlated: the firmware version and ICCID are
		// device state worth keeping, and a caller who asked is not the only
		// party that wants to know.
		return []Action{
			m.ack(h, jt808.ResultOK),
			m.answerUnserialised(jt808.MsgQueryAttributes, body),
			Publish{Kind: EventDeviceState, Device: m.device, Msg: ev.Msg, At: ev.At},
		}

	case *jt808.UpgradeResult:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		// The terminal reports this whenever the upgrade finishes, which may be
		// minutes later and on the far side of a reboot — so it is device
		// state first and a command reply second. If the command is somehow
		// still in flight it is completed; if it timed out long ago, the
		// published event is still the record that the upgrade happened.
		return []Action{
			m.ack(h, jt808.ResultOK),
			m.answerUnserialised(jt808.MsgUpgradePackage, body),
			Publish{Kind: EventDeviceState, Device: m.device, Msg: ev.Msg, At: ev.At},
		}

	case *jt808.DriverIdentity:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		// Personal data: a name, a licence number, an identity number. It is
		// published for storage and must never be logged above debug or become
		// a metric label. See invariants 13 and 14.
		//
		// A terminal sends this unprompted when a card goes in or comes out, so
		// the completion is opportunistic: usually there is no command waiting.
		return []Action{
			m.ack(h, jt808.ResultOK),
			m.answerUnserialised(jt808.MsgQueryDriverIdentity, body),
			Publish{Kind: EventDeviceState, Device: m.device, Msg: ev.Msg, At: ev.At},
		}

	case *jt808.CameraShotResp:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		// The identifiers are how the resulting image is fetched, so this is
		// published as well as returned: a snapshot triggered by a schedule has
		// no caller waiting on it.
		acts := m.answer(body.AckSerial, body)
		return append(acts, Publish{Kind: EventMultimedia, Device: m.device, Msg: ev.Msg, At: ev.At})

	case *jt808.StoredMediaQueryResp:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		return m.answer(body.AckSerial, body)

	case *jt808.QueryAreaOrRouteResp:
		if !m.requireActive() {
			return m.rejectUnauthenticated(h)
		}
		return []Action{
			m.ack(h, jt808.ResultOK),
			m.answerUnserialised(jt808.MsgQueryAreaOrRoute, body),
			Publish{Kind: EventDeviceState, Device: m.device, Msg: ev.Msg, At: ev.At},
		}

	default:
		return []Action{
			m.ack(h, jt808.ResultUnsupported),
			Anomaly{Kind: "unhandled-message", Detail: h.MsgID.String()},
		}
	}
}

// answer completes a correlated command and carries the terminal's reply back
// to whoever issued it.
//
// Without the body a query command returns a result code, which for "read this
// device's parameters" is the least useful half of the answer.
func (m *Machine) answer(ackSerial uint16, body jt808.Body) []Action {
	return []Action{CompleteCommand{
		CommandID: m.commandFor(ackSerial),
		Serial:    ackSerial,
		Epoch:     m.epochFor(ackSerial),
		Result:    resultOf(body),
		Response:  body,
	}}
}

// resultOf reads the outcome a reply carries, where it carries one.
//
// Hardcoding success here made a firmware write that failed complete as
// "acked, OK" — the operator sees a green tick, the fleet is on the old
// version, and the one byte the message exists to carry was discarded.
func resultOf(body jt808.Body) uint8 {
	switch b := body.(type) {
	case *jt808.UpgradeResult:
		if b.Result == jt808.UpgradeSuccess {
			return jt808.ResultOK
		}
		return jt808.ResultFailure
	case *jt808.CameraShotResp:
		if b.Result == jt808.ShotOK {
			return jt808.ResultOK
		}
		return jt808.ResultFailure
	case *jt808.FileUploadComplete:
		return b.Result
	case *jt808.DriverIdentity:
		// A card that could not be read is not a failed command: the terminal
		// answered correctly and the answer is "nobody is on duty".
		return jt808.ResultOK
	default:
		// A reply that carries no outcome is its own success — the platform
		// asked for data and received it.
		return jt808.ResultOK
	}
}

// answerUnserialised completes a command whose reply echoes no serial, by
// naming the command it answers. See [CompleteCommand.AnswersMsgID].
func (m *Machine) answerUnserialised(query jt808.MsgID, body jt808.Body) Action {
	return CompleteCommand{
		Result:       resultOf(body),
		Response:     body,
		AnswersMsgID: query,
	}
}

func (m *Machine) onRegister(h jt808.Header, body *jt808.TerminalRegister) []Action {
	if m.state == StateActive {
		// Re-registration on a live session is unusual but legitimate after a
		// factory reset. Treat it as a fresh registration rather than refusing.
		m.state = StateConnected
	}
	m.state = StateRegistering
	m.pendingRegSerial = h.Serial
	return []Action{ResolveRegistration{
		Serial:       h.Serial,
		Manufacturer: body.Manufacturer,
		Model:        body.Model,
		TerminalID:   body.TerminalID,
		Plate:        body.Plate,
		WireID:       h.DeviceID,
	}}
}

func (m *Machine) onRegistrationResolved(ev RegistrationResolved) []Action {
	if m.state != StateRegistering {
		return []Action{Anomaly{Kind: "unexpected-registration-result", Detail: m.state.String()}}
	}
	m.state = StateConnected
	m.authCode = ev.AuthCode

	resp := &jt808.TerminalRegisterResp{
		AckSerial: m.pendingRegSerial,
		Result:    ev.Result,
		AuthCode:  ev.AuthCode,
	}
	acts := []Action{m.send(resp, "")}
	if ev.Result != jt808.RegisterOK {
		// An unprovisioned terminal is turned away rather than left holding a
		// socket. The whitelist is the primary defence available on a protocol
		// with no transport security.
		acts = append(acts,
			Anomaly{Kind: "registration-rejected", Detail: fmt.Sprintf("result=%d", ev.Result)},
			Close{Reason: "registration-rejected"})
	}
	return acts
}

func (m *Machine) onAuth(h jt808.Header, body *jt808.TerminalAuth) []Action {
	m.state = StateAuthenticating
	m.pendingAuthSerial = h.Serial
	return []Action{ResolveAuth{
		Serial:          h.Serial,
		AuthCode:        body.AuthCode,
		IMEI:            body.IMEI,
		SoftwareVersion: body.SoftwareVersion,
		WireID:          h.DeviceID,
	}}
}

func (m *Machine) onAuthResolved(ev AuthResolved) []Action {
	if m.state != StateAuthenticating {
		return []Action{Anomaly{Kind: "unexpected-auth-result", Detail: m.state.String()}}
	}

	if !ev.OK {
		m.state = StateConnected
		return []Action{
			m.send(&jt808.PlatformGeneralResp{
				AckSerial: m.pendingAuthSerial,
				AckMsgID:  jt808.MsgTerminalAuth,
				Result:    jt808.ResultFailure,
			}, ""),
			Anomaly{Kind: "auth-failed", Detail: ""},
			Close{Reason: "auth-failed"},
		}
	}

	m.state = StateActive
	m.device = ev.Device
	return []Action{
		m.send(&jt808.PlatformGeneralResp{
			AckSerial: m.pendingAuthSerial,
			AckMsgID:  jt808.MsgTerminalAuth,
			Result:    jt808.ResultOK,
		}, ""),
		CancelTimer{ID: TimerRegistrationDeadline},
		Register{Device: ev.Device, WireID: m.wire, TTL: m.cfg.SessionTTL},
		Publish{Kind: EventOnline, Device: ev.Device},
		SetTimer{ID: TimerIdle, After: m.cfg.IdleTimeout},
	}
}

func (m *Machine) onDownlink(ev DownlinkRequested) []Action {
	if m.state != StateActive {
		// Refusing rather than queueing is deliberate: a command issued to a
		// session that is not authenticated has no addressee, and silently
		// holding it would make the API report a pending command that can
		// never complete.
		return []Action{CompleteCommand{
			CommandID: ev.CommandID,
			Result:    jt808.ResultFailure,
		}}
	}
	return []Action{m.send(ev.Body, ev.CommandID)}
}

func (m *Machine) onTimer(ev TimerFired) []Action {
	switch ev.ID {
	case TimerIdle:
		acts := []Action{Anomaly{Kind: "idle-timeout", Detail: ""}}
		if m.device != "" {
			acts = append(acts,
				Publish{Kind: EventOffline, Device: m.device, At: ev.At},
				Unregister{Device: m.device})
		}
		m.state = StateClosed
		return append(acts, Close{Reason: "idle-timeout"})

	case TimerRegistrationDeadline:
		if m.state == StateActive {
			return nil
		}
		m.state = StateClosed
		return []Action{
			Anomaly{Kind: "registration-timeout", Detail: m.state.String()},
			Close{Reason: "registration-timeout"},
		}

	case TimerDrainDeadline:
		return m.finishDrain()

	default:
		return []Action{Anomaly{Kind: "unknown-timer", Detail: ev.ID.String()}}
	}
}

func (m *Machine) onPeerClosed(_ PeerClosed) []Action {
	prev := m.state
	m.state = StateClosed
	if prev != StateActive || m.device == "" {
		return nil
	}
	return []Action{
		Publish{Kind: EventOffline, Device: m.device, At: m.lastSeen},
		Unregister{Device: m.device},
	}
}

func (m *Machine) onDrain(ev DrainRequested) []Action {
	if m.state == StateDraining || m.state == StateClosed {
		return nil
	}
	m.state = StateDraining
	// The registry entry goes immediately, not at the deadline: a draining
	// instance must stop receiving new commands even while it finishes the ones
	// already in flight.
	acts := []Action{SetTimer{ID: TimerDrainDeadline, After: ev.Grace}}
	if m.device != "" {
		acts = append(acts, Unregister{Device: m.device})
	}
	return acts
}

func (m *Machine) finishDrain() []Action {
	m.state = StateClosed
	if m.device == "" {
		return []Action{Close{Reason: "drained"}}
	}
	return []Action{
		Publish{Kind: EventOffline, Device: m.device, At: m.lastSeen},
		Close{Reason: "drained"},
	}
}

// requireActive reports whether the session has authenticated.
func (m *Machine) requireActive() bool { return m.state == StateActive }

// rejectUnauthenticated answers a terminal that skipped authentication.
//
// Some firmware reconnects and resumes reporting without re-authenticating.
// Answering with a failure prompts a well-behaved terminal to re-register,
// while a silent drop would leave it retrying forever.
func (m *Machine) rejectUnauthenticated(h jt808.Header) []Action {
	return []Action{
		m.ack(h, jt808.ResultFailure),
		Anomaly{Kind: "unauthenticated", Detail: h.MsgID.String()},
	}
}

// ack builds the platform general response to an inbound message.
func (m *Machine) ack(h jt808.Header, result uint8) Action {
	return m.send(&jt808.PlatformGeneralResp{
		AckSerial: h.Serial,
		AckMsgID:  h.MsgID,
		Result:    result,
	}, "")
}

// send allocates a serial and builds a Send action.
func (m *Machine) send(body jt808.Body, commandID string) Action {
	serial := m.nextSerial()
	if commandID != "" {
		// Remember which command this serial belongs to, so the reply can name
		// it. A terminal answers with a serial and nothing else; without this
		// the completion is anonymous and anything downstream that keys on the
		// command — the audit trail, the instance waiting on the outcome — has
		// only the serial to go on, and a serial is meaningless outside this
		// one connection.
		m.outstanding[serial%outstandingSlots] = outstandingCommand{
			serial: serial, id: commandID, valid: true,
		}
	}
	return Send{
		Body:      body,
		Serial:    serial,
		Epoch:     m.epoch,
		CommandID: commandID,
	}
}

// commandFor returns the command a serial was issued for, if this connection
// still remembers it.
func (m *Machine) commandFor(serial uint16) string {
	slot := m.outstanding[serial%outstandingSlots]
	if slot.valid && slot.serial == serial {
		return slot.id
	}
	return ""
}

// epochFor returns the epoch a serial was most likely issued under.
//
// A terminal answers a message we sent recently, so a serial above the current
// counter belongs to the previous epoch — the counter has wrapped since. This
// is what stops a reply being matched to a command 65,536 messages older.
func (m *Machine) epochFor(serial uint16) uint32 {
	if serial > m.serial && m.epoch > 0 {
		return m.epoch - 1
	}
	return m.epoch
}
