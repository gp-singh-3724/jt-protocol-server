package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// commandRequest is what the console posts to issue a command.
type commandRequest struct {
	// Type names the command; see buildCommand for the accepted set.
	Type string `json:"type"`
	// Args carries per-command parameters.
	Args map[string]any `json:"args,omitempty"`
	// Confirm must be true for a destructive command.
	//
	// A reboot or a card format cannot be recalled, and a terminal that
	// reboots cannot acknowledge having rebooted — so the gate is here, at the
	// point where a human decided, rather than deeper down where it would be
	// an assertion about a caller nobody can see.
	Confirm bool `json:"confirm"`
	// Wait blocks until the command reaches a terminal state.
	Wait bool `json:"wait"`
	// DryRun returns the exact bytes that would go on the wire without
	// sending them. This is what lets an operator see a command before
	// committing to it.
	DryRun bool `json:"dry_run"`
}

func (s *Server) handleIssueCommand(w http.ResponseWriter, r *http.Request) {
	var req commandRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	device := jtid.CanonicalID(r.PathValue("imei"))
	body, err := s.buildCommandFor(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	destructive := command.IsDestructive(body)

	// The dry run is checked before the confirmation gate, deliberately.
	// Inspecting a command is how somebody decides whether to confirm it, so
	// requiring confirmation first would invert the whole point. A dry run
	// sends nothing, so it needs no confirmation.
	//
	// It renders the frame exactly as it would go on the wire, so what an
	// operator inspects is the thing that would be sent rather than a
	// description of it.
	if req.DryRun {
		frame, err := jt808.EncodeFrame(nil, jt808.Header{
			Version: jt808.Version2019, DeviceID: jtid.DeviceID808(device),
		}, body, jt808.Options{Version: jt808.Version2019})
		if err != nil {
			writeError(w, http.StatusBadRequest, "cannot encode: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"dry_run":     true,
			"msg_id":      body.MsgID().String(),
			"destructive": destructive,
			"hex":         hexString(frame),
			"bytes":       len(frame),
		})
		return
	}

	// Everything below this point sends something, and needs somewhere to send
	// it. The dry run above deliberately does not: previewing bytes is useful
	// while the platform is half-wired, and it is exactly when an operator is
	// most likely to want to check what a command would do.
	if s.opts.Commands == nil {
		writeError(w, http.StatusServiceUnavailable, "no command dispatcher configured")
		return
	}

	if destructive && !req.Confirm {
		writeJSON(w, http.StatusPreconditionRequired, map[string]any{
			"error":       "this command is destructive and requires confirmation",
			"destructive": true,
			"command":     req.Type,
			"hint":        "post with dry_run to see the exact bytes first",
		})
		return
	}

	cmd, err := s.opts.Commands.Send(r.Context(), device, body, command.SourceConsole)
	if err != nil {
		if errors.Is(err, command.ErrDeviceOffline) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": "device is not connected", "command_id": cmd.ID,
			})
			return
		}
		s.log.Warn("command dispatch failed", "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error": err.Error(), "command_id": cmd.ID,
		})
		return
	}

	s.log.Info("command issued",
		"command", cmd.ID, "type", req.Type, "by", callerIdentity(r), "destructive", destructive)

	if !req.Wait {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"command_id": cmd.ID, "state": cmd.State.String(), "destructive": destructive,
		})
		return
	}

	waitCtx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	done, err := s.opts.Commands.Wait(waitCtx, cmd.ID)
	if err != nil {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"command_id": cmd.ID, "state": "pending",
			"note": "still in flight; poll the audit trail for the outcome",
		})
		return
	}
	out := map[string]any{
		"command_id": done.ID, "state": done.State.String(),
		"result": done.Result, "ok": done.OK(),
		"latency_ms": done.Latency().Milliseconds(),
	}
	// The answer, for the commands that have one. Returning only a result code
	// makes "read this device's parameters" report that it worked and tell you
	// nothing — which is the whole reason the response travels back at all.
	if done.Response != nil {
		out["answer"] = map[string]any{
			"msg_id": done.Response.MsgID().String(),
			"body":   done.Response,
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDeviceCommands(w http.ResponseWriter, r *http.Request) {
	if s.opts.Fleet == nil {
		writeError(w, http.StatusServiceUnavailable, "no fleet store configured")
		return
	}
	records, err := s.opts.Fleet.CommandsForDevice(r.Context(),
		jtid.CanonicalID(r.PathValue("imei")), intParam(r, "limit", 50))
	if err != nil {
		s.fail(w, "command history", err)
		return
	}

	out := make([]commandEntry, 0, len(records))
	for _, rec := range records {
		out = append(out, newCommandEntry(rec))
	}
	writeJSON(w, http.StatusOK, map[string]any{"commands": out, "count": len(out)})
}

// buildCommandFor builds a command, reaching for storage only where a command
// needs it.
//
// Everything except an upgrade is a pure function of the request, which is what
// lets the dry run show exact bytes without touching anything. An upgrade
// carries a firmware image that cannot travel in a JSON field, so it is fetched
// from the firmware store by digest.
func (s *Server) buildCommandFor(ctx context.Context, req commandRequest) (jt808.Body, error) {
	if req.Type == "upgrade" {
		return s.buildUpgrade(ctx, req.Args)
	}
	return buildCommand(req)
}

// buildCommand turns a console request into a protocol message, from the
// catalogue. Anything not in the catalogue does not exist.
func buildCommand(req commandRequest) (jt808.Body, error) {
	spec, ok := commandByID[req.Type]
	if !ok {
		return nil, fmt.Errorf("unknown command type %q", req.Type)
	}
	if spec.build == nil {
		// A command that needs storage is built by the server, not here. This
		// is reached only if the catalogue and buildCommandFor disagree, which
		// TestEveryCatalogueEntryBuilds would have caught.
		return nil, fmt.Errorf("%s cannot be built without storage", req.Type)
	}
	return spec.build(req.Args)
}

// uint32ListArg reads a JSON array of numbers.
func uint32ListArg(args map[string]any, name string) ([]uint32, error) {
	raw, ok := args[name]
	if !ok {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a list of numbers", name)
	}
	out := make([]uint32, 0, len(list))
	for _, v := range list {
		f, ok := v.(float64)
		if !ok || f < 0 || f > math.MaxUint32 {
			return nil, fmt.Errorf("%s contains a value that is not a 32-bit number", name)
		}
		out = append(out, uint32(f))
	}
	return out, nil
}

// floatArg reads a required number, which for coordinates is signed.
func floatArg(args map[string]any, name string) (float64, error) {
	raw, ok := args[name]
	if !ok {
		return 0, fmt.Errorf("%s is required", name)
	}
	f, ok := raw.(float64)
	if !ok {
		return 0, fmt.Errorf("%s must be a number", name)
	}
	return f, nil
}

// timeWindowArg reads "from" and "to" as RFC 3339 timestamps.
//
// Defaulting to the last hour rather than to all of time: an unbounded query
// against a 512 GB card returns an index nobody can use, over a 4G link that
// is also carrying video.
func timeWindowArg(args map[string]any) (from, to time.Time, err error) {
	parse := func(name string, fallback time.Time) (time.Time, error) {
		raw, ok := args[name]
		if !ok {
			return fallback, nil
		}
		str, ok := raw.(string)
		if !ok {
			return time.Time{}, fmt.Errorf("%s must be an RFC 3339 timestamp", name)
		}
		t, parseErr := time.Parse(time.RFC3339, str)
		if parseErr != nil {
			return time.Time{}, fmt.Errorf("%s is not a valid RFC 3339 timestamp", name)
		}
		return t, nil
	}
	now := time.Now().UTC()
	if to, err = parse("to", now); err != nil {
		return time.Time{}, time.Time{}, err
	}
	if from, err = parse("from", to.Add(-time.Hour)); err != nil {
		return time.Time{}, time.Time{}, err
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, errors.New("from must be before to")
	}
	return from, to, nil
}

// buildResourceQuery asks a terminal what it has recorded in a window.
//
// This is the first half of evidence retrieval: the answer is 0x1205, an index
// of what exists, from which one recording is chosen and uploaded. Asking for
// the upload directly means guessing what is there.
func buildResourceQuery(args map[string]any) (jt808.Body, error) {
	channel, err := uint8Arg(args, "channel", 0)
	if err != nil {
		return nil, err
	}
	from, to, err := timeWindowArg(args)
	if err != nil {
		return nil, err
	}
	alarms, err := uint32Arg(args, "alarm_filter", 0)
	if err != nil {
		return nil, err
	}
	return &jt808.QueryResourceList{
		Channel: channel, Start: from, End: to,
		AlarmFilter: uint64(alarms),
		MediaType:   jt808.AVAudioVideo, StreamType: jt808.StreamSub,
		Storage: jt808.StorageMain,
	}, nil
}

// buildPlayback streams a stored recording to the media relay.
func buildPlayback(args map[string]any) (jt808.Body, error) {
	channel, err := uint8Arg(args, "channel", 1)
	if err != nil {
		return nil, err
	}
	addr, err := stringArg(args, "relay_address")
	if err != nil {
		return nil, err
	}
	port, err := uint16Arg(args, "relay_port", 7800)
	if err != nil {
		return nil, err
	}
	from, to, err := timeWindowArg(args)
	if err != nil {
		return nil, err
	}
	speed, err := uint8Arg(args, "speed", 0)
	if err != nil {
		return nil, err
	}

	// Sub-stream by default, for the same reason live view is: egress is the
	// dominant cost in this system, so the expensive choice is asked for.
	stream := jt808.StreamSub
	if v, ok := args["main_stream"].(bool); ok && v {
		stream = jt808.StreamMain
	}

	return &jt808.PlaybackRequest{
		ServerAddr: addr, TCPPort: port, Channel: channel,
		MediaType: jt808.AVAudioVideo, StreamType: stream,
		Storage: jt808.StorageMain, Multiplier: speed,
		Start: from, End: to,
	}, nil
}

// buildMediaSelection reads the type, channel, event and time window that
// 0x8802 and 0x8803 share.
func buildMediaSelection(args map[string]any) (*jt808.StoredMediaQuery, error) {
	kind, err := uint8Arg(args, "kind", jt808.MediaKindVideo)
	if err != nil {
		return nil, err
	}
	channel, err := uint8Arg(args, "channel", jt808.ChannelAll)
	if err != nil {
		return nil, err
	}
	event, err := uint8Arg(args, "event", jt808.MediaEventAll)
	if err != nil {
		return nil, err
	}
	from, to, err := timeWindowArg(args)
	if err != nil {
		return nil, err
	}
	return &jt808.StoredMediaQuery{
		Kind: kind, Channel: channel, Event: event, From: from, To: to,
	}, nil
}

// deleteFlag reads the opt-in that turns an upload into a move.
func deleteFlag(args map[string]any) uint8 {
	if v, ok := args["delete"].(bool); ok && v {
		return jt808.MediaDelete
	}
	return jt808.MediaKeep
}

// buildCircularGeofence assembles one circular area.
//
// Circular only, from this endpoint. Rectangles and polygons are in the codec
// and are not worth a JSON shape until something asks for one: a console draws
// a circle around a depot, and a polygon drawn through an API by hand is a
// coordinate list nobody can check.
func buildCircularGeofence(args map[string]any) (jt808.Body, error) {
	id, err := uint32Arg(args, "id", 0)
	if err != nil {
		return nil, err
	}
	if id == 0 {
		return nil, errors.New("set-geofence needs a non-zero id")
	}
	lat, err := floatArg(args, "latitude")
	if err != nil {
		return nil, err
	}
	lon, err := floatArg(args, "longitude")
	if err != nil {
		return nil, err
	}
	radius, err := uint32Arg(args, "radius_m", 200)
	if err != nil {
		return nil, err
	}
	name, _ := args["name"].(string)

	attr := jt808.AreaAlarmPlatformEnter | jt808.AreaAlarmPlatformExit
	// The coordinates on the wire are unsigned and the sign lives in the
	// attribute bits. Getting this wrong puts the geofence on the other side
	// of the equator with no error anywhere, so it is derived rather than
	// asked for.
	if lat < 0 {
		attr |= jt808.AreaSouthLatitude
	}
	if lon < 0 {
		attr |= jt808.AreaWestLongitude
	}

	speed, err := uint16Arg(args, "speed_limit_kph", 0)
	if err != nil {
		return nil, err
	}
	rule := jt808.AreaRule{Attr: attr, Name: name}
	if speed > 0 {
		rule.Attr |= jt808.AreaSpeedLimit
		rule.MaxSpeed = speed
		rule.NightMaxSpeed = speed
		rule.OverspeedSec = 10
	}

	return &jt808.SetCircularArea{
		Policy: jt808.AreaAppend,
		Areas: []jt808.CircularArea{{
			ID:           id,
			Rule:         rule,
			CentreLatRaw: degreesToRaw(lat),
			CentreLonRaw: degreesToRaw(lon),
			RadiusM:      radius,
		}},
	}, nil
}

// degreesToRaw converts signed degrees to the protocol's unsigned degrees × 10⁶.
func degreesToRaw(d float64) uint32 {
	if d < 0 {
		d = -d
	}
	return uint32(d * 1e6)
}

func buildLiveView(args map[string]any) (jt808.Body, error) {
	channel, err := uint8Arg(args, "channel", 1)
	if err != nil {
		return nil, err
	}
	addr, err := stringArg(args, "relay_address")
	if err != nil {
		return nil, err
	}
	port, err := uint16Arg(args, "relay_port", 7800)
	if err != nil {
		return nil, err
	}

	// Sub-stream unless explicitly overridden. It is roughly a quarter of the
	// bandwidth, and egress is the dominant cost in this system — so the
	// expensive choice is the one that has to be asked for.
	stream := jt808.StreamSub
	if v, ok := args["main_stream"].(bool); ok && v {
		stream = jt808.StreamMain
	}

	return &jt808.AVLiveRequest{
		ServerAddr: addr, TCPPort: port, Channel: channel,
		DataType: jt808.AVAudioVideo, StreamType: stream,
	}, nil
}

func stringArg(args map[string]any, name string) (string, error) {
	v, ok := args[name].(string)
	if !ok || v == "" {
		return "", fmt.Errorf("argument %q is required", name)
	}
	return v, nil
}

func numberArg(args map[string]any, name string, fallback float64) (float64, error) {
	raw, ok := args[name]
	if !ok || raw == nil {
		return fallback, nil
	}
	// A JSON body decodes numbers as float64; a Go caller — the catalogue's own
	// defaults, a test — passes an int. Accepting both means the catalogue can
	// declare a default in the obvious way and have it work through either
	// path, rather than only through the one that was tried first.
	switch v := raw.(type) {
	case float64:
		return v, nil
	case float32:
		return float64(v), nil
	case int:
		return float64(v), nil
	case int64:
		return float64(v), nil
	case uint8:
		return float64(v), nil
	case uint16:
		return float64(v), nil
	case uint32:
		return float64(v), nil
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, fmt.Errorf("argument %q must be a number", name)
		}
		return f, nil
	default:
		return 0, fmt.Errorf("argument %q must be a number", name)
	}
}

func uint8Arg(args map[string]any, name string, fallback uint8) (uint8, error) {
	v, err := numberArg(args, name, float64(fallback))
	if err != nil {
		return 0, err
	}
	if v < 0 || v > 255 {
		return 0, fmt.Errorf("argument %q is out of range", name)
	}
	return uint8(v), nil
}

func uint16Arg(args map[string]any, name string, fallback uint16) (uint16, error) {
	v, err := numberArg(args, name, float64(fallback))
	if err != nil {
		return 0, err
	}
	if v < 0 || v > 65535 {
		return 0, fmt.Errorf("argument %q is out of range", name)
	}
	return uint16(v), nil
}

func uint32Arg(args map[string]any, name string, fallback uint32) (uint32, error) {
	v, err := numberArg(args, name, float64(fallback))
	if err != nil {
		return 0, err
	}
	if v < 0 || v > 4294967295 {
		return 0, fmt.Errorf("argument %q is out of range", name)
	}
	return uint32(v), nil
}

func be32Bytes(v uint32) []byte {
	//nolint:gosec // G115: each shift is masked to a byte by the conversion, which is the intent
	return []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
}

const hexDigits = "0123456789abcdef"

// hexString renders bytes as space-separated hex, which is how the console's
// dry-run view and wire tap present a frame.
func hexString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	out := make([]byte, 0, len(b)*3-1)
	for i, x := range b {
		if i > 0 {
			out = append(out, ' ')
		}
		out = append(out, hexDigits[x>>4], hexDigits[x&0x0f])
	}
	return string(out)
}

// driverEntry is one driver card event as the console sees it.
//
// The identity number is deliberately absent. It is collected because the
// terminal reports it and it is the strongest link between an alarm and a
// person, and it has no place on a fleet dashboard: the name and the licence
// number identify the driver for every operational purpose this surface
// serves. It stays in the database for the cases that genuinely need it.
type driverEntry struct {
	State           string `json:"state"`
	Name            string `json:"name,omitempty"`
	CertificateCode string `json:"certificate_code,omitempty"`
	Authority       string `json:"authority,omitempty"`
	CertExpires     string `json:"certificate_expires,omitempty"`
	OccurredAt      string `json:"occurred_at"`
	IngestedAt      string `json:"ingested_at"`
}

func (s *Server) handleDeviceDrivers(w http.ResponseWriter, r *http.Request) {
	if s.opts.Fleet == nil {
		writeError(w, http.StatusServiceUnavailable, "no fleet store configured")
		return
	}
	records, err := s.opts.Fleet.DriversForDevice(r.Context(),
		jtid.CanonicalID(r.PathValue("imei")), intParam(r, "limit", 50))
	if err != nil {
		s.fail(w, "driver history", err)
		return
	}

	out := make([]driverEntry, 0, len(records))
	for _, rec := range records {
		e := driverEntry{
			State:           driverStateName(rec.State),
			Name:            rec.Name,
			CertificateCode: rec.CertificateCode,
			Authority:       rec.Authority,
			OccurredAt:      rec.OccurredAt.UTC().Format(time.RFC3339),
			IngestedAt:      rec.IngestedAt.UTC().Format(time.RFC3339),
		}
		if !rec.CertExpires.IsZero() {
			e.CertExpires = rec.CertExpires.UTC().Format("2006-01-02")
		}
		out = append(out, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{"drivers": out, "count": len(out)})
}

func driverStateName(state uint8) string {
	switch state {
	case jt808.DriverCardInserted:
		return "on-duty"
	case jt808.DriverCardRemoved:
		return "off-duty"
	default:
		return "unknown"
	}
}
