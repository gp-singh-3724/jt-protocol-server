package jt808_test

import (
	"errors"
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const testIMEI = "861234567890123"

func TestHeaderRoundTrip(t *testing.T) {
	tests := []struct {
		name    string
		version jt808.Version
		header  jt808.Header
	}{
		{
			name:    "2019 simple",
			version: jt808.Version2019,
			header: jt808.Header{
				MsgID: jt808.MsgHeartbeat, Version: jt808.Version2019,
				DeviceID: testIMEI, Serial: 123,
			},
		},
		{
			name:    "2013 simple",
			version: jt808.Version2013,
			header: jt808.Header{
				MsgID: jt808.MsgHeartbeat, Version: jt808.Version2013,
				DeviceID: "123456789012", Serial: 1,
			},
		},
		{
			name:    "2019 subpackaged",
			version: jt808.Version2019,
			header: jt808.Header{
				MsgID: jt808.MsgBulkLocationUpload, Version: jt808.Version2019,
				DeviceID: testIMEI, Serial: 7,
				Subpackage: true, Total: 3, Index: 2,
			},
		},
		{
			name:    "serial at the wrap boundary",
			version: jt808.Version2019,
			header: jt808.Header{
				MsgID: jt808.MsgHeartbeat, Version: jt808.Version2019,
				DeviceID: testIMEI, Serial: 65535,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte{0x01, 0x02, 0x03}
			payload, err := jt808.AppendHeader(nil, tt.header, body)
			if err != nil {
				t.Fatalf("AppendHeader() error = %v", err)
			}

			got, gotBody, err := jt808.DecodeHeader(payload, jt808.Options{})
			if err != nil {
				t.Fatalf("DecodeHeader() error = %v", err)
			}
			if got.MsgID != tt.header.MsgID {
				t.Errorf("MsgID = %v, want %v", got.MsgID, tt.header.MsgID)
			}
			if got.Version != tt.version {
				t.Errorf("Version = %v, want %v", got.Version, tt.version)
			}
			if got.DeviceID != tt.header.DeviceID {
				t.Errorf("DeviceID = %q, want %q", got.DeviceID, tt.header.DeviceID)
			}
			if got.Serial != tt.header.Serial {
				t.Errorf("Serial = %d, want %d", got.Serial, tt.header.Serial)
			}
			if got.Subpackage != tt.header.Subpackage || got.Total != tt.header.Total || got.Index != tt.header.Index {
				t.Errorf("subpackage = %v %d/%d, want %v %d/%d",
					got.Subpackage, got.Index, got.Total,
					tt.header.Subpackage, tt.header.Index, tt.header.Total)
			}
			if string(gotBody) != string(body) {
				t.Errorf("body = % x, want % x", gotBody, body)
			}
			if got.VersionCorrected {
				t.Error("VersionCorrected set on a well-formed frame")
			}
		})
	}
}

// TestVersionMismatchFailsLoudly is the most important test in this file.
//
// A terminal that sets the 2019 version bit but sends a 2013-shaped header
// would otherwise decode into a structurally valid message with every field
// after the identifier shifted by five bytes — producing coordinates that look
// entirely plausible. Silent acceptance here is the silent-corruption scenario
// the whole codec design exists to prevent.
func TestVersionMismatchFailsLoudly(t *testing.T) {
	// Build a well-formed 2013 frame, then set the version bit without
	// widening the identifier — exactly what the misbehaving firmware does.
	h := jt808.Header{
		MsgID: jt808.MsgLocationReport, Version: jt808.Version2013,
		DeviceID: "123456789012", Serial: 42,
	}
	body := make([]byte, 28)
	payload, err := jt808.AppendHeader(nil, h, body)
	if err != nil {
		t.Fatalf("AppendHeader() error = %v", err)
	}
	payload[2] |= 0x40 // set bit 14 of the body-properties word

	_, _, err = jt808.DecodeHeader(payload, jt808.Options{})
	var mismatch *jt808.VersionMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("DecodeHeader() error = %v, want *VersionMismatchError", err)
	}
	if mismatch.Declared != jt808.Version2019 {
		t.Errorf("Declared = %v, want 2019", mismatch.Declared)
	}
	if mismatch.Reconciles != jt808.Version2013 {
		t.Errorf("Reconciles = %v, want 2013", mismatch.Reconciles)
	}
	if mismatch.MsgID != jt808.MsgLocationReport {
		t.Errorf("MsgID = %v, want the location report", mismatch.MsgID)
	}

	// The same frame is accepted, and flagged, when the vendor quirk is on.
	got, _, err := jt808.DecodeHeader(payload, jt808.Options{TrustLengthOverVersionBit: true})
	if err != nil {
		t.Fatalf("DecodeHeader() with quirk enabled: error = %v", err)
	}
	if got.Version != jt808.Version2013 {
		t.Errorf("Version = %v, want the revision the length reconciles with", got.Version)
	}
	if !got.VersionCorrected {
		t.Error("VersionCorrected not set; a corrected frame must be countable")
	}
}

func TestHeaderRejects(t *testing.T) {
	valid := func(t *testing.T) []byte {
		t.Helper()
		p, err := jt808.AppendHeader(nil, jt808.Header{
			MsgID: jt808.MsgHeartbeat, Version: jt808.Version2019,
			DeviceID: testIMEI, Serial: 1,
		}, nil)
		if err != nil {
			t.Fatalf("AppendHeader() error = %v", err)
		}
		return p
	}

	t.Run("truncated", func(t *testing.T) {
		if _, _, err := jt808.DecodeHeader([]byte{0x02, 0x00}, jt808.Options{}); err == nil {
			t.Error("expected an error for a two-byte payload")
		}
	})

	t.Run("header cut short", func(t *testing.T) {
		p := valid(t)
		if _, _, err := jt808.DecodeHeader(p[:8], jt808.Options{}); err == nil {
			t.Error("expected an error for a header cut mid-field")
		}
	})

	t.Run("encrypted body rejected", func(t *testing.T) {
		p := valid(t)
		// Encryption occupies bits 10-12 of the properties word, so it lives
		// in the high byte: bit 10 is 0x04 of p[2], not of p[3].
		p[2] |= 0x04
		_, _, err := jt808.DecodeHeader(p, jt808.Options{})
		if !errors.Is(err, jt808.ErrEncrypted) {
			t.Errorf("error = %v, want ErrEncrypted", err)
		}
	})

	t.Run("body length beyond payload", func(t *testing.T) {
		p := valid(t)
		p[3] |= 0x20 // claim 32 body bytes that are not there
		if _, _, err := jt808.DecodeHeader(p, jt808.Options{}); err == nil {
			t.Error("expected an error when the declared body runs past the payload")
		}
	})

	t.Run("subpackage index outside total", func(t *testing.T) {
		p, err := jt808.AppendHeader(nil, jt808.Header{
			MsgID: jt808.MsgBulkLocationUpload, Version: jt808.Version2019,
			DeviceID: testIMEI, Serial: 1, Subpackage: true, Total: 2, Index: 5,
		}, nil)
		if err != nil {
			t.Fatalf("AppendHeader() error = %v", err)
		}
		if _, _, err := jt808.DecodeHeader(p, jt808.Options{}); err == nil {
			t.Error("expected an error for index 5 of 2")
		}
	})
}

func TestBodyLengthCeiling(t *testing.T) {
	oversize := make([]byte, jt808.MaxBodyLen+1)
	_, err := jt808.AppendHeader(nil, jt808.Header{
		MsgID: jt808.MsgLocationReport, Version: jt808.Version2019, DeviceID: testIMEI,
	}, oversize)
	if err == nil {
		t.Fatal("expected an error for a body beyond the 10-bit length field")
	}
	var fieldErr *jt808.FieldError
	if !errors.As(err, &fieldErr) {
		t.Errorf("error = %v, want *FieldError", err)
	}
}

// TestDeviceIDWidthsAreDistinct pins the field-width divergence that makes the
// 1078 identity hazard possible. See docs/02-protocol/jt1078/device-identity.md.
func TestDeviceIDWidthsAreDistinct(t *testing.T) {
	if jtid.WidthDeviceID808 == jtid.WidthSIM1078 {
		t.Fatal("808 and 1078 identifier widths are equal; the hazard write-up is stale")
	}
	if jtid.WidthIMEI <= jtid.WidthSIM1078 {
		t.Fatal("an IMEI now fits a 1078 identifier; revisit the registry design")
	}
}
