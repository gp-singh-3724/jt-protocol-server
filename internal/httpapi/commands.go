package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	if s.opts.Commands == nil {
		writeError(w, http.StatusServiceUnavailable, "no command dispatcher configured")
		return
	}

	var req commandRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	device := jtid.CanonicalID(r.PathValue("imei"))
	body, err := buildCommand(req)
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
	writeJSON(w, http.StatusOK, map[string]any{
		"command_id": done.ID, "state": done.State.String(),
		"result": done.Result, "ok": done.OK(),
		"latency_ms": done.Latency().Milliseconds(),
	})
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

// buildCommand turns a console request into a protocol message.
//
// The accepted set is explicit rather than reflective. A generic
// "send any message with these bytes" endpoint would be easier to write and
// would hand anyone who reached this surface the ability to reflash a fleet.
func buildCommand(req commandRequest) (jt808.Body, error) {
	switch req.Type {
	case "query-params":
		return &jt808.QueryParams{}, nil

	case "query-location":
		return &jt808.LocationQuery{}, nil

	case "reboot":
		return &jt808.TerminalControl{Command: jt808.ControlReset}, nil

	case "factory-reset":
		return &jt808.TerminalControl{Command: jt808.ControlFactoryReset}, nil

	case "shutdown":
		return &jt808.TerminalControl{Command: jt808.ControlShutdown}, nil

	case "text":
		text, err := stringArg(req.Args, "text")
		if err != nil {
			return nil, err
		}
		return &jt808.TextMessage{
			Flags: jt808.TextFlagDisplay | jt808.TextFlagTTS, Type: 1, Text: text,
		}, nil

	case "snapshot":
		channel, err := uint8Arg(req.Args, "channel", 1)
		if err != nil {
			return nil, err
		}
		return &jt808.CameraShot{Channel: channel, Count: 1, Resolution: 3, Quality: 6}, nil

	case "tracking":
		interval, err := uint16Arg(req.Args, "interval_sec", 10)
		if err != nil {
			return nil, err
		}
		duration, err := uint32Arg(req.Args, "duration_sec", 600)
		if err != nil {
			return nil, err
		}
		return &jt808.TrackingControl{IntervalSec: interval, DurationSec: duration}, nil

	case "set-heartbeat":
		seconds, err := uint32Arg(req.Args, "seconds", 30)
		if err != nil {
			return nil, err
		}
		return &jt808.SetParams{Params: []jt808.Param{{
			ID:    jt808.ParamHeartbeatInterval,
			Value: be32Bytes(seconds),
		}}}, nil

	case "set-server":
		addr, err := stringArg(req.Args, "address")
		if err != nil {
			return nil, err
		}
		// Deliberately classified destructive by command.IsDestructive: a
		// wrong address strands the device permanently, with only the SMS
		// fallback to recover it.
		return &jt808.SetParams{Params: []jt808.Param{{
			ID: jt808.ParamMainServerAddr, Value: []byte(addr),
		}}}, nil

	case "live-view":
		return buildLiveView(req.Args)

	case "stop-live-view":
		channel, err := uint8Arg(req.Args, "channel", 1)
		if err != nil {
			return nil, err
		}
		return &jt808.AVLiveControl{
			Channel: channel, Control: jt808.LiveClose, CloseWhat: jt808.CloseAudioVideo,
		}, nil

	default:
		return nil, fmt.Errorf("unknown command type %q", req.Type)
	}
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
	raw, present := args[name]
	if !present {
		return fallback, nil
	}
	v, ok := raw.(float64) // every JSON number decodes as float64
	if !ok {
		return 0, fmt.Errorf("argument %q must be a number", name)
	}
	return v, nil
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
