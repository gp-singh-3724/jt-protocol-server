package sms_test

import (
	"context"
	"errors"
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/internal/sms"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const device = jtid.CanonicalID("861234567890123")

type fakeTransport struct {
	sent []string
	err  error
}

func (f *fakeTransport) Send(_ context.Context, _, text string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	f.sent = append(f.sent, text)
	return "ref-1", nil
}

type fakeDirectory struct{ missing bool }

func (d fakeDirectory) MSISDN(jtid.CanonicalID) (string, bool) {
	if d.missing {
		return "", false
	}
	return "+919876543210", true
}

func (d fakeDirectory) Profile(jtid.CanonicalID) (sms.Profile, bool) {
	return sms.GenericProfile(), true
}

func TestRendersArguments(t *testing.T) {
	tr := &fakeTransport{}
	g := sms.NewGateway(tr, fakeDirectory{}, nil)

	rec, err := g.Send(context.Background(), device, sms.CmdChangeServerIP,
		map[string]string{"ip": "203.0.113.10", "port": "7611"}, false)
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	if rec.Text != "SERVER,203.0.113.10,7611#" {
		t.Errorf("Text = %q", rec.Text)
	}
	if len(tr.sent) != 1 {
		t.Errorf("carrier received %d messages, want 1", len(tr.sent))
	}
}

// TestDestructiveCommandsNeedConfirmation covers the requirement documents'
// explicit demand for confirmation on SD-card formatting. There is no
// acknowledgement over SMS, so a mistaken format cannot be recalled.
func TestDestructiveCommandsNeedConfirmation(t *testing.T) {
	tr := &fakeTransport{}
	g := sms.NewGateway(tr, fakeDirectory{}, nil)
	ctx := context.Background()

	for _, cmd := range []sms.Command{sms.CmdFormatSD, sms.CmdRestart} {
		if _, err := g.Send(ctx, device, cmd, nil, false); !errors.Is(err, sms.ErrConfirmationRequired) {
			t.Errorf("%s unconfirmed: error = %v, want ErrConfirmationRequired", cmd, err)
		}
	}
	if len(tr.sent) != 0 {
		t.Fatalf("carrier received %d messages for unconfirmed destructive commands", len(tr.sent))
	}

	if _, err := g.Send(ctx, device, sms.CmdFormatSD, nil, true); err != nil {
		t.Errorf("confirmed format: error = %v", err)
	}
	if len(tr.sent) != 1 {
		t.Errorf("carrier received %d messages after confirmation, want 1", len(tr.sent))
	}
}

func TestMissingArgumentIsRejected(t *testing.T) {
	g := sms.NewGateway(&fakeTransport{}, fakeDirectory{}, nil)
	if _, err := g.Send(context.Background(), device, sms.CmdChangeServerIP,
		map[string]string{"ip": "203.0.113.10"}, false); err == nil {
		t.Error("Send() accepted a template with a missing argument")
	}
}

func TestUnknownDeviceIsRejected(t *testing.T) {
	g := sms.NewGateway(&fakeTransport{}, fakeDirectory{missing: true}, nil)
	if _, err := g.Send(context.Background(), device, sms.CmdWake, nil, false); !errors.Is(err, sms.ErrNoMSISDN) {
		t.Errorf("error = %v, want ErrNoMSISDN", err)
	}
}

// TestEveryMandatedCommandHasATemplate checks the placeholder profile against
// the command set the requirement documents list.
func TestEveryMandatedCommandHasATemplate(t *testing.T) {
	mandated := []sms.Command{
		sms.CmdChangeResolution, sms.CmdChangeServerIP, sms.CmdChangeCompression,
		sms.CmdChangeBitrate, sms.CmdToggleCabinCamera, sms.CmdTriggerSnapshot,
		sms.CmdRequestInfo, sms.CmdRequestDMSStatus, sms.CmdWake,
		sms.CmdRestart, sms.CmdFormatSD,
	}
	p := sms.GenericProfile()
	for _, cmd := range mandated {
		if _, ok := p.Templates[cmd]; !ok {
			t.Errorf("no template for mandated command %s", cmd)
		}
	}
}

func TestHistoryRecordsFailures(t *testing.T) {
	tr := &fakeTransport{err: errors.New("carrier down")}
	g := sms.NewGateway(tr, fakeDirectory{}, nil)

	if _, err := g.Send(context.Background(), device, sms.CmdWake, nil, false); err == nil {
		t.Fatal("Send() succeeded although the carrier rejected it")
	}
	h := g.History()
	if len(h) != 1 || h[0].Err == "" {
		t.Errorf("history = %+v, want one record carrying the failure", h)
	}
}
