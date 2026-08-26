package jtsatl_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtsatl"
)

var alarmTime = time.Date(2026, 8, 27, 14, 30, 0, 0, jtsatlBeijing())

func jtsatlBeijing() *time.Location { return time.FixedZone("UTC+8", 8*60*60) }

func testIdentifier() jtsatl.AlarmIdentifier {
	return jtsatl.AlarmIdentifier{
		TerminalID: "SN00123", Time: alarmTime, Sequence: 3, Attachments: 2,
	}
}

func TestADASRoundTrip(t *testing.T) {
	want := &jtsatl.ADASAlarm{
		AlarmID: 42, Status: jtsatl.StatusStart,
		EventType: jtsatl.ADASForwardCollision, Level: 2,
		AheadSpeed: 45, AheadDistance: 12, DeviationType: 1,
		Position: jtsatl.Position{
			SpeedKPH: 62, Altitude: 216,
			LatRaw: 28613900, LonRaw: 77209000,
			Time: alarmTime, VehicleStatus: 0x0003,
		},
		Identifier: testIdentifier(),
	}

	wire := jtsatl.AppendADAS(nil, want)
	if len(wire) != jtsatl.ADASAlarmLen {
		t.Fatalf("encoded %d bytes, want %d", len(wire), jtsatl.ADASAlarmLen)
	}

	got, err := jtsatl.DecodeADAS(wire)
	if err != nil {
		t.Fatalf("DecodeADAS() error = %v", err)
	}
	if got.AlarmID != want.AlarmID || got.EventType != want.EventType || got.Level != want.Level {
		t.Errorf("alarm = %+v, want %+v", got, want)
	}
	if got.Position.LatRaw != want.Position.LatRaw || got.Position.LonRaw != want.Position.LonRaw {
		t.Errorf("position = %v/%v, want %v/%v",
			got.Position.LatRaw, got.Position.LonRaw, want.Position.LatRaw, want.Position.LonRaw)
	}
	if !got.Position.Time.Equal(want.Position.Time) {
		t.Errorf("time = %v, want %v", got.Position.Time, want.Position.Time)
	}
	if got.EventName() != "forward-collision" {
		t.Errorf("EventName() = %q", got.EventName())
	}
}

func TestDSMRoundTrip(t *testing.T) {
	want := &jtsatl.DSMAlarm{
		AlarmID: 7, Status: jtsatl.StatusStart,
		EventType: jtsatl.DSMFatigue, Level: 1, FatigueDegree: 8,
		Position: jtsatl.Position{
			SpeedKPH: 58, Altitude: 210,
			LatRaw: 28613900, LonRaw: 77209000, Time: alarmTime,
		},
		Identifier: testIdentifier(),
	}

	wire := jtsatl.AppendDSM(nil, want)
	if len(wire) != jtsatl.DSMAlarmLen {
		t.Fatalf("encoded %d bytes, want %d", len(wire), jtsatl.DSMAlarmLen)
	}

	got, err := jtsatl.DecodeDSM(wire)
	if err != nil {
		t.Fatalf("DecodeDSM() error = %v", err)
	}
	if got.FatigueDegree != 8 || got.EventName() != "fatigue" {
		t.Errorf("alarm = %+v", got)
	}
}

// TestAlarmIdentifierLinksEvidence is the correlation the whole extension turns
// on. An attachment whose identifier does not match a known alarm is an orphan:
// there is no other way to tell which event a JPEG belongs to.
func TestAlarmIdentifierLinksEvidence(t *testing.T) {
	id := testIdentifier()

	alarm := &jtsatl.DSMAlarm{
		AlarmID: 7, EventType: jtsatl.DSMFatigue,
		Position:   jtsatl.Position{Time: alarmTime},
		Identifier: id,
	}
	alarmWire := jtsatl.AppendDSM(nil, alarm)

	info := &jtsatl.AttachmentInfo{
		TerminalID: "SN00123", Identifier: id, AlarmNumber: "ALM-0001",
		Files: []jtsatl.FileInfo{
			{Name: "00_65_0_1.jpg", Size: 40960},
			{Name: "01_65_0_1.mp4", Size: 1048576},
		},
	}
	infoWire, err := jtsatl.AppendAttachmentInfo(nil, info)
	if err != nil {
		t.Fatalf("AppendAttachmentInfo() error = %v", err)
	}

	gotAlarm, err := jtsatl.DecodeDSM(alarmWire)
	if err != nil {
		t.Fatalf("DecodeDSM() error = %v", err)
	}
	gotInfo, err := jtsatl.DecodeAttachmentInfo(infoWire, 64)
	if err != nil {
		t.Fatalf("DecodeAttachmentInfo() error = %v", err)
	}

	if gotAlarm.Identifier.String() != gotInfo.Identifier.String() {
		t.Fatalf("identifiers do not match: alarm %q, attachment %q",
			gotAlarm.Identifier, gotInfo.Identifier)
	}
	if gotInfo.TotalBytes() != 40960+1048576 {
		t.Errorf("TotalBytes() = %d, want %d", gotInfo.TotalBytes(), 40960+1048576)
	}
	if len(gotInfo.Files) != 2 {
		t.Errorf("decoded %d files, want 2", len(gotInfo.Files))
	}
}

func TestAttachmentInfoRejectsHostileCounts(t *testing.T) {
	info := &jtsatl.AttachmentInfo{
		TerminalID: "SN00123", Identifier: testIdentifier(),
		Files: []jtsatl.FileInfo{{Name: "a.jpg", Size: 100}},
	}
	wire, err := jtsatl.AppendAttachmentInfo(nil, info)
	if err != nil {
		t.Fatalf("AppendAttachmentInfo() error = %v", err)
	}

	t.Run("count beyond the limit", func(t *testing.T) {
		corrupt := bytes.Clone(wire)
		// The attachment count is the last byte of the fixed header.
		corrupt[7+16+32+1] = 200
		if _, err := jtsatl.DecodeAttachmentInfo(corrupt, 64); !errors.Is(err, jtsatl.ErrOversize) {
			t.Errorf("error = %v, want ErrOversize", err)
		}
	})

	t.Run("count beyond the body", func(t *testing.T) {
		corrupt := bytes.Clone(wire)
		corrupt[7+16+32+1] = 60
		if _, err := jtsatl.DecodeAttachmentInfo(corrupt, 64); !errors.Is(err, jtsatl.ErrTruncated) {
			t.Errorf("error = %v, want ErrTruncated", err)
		}
	})

	t.Run("truncated", func(t *testing.T) {
		if _, err := jtsatl.DecodeAttachmentInfo(wire[:20], 64); !errors.Is(err, jtsatl.ErrTruncated) {
			t.Errorf("error = %v, want ErrTruncated", err)
		}
	})
}

func TestFilePacketRoundTrip(t *testing.T) {
	want := &jtsatl.FilePacket{
		Name: "00_65_0_1.jpg", Offset: 4096,
		Data: bytes.Repeat([]byte{0x41}, 1024),
	}
	wire, err := jtsatl.AppendFilePacket(nil, want)
	if err != nil {
		t.Fatalf("AppendFilePacket() error = %v", err)
	}

	got, n, err := jtsatl.DecodeFilePacket(wire, 4096)
	if err != nil {
		t.Fatalf("DecodeFilePacket() error = %v", err)
	}
	if n != len(wire) {
		t.Errorf("consumed %d of %d bytes", n, len(wire))
	}
	if got.Name != want.Name || got.Offset != want.Offset {
		t.Errorf("packet = %+v, want name %q offset %d", got, want.Name, want.Offset)
	}
	if !bytes.Equal(got.Data, want.Data) {
		t.Error("payload did not survive the round trip")
	}
}

// TestFilePacketNamePaddingVariants covers the padding disagreement recorded in
// the package documentation: implementations pad the fixed-width name with NUL,
// with spaces, or with 0xFF, and all three must read back the same.
func TestFilePacketNamePaddingVariants(t *testing.T) {
	for _, pad := range []byte{0x00, ' ', 0xff} {
		wire, err := jtsatl.AppendFilePacket(nil, &jtsatl.FilePacket{Name: "a.jpg", Data: []byte{1}})
		if err != nil {
			t.Fatalf("AppendFilePacket() error = %v", err)
		}
		// Repad the name field the way a differing vendor would.
		for i := 4 + len("a.jpg"); i < 4+jtsatl.FilePacketNameLen; i++ {
			wire[i] = pad
		}
		got, _, err := jtsatl.DecodeFilePacket(wire, 4096)
		if err != nil {
			t.Fatalf("padding %#x: DecodeFilePacket() error = %v", pad, err)
		}
		if got.Name != "a.jpg" {
			t.Errorf("padding %#x: Name = %q, want %q", pad, got.Name, "a.jpg")
		}
	}
}

func TestFilePacketRejects(t *testing.T) {
	wire, err := jtsatl.AppendFilePacket(nil, &jtsatl.FilePacket{Name: "a.jpg", Data: []byte{1, 2, 3}})
	if err != nil {
		t.Fatalf("AppendFilePacket() error = %v", err)
	}

	t.Run("wrong marker", func(t *testing.T) {
		corrupt := bytes.Clone(wire)
		corrupt[0] = 0xff
		if _, _, err := jtsatl.DecodeFilePacket(corrupt, 4096); !errors.Is(err, jtsatl.ErrBadMarker) {
			t.Errorf("error = %v, want ErrBadMarker", err)
		}
	})

	t.Run("chunk beyond the limit", func(t *testing.T) {
		corrupt := bytes.Clone(wire)
		corrupt[58], corrupt[59], corrupt[60], corrupt[61] = 0x00, 0x10, 0x00, 0x00
		if _, _, err := jtsatl.DecodeFilePacket(corrupt, 4096); !errors.Is(err, jtsatl.ErrOversize) {
			t.Errorf("error = %v, want ErrOversize", err)
		}
	})

	t.Run("truncated", func(t *testing.T) {
		if _, _, err := jtsatl.DecodeFilePacket(wire[:30], 4096); !errors.Is(err, jtsatl.ErrTruncated) {
			t.Errorf("error = %v, want ErrTruncated", err)
		}
	})
}

func TestAlarmPropertyRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		want := &jtsatl.DSMAlarm{
			AlarmID:       rapid.Uint32().Draw(t, "alarmID"),
			Status:        rapid.Uint8Range(0, 2).Draw(t, "status"),
			EventType:     rapid.Uint8().Draw(t, "eventType"),
			Level:         rapid.Uint8Range(0, 2).Draw(t, "level"),
			FatigueDegree: rapid.Uint8Range(0, 10).Draw(t, "fatigue"),
			Position: jtsatl.Position{
				SpeedKPH: rapid.Uint8().Draw(t, "speed"),
				Altitude: rapid.Uint16().Draw(t, "altitude"),
				LatRaw:   rapid.Uint32Range(0, 90_000_000).Draw(t, "lat"),
				LonRaw:   rapid.Uint32Range(0, 180_000_000).Draw(t, "lon"),
				Time:     alarmTime,
			},
			Identifier: testIdentifier(),
		}

		wire := jtsatl.AppendDSM(nil, want)
		got, err := jtsatl.DecodeDSM(wire)
		if err != nil {
			t.Fatalf("DecodeDSM() error = %v", err)
		}
		if got.AlarmID != want.AlarmID || got.EventType != want.EventType {
			t.Fatalf("alarm did not survive the round trip")
		}
		if got.Position.LatRaw != want.Position.LatRaw || got.Position.LonRaw != want.Position.LonRaw {
			t.Fatalf("position did not survive the round trip")
		}
	})
}

func FuzzDecodeAlarms(f *testing.F) {
	f.Add(jtsatl.AppendDSM(nil, &jtsatl.DSMAlarm{
		EventType: jtsatl.DSMFatigue,
		Position:  jtsatl.Position{Time: alarmTime}, Identifier: testIdentifier(),
	}))
	f.Add([]byte{})
	f.Add(make([]byte, jtsatl.DSMAlarmLen))

	f.Fuzz(func(t *testing.T, data []byte) {
		// Neither decoder may panic, whatever arrives.
		if a, err := jtsatl.DecodeDSM(data); err == nil {
			wire := jtsatl.AppendDSM(nil, a)
			if len(wire) != jtsatl.DSMAlarmLen {
				t.Fatalf("re-encode produced %d bytes, want %d", len(wire), jtsatl.DSMAlarmLen)
			}
		}
		if a, err := jtsatl.DecodeADAS(data); err == nil {
			wire := jtsatl.AppendADAS(nil, a)
			if len(wire) != jtsatl.ADASAlarmLen {
				t.Fatalf("re-encode produced %d bytes, want %d", len(wire), jtsatl.ADASAlarmLen)
			}
		}
		_, _ = jtsatl.DecodeAttachmentInfo(data, 64)
		_, _, _ = jtsatl.DecodeFilePacket(data, 4096)
	})
}
