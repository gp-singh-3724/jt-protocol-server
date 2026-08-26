// Package sms delivers commands to terminals over the cellular short-message
// channel.
//
// This is the fallback path for a device that cannot be reached over TCP —
// wrong server address, wedged firmware, a data plan that lapsed. The
// requirement documents specify roughly ten commands that must work this way,
// and "change server IP" is the one that makes the rest recoverable.
//
// Nothing here shares the JT/T 808 framing: SMS commands are vendor-defined
// text, so the command set is data rather than code.
package sms

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Errors returned by this package.
var (
	// ErrNoTemplate means the profile does not define this command.
	ErrNoTemplate = errors.New("sms: command not defined for this device profile")
	// ErrNoMSISDN means the device has no phone number recorded.
	ErrNoMSISDN = errors.New("sms: device has no MSISDN")
	// ErrConfirmationRequired means a destructive command was issued without
	// the caller confirming it.
	ErrConfirmationRequired = errors.New("sms: this command requires explicit confirmation")
)

// Command names the operations the requirement documents mandate.
type Command string

// The mandated SMS command set. Every variant's specification lists these.
const (
	CmdChangeResolution  Command = "change-resolution"
	CmdChangeServerIP    Command = "change-server-ip"
	CmdChangeCompression Command = "change-compression"
	CmdChangeBitrate     Command = "change-bitrate"
	CmdToggleCabinCamera Command = "toggle-cabin-camera"
	CmdTriggerSnapshot   Command = "trigger-snapshot"
	CmdRequestInfo       Command = "request-info"
	CmdRequestDMSStatus  Command = "request-dms-status"
	CmdWake              Command = "wake"
	CmdRestart           Command = "restart"
	CmdFormatSD          Command = "format-sd"
)

// Destructive reports whether a command loses data or interrupts service.
//
// The requirement documents call for confirmation on SD-card formatting
// specifically; restarting is included because an SMS restart cannot be
// acknowledged and so cannot be safely retried.
func (c Command) Destructive() bool {
	return c == CmdFormatSD || c == CmdRestart
}

// Template renders one command for one vendor's firmware.
//
// The text is data rather than code because every ODM invents its own syntax,
// and a new vendor should be a table entry plus a capture, not a new type.
type Template struct {
	// Text is the message body, with {{arg}} placeholders.
	Text string
	// Args names the placeholders, in order, for validation.
	Args []string
}

// Profile is one vendor's SMS command vocabulary.
type Profile struct {
	Name      string
	Templates map[Command]Template
}

// Render substitutes arguments into a command template.
func (p Profile) Render(cmd Command, args map[string]string) (string, error) {
	tpl, ok := p.Templates[cmd]
	if !ok {
		return "", fmt.Errorf("%w: %s on profile %s", ErrNoTemplate, cmd, p.Name)
	}
	out := tpl.Text
	for _, name := range tpl.Args {
		v, ok := args[name]
		if !ok {
			return "", fmt.Errorf("sms: %s requires argument %q", cmd, name)
		}
		out = strings.ReplaceAll(out, "{{"+name+"}}", v)
	}
	return out, nil
}

// Transport sends a message through a carrier.
type Transport interface {
	Send(ctx context.Context, msisdn, text string) (providerRef string, err error)
}

// Record is one dispatched SMS, kept for audit.
type Record struct {
	Device      jtid.CanonicalID
	MSISDN      string
	Command     Command
	Text        string
	ProviderRef string
	At          time.Time
	Err         string
}

// Directory resolves a device to its phone number.
type Directory interface {
	MSISDN(device jtid.CanonicalID) (string, bool)
	Profile(device jtid.CanonicalID) (Profile, bool)
}

// Gateway dispatches SMS commands.
type Gateway struct {
	transport Transport
	directory Directory
	now       func() time.Time

	mu      sync.Mutex
	history []Record
}

// NewGateway constructs a Gateway.
func NewGateway(transport Transport, directory Directory, now func() time.Time) *Gateway {
	if now == nil {
		now = time.Now
	}
	return &Gateway{transport: transport, directory: directory, now: now}
}

// Send dispatches a command.
//
// Destructive commands require confirm to be true. There is no acknowledgement
// path over SMS — the terminal simply acts — so a mistaken format cannot be
// recalled, and the confirmation gate is the only protection available.
func (g *Gateway) Send(ctx context.Context, device jtid.CanonicalID, cmd Command, args map[string]string, confirm bool) (Record, error) {
	rec := Record{Device: device, Command: cmd, At: g.now()}

	if cmd.Destructive() && !confirm {
		rec.Err = ErrConfirmationRequired.Error()
		g.record(rec)
		return rec, ErrConfirmationRequired
	}

	msisdn, ok := g.directory.MSISDN(device)
	if !ok {
		rec.Err = ErrNoMSISDN.Error()
		g.record(rec)
		return rec, ErrNoMSISDN
	}
	rec.MSISDN = msisdn

	profile, ok := g.directory.Profile(device)
	if !ok {
		rec.Err = ErrNoTemplate.Error()
		g.record(rec)
		return rec, fmt.Errorf("%w: no profile for %s", ErrNoTemplate, device)
	}

	text, err := profile.Render(cmd, args)
	if err != nil {
		rec.Err = err.Error()
		g.record(rec)
		return rec, err
	}
	rec.Text = text

	ref, err := g.transport.Send(ctx, msisdn, text)
	if err != nil {
		rec.Err = err.Error()
		g.record(rec)
		return rec, fmt.Errorf("sms: carrier rejected message: %w", err)
	}
	rec.ProviderRef = ref
	g.record(rec)
	return rec, nil
}

func (g *Gateway) record(r Record) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.history = append(g.history, r)
}

// History returns the dispatch record.
func (g *Gateway) History() []Record {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Record(nil), g.history...)
}

// GenericProfile is a placeholder vocabulary.
//
// The syntax below is a guess and is marked as such: every ODM invents its own,
// and none of these have been confirmed against hardware. Replace this with a
// per-vendor profile as soon as a device is on the bench, and do not ship SMS
// control to a fleet until that has happened — an unconfirmed "change server
// IP" template can strand devices permanently.
func GenericProfile() Profile {
	return Profile{
		Name: "generic-unverified",
		Templates: map[Command]Template{
			CmdChangeServerIP:    {Text: "SERVER,{{ip}},{{port}}#", Args: []string{"ip", "port"}},
			CmdChangeResolution:  {Text: "RESOLUTION,{{value}}#", Args: []string{"value"}},
			CmdChangeCompression: {Text: "CODEC,{{value}}#", Args: []string{"value"}},
			CmdChangeBitrate:     {Text: "BITRATE,{{value}}#", Args: []string{"value"}},
			CmdToggleCabinCamera: {Text: "CABIN,{{state}}#", Args: []string{"state"}},
			CmdTriggerSnapshot:   {Text: "SNAPSHOT#"},
			CmdRequestInfo:       {Text: "INFO#"},
			CmdRequestDMSStatus:  {Text: "DMS#"},
			CmdWake:              {Text: "WAKE#"},
			CmdRestart:           {Text: "RESET#"},
			CmdFormatSD:          {Text: "FORMAT#"},
		},
	}
}
