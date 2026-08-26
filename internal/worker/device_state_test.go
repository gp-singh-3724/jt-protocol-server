package worker_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/kafka"
	"github.com/gurpreetsingh/jt-protocol-server/internal/worker"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

func stateEnvelope(msgID jt808.MsgID, body jt808.Body) kafka.Envelope {
	raw, _ := json.Marshal(body)
	return kafka.Envelope{
		Kind: "device-state", Device: string(device), GatewayID: "gw-test",
		MsgID: uint16(msgID), OccurredAt: epoch.Add(-time.Second),
		IngestedAt: epoch, Body: raw,
	}
}

func TestTerminalAttributesAreStored(t *testing.T) {
	t.Parallel()
	w, _, state := newWorker(t, worker.DefaultConfig())

	w.Handle(t.Context(), stateEnvelope(jt808.MsgQueryAttributesResp, &jt808.QueryAttributesResp{
		Manufacturer: "IKIO", Model: "DC-FR-2026",
		ICCID: "89910390000012345678", HardwareVersion: "HW-1.2", FirmwareVersion: "2.3.11",
	}))

	attrs, _ := state.recorded()
	if len(attrs) != 1 {
		t.Fatalf("recorded %d attribute writes, want 1", len(attrs))
	}
	got := attrs[0]
	if got.Firmware != "2.3.11" || got.Hardware != "HW-1.2" {
		t.Errorf("versions = %q/%q, want 2.3.11/HW-1.2", got.Firmware, got.Hardware)
	}
	// The requirement documents ask for the SIM's ICCID by platform query, and
	// this is the only message that carries it.
	if got.ICCID != "89910390000012345678" {
		t.Errorf("ICCID = %q, want the reported one", got.ICCID)
	}
	// Server receive time, not the device's clock.
	if !got.At.Equal(epoch) {
		t.Errorf("timestamp = %v, want the ingest time %v", got.At, epoch)
	}
	if n := w.Stats().StateWrites; n != 1 {
		t.Errorf("StateWrites = %d, want 1", n)
	}
}

func TestDriverCardEventsAreStored(t *testing.T) {
	t.Parallel()
	w, _, state := newWorker(t, worker.DefaultConfig())

	expiry := time.Date(2030, 6, 30, 0, 0, 0, 0, time.UTC)
	w.Handle(t.Context(), stateEnvelope(jt808.MsgDriverIdentity, &jt808.DriverIdentity{
		State: jt808.DriverCardInserted, At: epoch.Add(-time.Second), Result: jt808.CardReadOK,
		Name: "Ramesh Kumar", CertificateCode: "DL0420110012345",
		Authority: "Delhi RTO", ExpiresOn: expiry, IDNumber: "DL0420110012345",
	}))

	_, drivers := state.recorded()
	if len(drivers) != 1 {
		t.Fatalf("recorded %d driver events, want 1", len(drivers))
	}
	d := drivers[0]
	if d.Name != "Ramesh Kumar" || d.CertificateCode != "DL0420110012345" {
		t.Errorf("driver = %q / %q, want the reported values", d.Name, d.CertificateCode)
	}
	if d.State != jt808.DriverCardInserted {
		t.Errorf("state = %d, want inserted", d.State)
	}
	if !d.CertExpires.Equal(expiry) {
		t.Errorf("expiry = %v, want %v", d.CertExpires, expiry)
	}
	// Device time is data, server time is truth. Both are kept, and they are
	// not the same value.
	if !d.OccurredAt.Equal(epoch.Add(-time.Second)) || !d.IngestedAt.Equal(epoch) {
		t.Errorf("times = %v / %v, want the device time and the ingest time",
			d.OccurredAt, d.IngestedAt)
	}
}

func TestADeviceStateEventWithNothingToStoreIsNotAnError(t *testing.T) {
	t.Parallel()
	w, _, state := newWorker(t, worker.DefaultConfig())

	// An upgrade result is published so the event exists; the command audit
	// trail already records the outcome, so there is nothing more to write.
	w.Handle(t.Context(), stateEnvelope(jt808.MsgUpgradeResult, &jt808.UpgradeResult{
		Type: jt808.UpgradeTerminal, Result: jt808.UpgradeSuccess,
	}))

	attrs, drivers := state.recorded()
	if len(attrs) != 0 || len(drivers) != 0 {
		t.Errorf("wrote %d attributes and %d drivers, want none", len(attrs), len(drivers))
	}
	s := w.Stats()
	if s.Undecodable != 0 || s.DeadLettered != 0 {
		t.Errorf("counted %d undecodable and %d dead-lettered, want none",
			s.Undecodable, s.DeadLettered)
	}
}

func TestAnUndecodableDeviceStateEventIsDeadLettered(t *testing.T) {
	t.Parallel()
	w, _, _ := newWorker(t, worker.DefaultConfig())

	w.Handle(t.Context(), kafka.Envelope{
		Kind: "device-state", Device: string(device),
		MsgID: uint16(jt808.MsgQueryAttributesResp), IngestedAt: epoch,
		Body: json.RawMessage(`{"ICCID": 12345}`), // a number where a string belongs
	})

	s := w.Stats()
	if s.Undecodable != 1 {
		t.Errorf("Undecodable = %d, want 1", s.Undecodable)
	}
	if s.DeadLettered != 1 {
		t.Errorf("DeadLettered = %d, want 1: a body that cannot be read is evidence, not litter", s.DeadLettered)
	}
}
