package jt1078_test

import (
	"bytes"
	"errors"
	"testing"

	"pgregory.net/rapid"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt1078"
)

const testSIM = "861234567890"

// TestHeaderLengthVariesByDataType is the property this package exists to get
// right. Audio omits the two interval fields video carries; transparent data
// omits the timestamp as well. Assuming the video length on an audio packet
// reads four bytes of payload as intervals on every single one.
func TestHeaderLengthVariesByDataType(t *testing.T) {
	tests := []struct {
		name     string
		dataType jt1078.DataType
		wantLen  int
	}{
		{"video I frame", jt1078.DataVideoI, jt1078.HeaderLenVideo},
		{"video P frame", jt1078.DataVideoP, jt1078.HeaderLenVideo},
		{"video B frame", jt1078.DataVideoB, jt1078.HeaderLenVideo},
		{"audio", jt1078.DataAudio, jt1078.HeaderLenAudio},
		{"transparent", jt1078.DataTransparent, jt1078.HeaderLenPassthru},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload := []byte{0xde, 0xad, 0xbe, 0xef}
			p := &jt1078.Packet{
				PayloadType: jt1078.PayloadH264, Sequence: 7, SIM: testSIM,
				Channel: 1, DataType: tt.dataType, Fragment: jt1078.FragmentWhole,
				Timestamp: 1756300000000, LastIFrameInterval: 40, LastFrameInterval: 33,
				Payload: payload,
			}
			wire, err := jt1078.Append(nil, p)
			if err != nil {
				t.Fatalf("Append() error = %v", err)
			}
			if got := len(wire) - len(payload); got != tt.wantLen {
				t.Errorf("header is %d bytes, want %d", got, tt.wantLen)
			}

			got, n, err := jt1078.Decode(wire)
			if err != nil {
				t.Fatalf("Decode() error = %v", err)
			}
			if n != len(wire) {
				t.Errorf("consumed %d bytes, want %d", n, len(wire))
			}
			if got.DataType != tt.dataType {
				t.Errorf("DataType = %v, want %v", got.DataType, tt.dataType)
			}
			if !bytes.Equal(got.Payload, payload) {
				t.Errorf("Payload = % x, want % x", got.Payload, payload)
			}
			if got.HeaderLen() != tt.wantLen {
				t.Errorf("HeaderLen() = %d, want %d", got.HeaderLen(), tt.wantLen)
			}
		})
	}
}

// TestAudioPacketDoesNotEatPayload is the concrete regression for the
// variable-length trap: parsing an audio packet as though it were video would
// silently consume four payload bytes as interval fields.
func TestAudioPacketDoesNotEatPayload(t *testing.T) {
	payload := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}
	p := &jt1078.Packet{
		PayloadType: jt1078.PayloadG711A, SIM: testSIM, Channel: 2,
		DataType: jt1078.DataAudio, Fragment: jt1078.FragmentWhole,
		Timestamp: 1756300000000, Payload: payload,
	}
	wire, err := jt1078.Append(nil, p)
	if err != nil {
		t.Fatalf("Append() error = %v", err)
	}

	got, _, err := jt1078.Decode(wire)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if !bytes.Equal(got.Payload, payload) {
		t.Fatalf("Payload = % x, want % x — audio parsed with the video header length", got.Payload, payload)
	}
	if got.LastIFrameInterval != 0 || got.LastFrameInterval != 0 {
		t.Errorf("audio packet reported intervals %d/%d; those fields are video-only",
			got.LastIFrameInterval, got.LastFrameInterval)
	}
}

func TestDecodeRejects(t *testing.T) {
	valid := func(t *testing.T) []byte {
		t.Helper()
		w, err := jt1078.Append(nil, &jt1078.Packet{
			PayloadType: jt1078.PayloadH264, SIM: testSIM, DataType: jt1078.DataVideoI,
			Fragment: jt1078.FragmentWhole, Payload: []byte{1, 2, 3},
		})
		if err != nil {
			t.Fatalf("Append() error = %v", err)
		}
		return w
	}

	t.Run("wrong marker", func(t *testing.T) {
		w := valid(t)
		w[0] = 0xff
		if _, _, err := jt1078.Decode(w); !errors.Is(err, jt1078.ErrBadMagic) {
			t.Errorf("error = %v, want ErrBadMagic", err)
		}
	})

	t.Run("truncated header", func(t *testing.T) {
		w := valid(t)
		if _, _, err := jt1078.Decode(w[:20]); !errors.Is(err, jt1078.ErrShortPacket) {
			t.Errorf("error = %v, want ErrShortPacket", err)
		}
	})

	t.Run("truncated payload", func(t *testing.T) {
		w := valid(t)
		if _, _, err := jt1078.Decode(w[:len(w)-1]); !errors.Is(err, jt1078.ErrShortPacket) {
			t.Errorf("error = %v, want ErrShortPacket", err)
		}
	})

	t.Run("payload length beyond the maximum", func(t *testing.T) {
		w := valid(t)
		// The body length is the last two header bytes before the payload.
		off := jt1078.HeaderLenVideo - 2
		w[off], w[off+1] = 0xff, 0xff
		if _, _, err := jt1078.Decode(w); !errors.Is(err, jt1078.ErrBodyTooLarge) {
			t.Errorf("error = %v, want ErrBodyTooLarge", err)
		}
	})

	t.Run("invalid BCD in the SIM field", func(t *testing.T) {
		w := valid(t)
		w[8] = 0xaf
		if _, _, err := jt1078.Decode(w); !errors.Is(err, jt1078.ErrInvalidBCD) {
			t.Errorf("error = %v, want ErrInvalidBCD", err)
		}
	})
}

// TestBrowserPlayableGatesLiveCodecs pins ADR-0013: H.265 is permitted for
// recording but not for live streaming, because transcoding thousands of
// concurrent streams is not viable.
func TestBrowserPlayableGatesLiveCodecs(t *testing.T) {
	if !jt1078.PayloadH264.BrowserPlayable() {
		t.Error("H.264 must be playable; it is the only universally decodable live codec")
	}
	if jt1078.PayloadH265.BrowserPlayable() {
		t.Error("H.265 reported as browser-playable; live streaming it would require transcoding")
	}
	if !jt1078.PayloadG711A.BrowserPlayable() {
		t.Error("G.711A must be playable; it is the audio codec the devices emit")
	}
}

func genPacket() *rapid.Generator[*jt1078.Packet] {
	return rapid.Custom(func(t *rapid.T) *jt1078.Packet {
		dt := rapid.SampledFrom([]jt1078.DataType{
			jt1078.DataVideoI, jt1078.DataVideoP, jt1078.DataVideoB,
			jt1078.DataAudio, jt1078.DataTransparent,
		}).Draw(t, "dataType")

		return &jt1078.Packet{
			Marker:      rapid.Bool().Draw(t, "marker"),
			PayloadType: jt1078.PayloadType(rapid.Uint8Range(0, 127).Draw(t, "pt")),
			Sequence:    rapid.Uint16().Draw(t, "seq"),
			SIM:         testSIM,
			Channel:     rapid.Uint8().Draw(t, "channel"),
			DataType:    dt,
			Fragment: rapid.SampledFrom([]jt1078.Fragment{
				jt1078.FragmentWhole, jt1078.FragmentFirst,
				jt1078.FragmentLast, jt1078.FragmentMiddle,
			}).Draw(t, "fragment"),
			Timestamp:          rapid.Uint64Range(0, 1<<48).Draw(t, "ts"),
			LastIFrameInterval: rapid.Uint16().Draw(t, "iInterval"),
			LastFrameInterval:  rapid.Uint16().Draw(t, "frameInterval"),
			Payload:            rapid.SliceOfN(rapid.Byte(), 0, 256).Draw(t, "payload"),
		}
	})
}

func TestPacketRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p := genPacket().Draw(t, "packet")

		wire, err := jt1078.Append(nil, p)
		if err != nil {
			t.Fatalf("Append() error = %v", err)
		}
		got, n, err := jt1078.Decode(wire)
		if err != nil {
			t.Fatalf("Decode() error = %v", err)
		}
		if n != len(wire) {
			t.Fatalf("consumed %d of %d bytes", n, len(wire))
		}
		if got.DataType != p.DataType || got.Fragment != p.Fragment {
			t.Fatalf("type = %v/%v, want %v/%v", got.DataType, got.Fragment, p.DataType, p.Fragment)
		}
		if !bytes.Equal(got.Payload, p.Payload) {
			t.Fatalf("payload = % x, want % x", got.Payload, p.Payload)
		}
		// Fields absent for this data type must decode as zero, not as
		// whatever the following bytes happened to be.
		if p.DataType == jt1078.DataTransparent && got.Timestamp != 0 {
			t.Fatalf("transparent packet decoded a timestamp of %d", got.Timestamp)
		}
		if !p.DataType.Video() && (got.LastIFrameInterval != 0 || got.LastFrameInterval != 0) {
			t.Fatalf("non-video packet decoded intervals %d/%d", got.LastIFrameInterval, got.LastFrameInterval)
		}
	})
}

func FuzzDecodePacket(f *testing.F) {
	for _, dt := range []jt1078.DataType{jt1078.DataVideoI, jt1078.DataAudio, jt1078.DataTransparent} {
		w, err := jt1078.Append(nil, &jt1078.Packet{
			PayloadType: jt1078.PayloadH264, SIM: testSIM, DataType: dt,
			Fragment: jt1078.FragmentWhole, Payload: []byte{1, 2, 3, 4},
		})
		if err == nil {
			f.Add(w)
		}
	}
	f.Add([]byte{0x30, 0x31, 0x63, 0x64})
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		p, n, err := jt1078.Decode(data)
		if err != nil {
			return
		}
		if n <= 0 || n > len(data) {
			t.Fatalf("Decode consumed %d of %d bytes", n, len(data))
		}
		// Whatever decoded must survive a re-encode unchanged.
		wire, err := jt1078.Append(nil, p)
		if err != nil {
			return
		}
		again, _, err := jt1078.Decode(wire)
		if err != nil {
			t.Fatalf("re-decode of a self-encoded packet failed: %v", err)
		}
		if !bytes.Equal(again.Payload, p.Payload) || again.DataType != p.DataType {
			t.Fatal("decode is unstable across a round trip")
		}
	})
}
