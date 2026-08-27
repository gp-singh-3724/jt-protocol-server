package gateway

import (
	"context"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway/session"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtsatl"
)

// execute performs the actions a machine step produced.
//
// Actions run in order. Anything that could block on a remote system —
// provisioning, the registry, the backbone — is either bounded or handed to a
// goroutine that feeds its result back as an event, so that a slow dependency
// degrades throughput rather than stalling the session.
func (c *Conn) execute(ctx context.Context, acts []session.Action) {
	for _, act := range acts {
		switch a := act.(type) {
		case session.Send:
			c.doSend(ctx, a)

		case session.SetTimer:
			c.doSetTimer(a)

		case session.CancelTimer:
			if t, ok := c.timers[a.ID]; ok {
				t.Stop()
				delete(c.timers, a.ID)
			}

		case session.ResolveRegistration:
			c.resolveRegistration(ctx, a)

		case session.ResolveAuth:
			c.resolveAuth(ctx, a)

		case session.Register:
			c.doRegister(ctx, a)

		case session.RefreshRegistry:
			c.doRefresh(ctx, a)

		case session.Unregister:
			//nolint:contextcheck // deliberately detached: see doUnregister
			c.doUnregister(a)

		case session.Publish:
			c.doPublish(ctx, a)

		case session.CompleteCommand:
			c.doComplete(ctx, a)

		case session.AnnounceAttachment:
			c.doAnnounce(ctx, a)

		case session.Anomaly:
			c.srv.metrics.anomaly(a.Kind)
			c.log.Debug("protocol anomaly", "kind", a.Kind, "detail", a.Detail)

		case session.Close:
			c.shutdown(a.Reason)
		}
	}
}

func (c *Conn) doSend(ctx context.Context, a session.Send) {
	h := jt808.Header{
		Version:  c.machine.Version(),
		DeviceID: c.machine.WireID(),
		Serial:   a.Serial,
	}
	if h.Version == jt808.VersionAuto {
		h.Version = jt808.Version2019
	}

	frame, err := jt808.EncodeFrame(nil, h, a.Body, jt808.Options{Version: h.Version})
	if err != nil {
		c.srv.metrics.encodeError()
		c.log.Error("encode failed", "msg", a.Body.MsgID().String(), "err", err)
		return
	}

	if c.srv.wirelog != nil {
		c.srv.wirelog.Record(h.DeviceID, false, frame, c.srv.now())
	}

	if a.CommandID != "" && c.srv.commands != nil {
		// Reported before the write is attempted: the correlation entry must
		// exist before any acknowledgement could arrive, and on a fast local
		// link the reply can beat a deferred notification.
		c.srv.commands.Sent(ctx, CommandSent{
			CommandID: a.CommandID,
			Device:    c.machine.Device(),
			Serial:    a.Serial,
			Epoch:     a.Epoch,
		})
	}

	if err := c.enqueue(frame); err != nil {
		// A command that could not be queued is failed immediately rather than
		// left pending: the API must not report a command as in flight when
		// nothing was written.
		if a.CommandID != "" {
			c.doComplete(ctx, session.CompleteCommand{
				CommandID: a.CommandID,
				Serial:    a.Serial,
				Epoch:     a.Epoch,
				Result:    jt808.ResultFailure,
			})
		}
		c.log.Debug("send dropped", "msg", a.Body.MsgID().String(), "err", err)
	}
}

func (c *Conn) doSetTimer(a session.SetTimer) {
	if t, ok := c.timers[a.ID]; ok {
		t.Stop()
	}
	id := a.ID
	c.timers[id] = time.AfterFunc(a.After, func() {
		c.emit(session.TimerFired{ID: id, At: c.srv.now()})
	})
}

// resolveRegistration performs the provisioning lookup off the session loop and
// feeds the answer back as an event. Blocking here would stall every other
// event for this connection behind a database round trip.
func (c *Conn) resolveRegistration(ctx context.Context, a session.ResolveRegistration) {
	go func() {
		res, err := c.srv.provisioner.Register(ctx, RegistrationRequest{
			Manufacturer: a.Manufacturer,
			Model:        a.Model,
			TerminalID:   a.TerminalID,
			Plate:        a.Plate,
			WireID:       a.WireID,
		})
		if err != nil {
			c.log.Error("provisioning lookup failed", "err", err)
			// A lookup failure is not a rejection: refusing the terminal
			// outright would turn a database blip into a fleet-wide outage as
			// every device reconnected and was told it does not exist.
			c.shutdown("provisioning-unavailable")
			return
		}
		c.emit(session.RegistrationResolved{Result: res.Result, AuthCode: res.AuthCode})
	}()
}

func (c *Conn) resolveAuth(ctx context.Context, a session.ResolveAuth) {
	go func() {
		res, err := c.srv.provisioner.Authenticate(ctx, AuthRequest{
			AuthCode:        a.AuthCode,
			IMEI:            a.IMEI,
			SoftwareVersion: a.SoftwareVersion,
			WireID:          a.WireID,
		})
		if err != nil {
			c.log.Error("authentication failed", "err", err)
			c.shutdown("provisioning-unavailable")
			return
		}
		c.emit(session.AuthResolved{OK: res.OK, Device: res.Device})
	}()
}

func (c *Conn) doRegister(ctx context.Context, a session.Register) {
	info := SessionInfo{
		GatewayID:   c.srv.ID(),
		WireID:      a.WireID,
		Version:     c.machine.Version(),
		ConnectedAt: c.srv.now(),
	}
	if err := c.srv.registry.Register(ctx, a.Device, info, a.TTL); err != nil {
		c.log.Error("registry write failed", "err", err)
		// Without a registry entry no command can reach this device, so the
		// session is not usable. Closing prompts a reconnect, which is more
		// honest than holding a connection nobody can address.
		c.shutdown("registry-unavailable")
		return
	}
	// The registry says which instance holds the socket; this map says which
	// connection on this instance. Both are needed to deliver a command.
	c.srv.track(a.Device, c)
	c.srv.metrics.sessionOpened()
}

func (c *Conn) doRefresh(ctx context.Context, a session.RefreshRegistry) {
	if a.Device == "" {
		return
	}
	// A failed refresh is tolerable: the lease still has time left, and the
	// next inbound frame will try again.
	if err := c.srv.registry.Refresh(ctx, a.Device, a.TTL); err != nil {
		c.log.Debug("registry refresh failed", "err", err)
	}
}

// doUnregister removes the registry entry on a background context.
//
// It deliberately does not use the session context: by the time this runs the
// session is usually shutting down and that context is already cancelled, which
// would leave the entry behind for the length of its TTL.
func (c *Conn) doUnregister(a session.Unregister) {
	if a.Device == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), c.srv.cfg.ShutdownTimeout)
	defer cancel()
	if err := c.srv.registry.Unregister(ctx, a.Device); err != nil {
		c.log.Error("registry cleanup failed", "err", err)
	}
	c.srv.metrics.sessionClosed()
}

func (c *Conn) doPublish(ctx context.Context, a session.Publish) {
	if a.Device == "" {
		// Publishing without a partition key would break per-device ordering,
		// which is a correctness requirement rather than a nicety.
		c.srv.metrics.anomaly("publish-without-device")
		return
	}
	ev := DeviceEvent{
		Kind:       a.Kind,
		Device:     a.Device,
		Msg:        a.Msg,
		IngestedAt: a.At,
		GatewayID:  c.srv.ID(),
	}
	if ev.IngestedAt.IsZero() {
		ev.IngestedAt = c.srv.now()
	}
	// The terminal's own clock reading, where the message carries one. It is
	// data, never truth — invariant 10 — but a device-state row written with a
	// zero occurred_at claims the driver's shift began in the year 1, which is
	// worse than having no column at all because it looks like an answer.
	//
	// A message with no timestamp of its own leaves this zero deliberately;
	// consumers must read IngestedAt for those.
	switch body := a.Msg.Body.(type) {
	case *jt808.LocationReport:
		ev.OccurredAt = body.Time
	case *jt808.LocationQueryResp:
		ev.OccurredAt = body.Location.Time
	case *jt808.DriverIdentity:
		ev.OccurredAt = body.At
	case *jt808.StoredMediaQueryResp:
		if len(body.Items) > 0 {
			ev.OccurredAt = body.Items[0].Location.Time
		}
	case *jt808.MultimediaUpload:
		ev.OccurredAt = body.Location.Time
	}

	if err := c.srv.publisher.Publish(ctx, ev); err != nil {
		c.srv.metrics.publishFailed(a.Kind)
		c.log.Warn("publish failed", "kind", a.Kind, "err", err)
	}
}

// maxAnnouncedFiles bounds a manifest.
//
// A terminal announcing ten thousand files for one alarm is either broken or
// hostile, and the attachment server would reserve budget for all of them.
const maxAnnouncedFiles = 32

func (c *Conn) doAnnounce(ctx context.Context, a session.AnnounceAttachment) {
	if c.srv.announcer == nil {
		// No attachment server configured. The manifest was published either
		// way, so the alarm is recorded; only the files have nowhere to go.
		c.log.Debug("attachment announced with no attachment server configured")
		return
	}

	info, err := jtsatl.DecodeAttachmentInfo(a.Payload, maxAnnouncedFiles)
	if err != nil {
		c.srv.metrics.anomaly("undecodable-attachment-manifest")
		c.log.Warn("undecodable attachment manifest", "err", err)
		return
	}

	files := make([]AttachmentFile, 0, len(info.Files))
	for _, f := range info.Files {
		files = append(files, AttachmentFile{Name: f.Name, Type: f.Type, Size: f.Size})
	}

	if err := c.srv.announcer.Announce(ctx, AttachmentManifest{
		Device:      a.Device,
		Identifier:  info.Identifier.String(),
		AlarmNumber: info.AlarmNumber,
		Files:       files,
		AnnouncedAt: a.At,
	}); err != nil {
		c.srv.metrics.anomaly("attachment-announce-failed")
		// Warn rather than error: the terminal will retry the upload, and the
		// alarm itself is already published.
		c.log.Warn("attachment announce failed", "err", err)
	}
}

func (c *Conn) doComplete(ctx context.Context, a session.CompleteCommand) {
	if c.srv.commands == nil {
		return
	}
	c.srv.commands.Complete(ctx, CommandResult{
		CommandID: a.CommandID,
		Device:    c.machine.Device(),
		Serial:    a.Serial,
		Epoch:     a.Epoch,
		Result:    a.Result,
		Response:  a.Response,

		AnswersMsgID: a.AnswersMsgID,
	})
}

// Deliver hands a platform-issued command to this connection. It is safe to
// call from another goroutine — the command becomes an event and is stepped by
// the session loop like anything else.
func (c *Conn) Deliver(commandID string, body jt808.Body) bool {
	return c.emit(session.DownlinkRequested{CommandID: commandID, Body: body})
}
