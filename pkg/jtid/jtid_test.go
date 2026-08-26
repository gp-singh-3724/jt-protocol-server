package jtid_test

import (
	"errors"
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

func TestParseDeviceID808(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    jtid.DeviceID808
		wantErr error
	}{
		{name: "zero padded to 20", in: "00000861234567890123", want: "861234567890123"},
		{name: "already bare", in: "861234567890123", want: "861234567890123"},
		{name: "legacy 12 digit", in: "013912344321", want: "13912344321"},
		{name: "all zeros", in: "00000000000000000000", wantErr: jtid.ErrEmpty},
		{name: "empty", in: "", wantErr: jtid.ErrEmpty},
		{name: "letters", in: "8612345678901AB", wantErr: jtid.ErrNotDigits},
		{name: "F padding from a vendor", in: "8612345678901FF", wantErr: jtid.ErrNotDigits},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := jtid.ParseDeviceID808(tt.in)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error = %v", err)
			}
			if got != tt.want {
				t.Errorf("= %q, want %q", got, tt.want)
			}
		})
	}
}

// TestTruncationLosesTheVendorPrefix demonstrates the hazard concretely: two
// IMEIs with different TACs — meaning different manufacturers — project onto
// the same 12-digit JT/T 1078 identifier.
//
// If a stream were routed by that projection, one vehicle's video would be
// served to a viewer who asked for another. This test exists so the risk stays
// visible rather than becoming folklore.
func TestTruncationLosesTheVendorPrefix(t *testing.T) {
	const (
		vendorA = "861234567890123" // TAC 86123456
		vendorB = "990234567890123" // TAC 99023456 — a different manufacturer
	)

	a, b := jtid.Truncate12(vendorA), jtid.Truncate12(vendorB)
	if a != b {
		t.Fatalf("expected these IMEIs to collide under truncation, got %q and %q", a, b)
	}

	err := jtid.CheckInjective([]jtid.CanonicalID{vendorA, vendorB})
	if err == nil {
		t.Fatal("CheckInjective accepted a colliding fleet")
	}
	var collision jtid.Collision
	if !errors.As(err, &collision) {
		t.Fatalf("error = %v, want a Collision", err)
	}
	if collision.Projection != a {
		t.Errorf("Projection = %q, want %q", collision.Projection, a)
	}
}

func TestCheckInjectiveAcceptsDistinctFleet(t *testing.T) {
	fleet := []jtid.CanonicalID{
		"861234567890123",
		"861234567890124",
		"861234567890125",
		"351756051523999",
	}
	if err := jtid.CheckInjective(fleet); err != nil {
		t.Errorf("CheckInjective() error = %v, want nil", err)
	}
}

func TestCheckInjectiveTolerlatesRepeats(t *testing.T) {
	// The same device listed twice is not a collision.
	fleet := []jtid.CanonicalID{"861234567890123", "861234567890123"}
	if err := jtid.CheckInjective(fleet); err != nil {
		t.Errorf("CheckInjective() error = %v, want nil for a repeated identity", err)
	}
}

// TestRegistryIsALookupNotADerivation pins the design decision: a media
// identifier is resolved through provisioning data, which is correct whichever
// of the four observed vendor behaviours a device exhibits.
func TestRegistryIsALookupNotADerivation(t *testing.T) {
	// Vendor B populates the 1078 field with the 808 terminal phone number,
	// which has no arithmetic relationship to its IMEI.
	r, err := jtid.NewRegistry(map[jtid.SIM1078]jtid.CanonicalID{
		"567890123456": "861234567890123",
		"013912344321": "990234567890123",
	})
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}

	got, ok := r.Lookup("013912344321")
	if !ok {
		t.Fatal("Lookup() missed a provisioned device")
	}
	if got != "990234567890123" {
		t.Errorf("Lookup() = %q, want the provisioned identity", got)
	}

	if _, ok := r.Lookup("999999999999"); ok {
		t.Error("Lookup() resolved an unprovisioned identifier; it must be rejected, not guessed")
	}
}

func TestRegistryRejectsAmbiguousProvisioning(t *testing.T) {
	_, err := jtid.NewRegistry(map[jtid.SIM1078]jtid.CanonicalID{
		"111111111111": "861234567890123",
		"222222222222": "861234567890123",
	})
	if err == nil {
		t.Error("NewRegistry() accepted one device claiming two media identifiers")
	}
}
