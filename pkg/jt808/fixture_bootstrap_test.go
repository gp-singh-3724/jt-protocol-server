package jt808_test

import (
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

var bootstrap = flag.Bool("bootstrap", false, "write spec fixtures for implemented messages that lack one")

// specimens are representative bodies used to bootstrap a spec fixture for
// every implemented message.
//
// These are encoder output, so on their own they only pin current behaviour —
// they cannot catch a decoder and encoder that are wrong in mirrored ways. The
// hand-computed fixtures (0x0002, 0x0200, 0x8001) and real device captures are
// what provide independent validation. This set exists so that a change to any
// message shows up as a reviewable diff rather than passing silently.
func specimens() map[jt808.MsgID]jt808.Body {
	ts := time.Date(2026, 8, 26, 14, 30, 0, 0, jt808.BeijingOffset)

	loc := jt808.LocationReport{
		Alarm: jt808.AlarmOverspeed, Status: jt808.StatusACCOn | jt808.StatusPositioned,
		LatRaw: 28613900, LonRaw: 77209000, // New Delhi
		Altitude: 216, SpeedDeci: 425, Heading: 271, Time: ts,
		Extras: []jt808.Extra{
			{ID: jt808.ExtraMileage, Value: []byte{0x00, 0x01, 0x86, 0xa0}},
			{ID: jt808.ExtraSatellites, Value: []byte{0x0b}},
			// An identifier this package does not interpret, kept to prove
			// unknown vendor extensions survive a round trip intact.
			{ID: 0xe7, Value: []byte{0xde, 0xad}},
		},
	}
	locFixed := loc
	locFixed.Extras = nil

	return map[jt808.MsgID]jt808.Body{
		jt808.MsgTerminalGeneralResp: &jt808.TerminalGeneralResp{
			AckSerial: 4660, AckMsgID: jt808.MsgTextMessage, Result: jt808.ResultOK,
		},
		jt808.MsgTerminalLogout: &jt808.TerminalLogout{},
		jt808.MsgTerminalRegister: &jt808.TerminalRegister{
			ProvinceID: 0, CityID: 0,
			Manufacturer: "IKIO", Model: "DC-FR-2026", TerminalID: "SN00000123",
			PlateColour: 2, Plate: "DL01AB1234",
		},
		jt808.MsgTerminalRegisterResp: &jt808.TerminalRegisterResp{
			AckSerial: 1, Result: jt808.RegisterOK, AuthCode: "AUTH-9F3C21",
		},
		jt808.MsgTerminalAuth: &jt808.TerminalAuth{
			AuthCode: "AUTH-9F3C21", IMEI: "861234567890123", SoftwareVersion: "2.3.11",
		},
		jt808.MsgRetransmitSubpackage: &jt808.RetransmitSubpackage{
			OriginalSerial: 900, Indices: []uint16{2, 5, 6},
		},
		jt808.MsgLocationQueryResp: &jt808.LocationQueryResp{AckSerial: 77, Location: loc},
		jt808.MsgLocationQuery:     &jt808.LocationQuery{},
		jt808.MsgTrackingControl:   &jt808.TrackingControl{IntervalSec: 5, DurationSec: 600},
		jt808.MsgBulkLocationUpload: &jt808.BulkLocationUpload{
			Type: jt808.BulkBlindSpot, Items: []jt808.LocationReport{loc, loc},
		},
		jt808.MsgSetParams: &jt808.SetParams{Params: []jt808.Param{
			{ID: jt808.ParamHeartbeatInterval, Value: []byte{0x00, 0x00, 0x00, 0x1e}},
			{ID: jt808.ParamMainServerAddr, Value: []byte("gw.example.in")},
		}},
		jt808.MsgQueryParams: &jt808.QueryParams{},
		jt808.MsgQueryParamsResp: &jt808.QueryParamsResp{
			AckSerial: 12, Params: []jt808.Param{
				{ID: jt808.ParamHeartbeatInterval, Value: []byte{0x00, 0x00, 0x00, 0x1e}},
			},
		},
		jt808.MsgTerminalControl: &jt808.TerminalControl{Command: jt808.ControlReset},
		jt808.MsgTextMessage: &jt808.TextMessage{
			Flags: jt808.TextFlagDisplay, Type: 1, Text: "Speeding: reduce to 60",
		},
		jt808.MsgMultimediaEvent: &jt808.MultimediaEvent{
			MediaID: 90001, Kind: jt808.MediaKindImage, Format: 0,
			Event: jt808.MediaEventCollision, Channel: 1,
		},
		jt808.MsgMultimediaUpload: &jt808.MultimediaUpload{
			MediaID: 90001, Kind: jt808.MediaKindImage, Format: 0,
			Event: jt808.MediaEventCollision, Channel: 1,
			Location: locFixed,
			Payload:  []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 0x4a, 0x46},
		},
		jt808.MsgMultimediaUploadResp: &jt808.MultimediaUploadResp{
			MediaID: 90001, Retransmit: []uint16{3},
		},
		jt808.MsgCameraShot: &jt808.CameraShot{
			Channel: 1, Count: 1, IntervalSec: 0, Resolution: 3, Quality: 6,
		},
		jt808.MsgTransparentUp: &jt808.TransparentUp{
			Channel: jt808.TransparentVendorBase, Payload: []byte("SD:OK;FREE=412GB"),
		},
		jt808.MsgTransparentDown: &jt808.TransparentDown{
			Channel: jt808.TransparentVendorBase, Payload: []byte("SD:QUERY"),
		},

		jt808.MsgAVAttributes: &jt808.AVAttributes{
			AudioEncoding: 6, AudioChannels: 1, AudioSampleRate: 2, AudioSampleBits: 2,
			AudioFrameLength: 320, AudioOutput: true, VideoEncoding: 98,
			MaxAudioChannels: 1, MaxVideoChannels: 2,
		},
		jt808.MsgAVLiveRequest: &jt808.AVLiveRequest{
			ServerAddr: "media.example.in", TCPPort: 7800, UDPPort: 0,
			Channel: 1, DataType: jt808.AVAudioVideo, StreamType: jt808.StreamSub,
		},
		jt808.MsgAVLiveControl: &jt808.AVLiveControl{
			Channel: 1, Control: jt808.LiveSwitchStream,
			CloseWhat: jt808.CloseAudioVideo, StreamType: jt808.StreamMain,
		},
		jt808.MsgPlaybackRequest: &jt808.PlaybackRequest{
			ServerAddr: "media.example.in", TCPPort: 7800, Channel: 1,
			MediaType: 0, StreamType: jt808.StreamSub, Storage: jt808.StorageMain,
			Mode: jt808.PlaybackNormal, Multiplier: 0,
			Start: ts.Add(-time.Hour), End: ts,
		},
		jt808.MsgPlaybackControl: &jt808.PlaybackControl{
			Channel: 1, Control: jt808.PlaybackSeek, Multiplier: 0,
			SeekTo: ts.Add(-30 * time.Minute),
		},
		jt808.MsgQueryResourceList: &jt808.QueryResourceList{
			Channel: 1, Start: ts.Add(-2 * time.Hour), End: ts,
			AlarmFilter: 0, MediaType: 0, StreamType: jt808.StreamSub,
			Storage: jt808.StorageAny,
		},
		jt808.MsgAVResourceList: &jt808.AVResourceList{
			AckSerial: 21,
			Resources: []jt808.Resource{{
				Channel: 1, Start: ts.Add(-time.Hour), End: ts.Add(-50 * time.Minute),
				AlarmFlags: 0, MediaType: 0, StreamType: jt808.StreamSub,
				Storage: jt808.StorageMain, SizeBytes: 41943040,
			}},
		},
		jt808.MsgFileUploadRequest: &jt808.FileUploadRequest{
			ServerAddr: "ftp.example.in", Port: 21,
			Username: "dev-861234567890123", Password: "rotated-per-device",
			Path: "/incoming", Channel: 1,
			Start: ts.Add(-time.Hour), End: ts,
			MediaType: 0, StreamType: jt808.StreamSub, Storage: jt808.StorageMain,
			Condition: jt808.UploadAll,
		},
		jt808.MsgFileUploadComplete: &jt808.FileUploadComplete{
			AckSerial: 33, Result: jt808.UploadSucceeded,
		},

		jt808.MsgAttachmentUploadCommand: &jt808.AttachmentUploadCommand{
			ServerAddr: "attach.example.in", TCPPort: 7900,
			AlarmNumber: "ALM-0001",
		},
		jt808.MsgAttachmentInfo:         &jt808.AttachmentInfo{Payload: []byte{0x01, 0x02, 0x03}},
		jt808.MsgAttachmentFileInfo:     &jt808.AttachmentFileInfo{Payload: []byte{0x04, 0x05}},
		jt808.MsgAttachmentFileComplete: &jt808.AttachmentFileComplete{Payload: []byte{0x06}},
	}
}

// TestBootstrapFixtures writes a spec fixture for any implemented message that
// lacks one. It is a generator, not an assertion: run it with -bootstrap after
// adding a message, then run -update to fill in the expected decode.
func TestBootstrapFixtures(t *testing.T) {
	if !*bootstrap {
		t.Skip("run with -bootstrap to generate missing spec fixtures")
	}

	existing := map[jt808.MsgID]bool{}
	for _, path := range fixturePaths(t) {
		f := parseFixture(t, path)
		wire := decodeHexSection(t, f.section(t, "frame.hex"))
		fr := jt808.NewFramer(0)
		frames, err := fr.Feed(wire)
		if err != nil || len(frames) == 0 {
			continue
		}
		payload, err := jt808.DecodeFrame(nil, frames[0])
		if err != nil {
			continue
		}
		if h, _, err := jt808.DecodeHeader(payload, jt808.Options{}); err == nil {
			existing[h.MsgID] = true
		}
	}

	opts := jt808.Options{Version: jt808.Version2019}
	for id, body := range specimens() {
		if existing[id] {
			continue
		}
		wire, err := jt808.EncodeFrame(nil, jt808.Header{
			Version: jt808.Version2019, DeviceID: testIMEI, Serial: 1,
		}, body, opts)
		if err != nil {
			t.Fatalf("%s: encode specimen: %v", id, err)
		}

		name := fmt.Sprintf("%04x-%s.txtar", uint16(id), kebab(id.Name()))
		path := filepath.Join(specDir, name)
		content := fmt.Sprintf(
			"JT/T 808-2019 %s, generated specimen.\n\n"+
				"Origin: encoded by this package from a representative body, so it pins\n"+
				"behaviour rather than validating it independently. Replace with a real\n"+
				"device capture under testdata/capture/ as soon as hardware is available.\n\n"+
				"-- frame.hex --\n%s\n",
			id.Name(), wrapHex(wire))
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		t.Logf("wrote %s", path)
	}
}

func kebab(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r + 32)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func wrapHex(b []byte) string {
	var lines []string
	for i := 0; i < len(b); i += 16 {
		end := min(i+16, len(b))
		var parts []string
		for _, x := range b[i:end] {
			parts = append(parts, hex.EncodeToString([]byte{x}))
		}
		lines = append(lines, strings.Join(parts, " "))
	}
	return strings.Join(lines, "\n")
}
