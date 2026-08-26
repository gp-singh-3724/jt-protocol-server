package jt808_test

import (
	"bytes"
	"errors"
	"testing"

	"pgregory.net/rapid"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

func TestChecksum(t *testing.T) {
	tests := []struct {
		name string
		in   []byte
		want byte
	}{
		{"empty", nil, 0x00},
		{"single", []byte{0x42}, 0x42},
		{"cancelling pair", []byte{0xff, 0xff}, 0x00},
		{"heartbeat header", []byte{0x00, 0x02, 0x40, 0x00, 0x01}, 0x43},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := jt808.Checksum(tt.in); got != tt.want {
				t.Errorf("Checksum() = %02x, want %02x", got, tt.want)
			}
		})
	}
}

func TestEscaping(t *testing.T) {
	tests := []struct {
		name    string
		plain   []byte
		escaped []byte
	}{
		{"no special bytes", []byte{0x01, 0x02, 0x03}, []byte{0x01, 0x02, 0x03}},
		{"flag", []byte{0x7e}, []byte{0x7d, 0x02}},
		{"escape", []byte{0x7d}, []byte{0x7d, 0x01}},
		{"both", []byte{0x7e, 0x7d}, []byte{0x7d, 0x02, 0x7d, 0x01}},
		{"escaped escape prefix", []byte{0x7d, 0x02}, []byte{0x7d, 0x01, 0x02}},
		{"empty", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := jt808.AppendEscaped(nil, tt.plain); !bytes.Equal(got, tt.escaped) {
				t.Errorf("AppendEscaped() = % x, want % x", got, tt.escaped)
			}
			got, err := jt808.AppendUnescaped(nil, tt.escaped)
			if err != nil {
				t.Fatalf("AppendUnescaped() error = %v", err)
			}
			if !bytes.Equal(got, tt.plain) {
				t.Errorf("AppendUnescaped() = % x, want % x", got, tt.plain)
			}
		})
	}
}

func TestUnescapeRejectsMalformed(t *testing.T) {
	tests := []struct {
		name    string
		in      []byte
		wantErr error
	}{
		{"dangling escape", []byte{0x01, 0x7d}, jt808.ErrTrailingEscape},
		{"bare escape", []byte{0x7d}, jt808.ErrTrailingEscape},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := jt808.AppendUnescaped(nil, tt.in); !errors.Is(err, tt.wantErr) {
				t.Errorf("AppendUnescaped() error = %v, want %v", err, tt.wantErr)
			}
		})
	}

	t.Run("unknown sequence", func(t *testing.T) {
		_, err := jt808.AppendUnescaped(nil, []byte{0x00, 0x7d, 0x09})
		var escErr *jt808.EscapeError
		if !errors.As(err, &escErr) {
			t.Fatalf("AppendUnescaped() error = %v, want *EscapeError", err)
		}
		if escErr.Offset != 1 || escErr.Next != 0x09 {
			t.Errorf("EscapeError = %+v, want offset 1 next 0x09", *escErr)
		}
	})
}

func TestDecodeFrame(t *testing.T) {
	payload := []byte{0x00, 0x02, 0x40, 0x00, 0x01}
	wire := jt808.AppendFrame(nil, payload)
	// Strip the delimiters the framer would have consumed.
	escaped := wire[1 : len(wire)-1]

	got, err := jt808.DecodeFrame(nil, escaped)
	if err != nil {
		t.Fatalf("DecodeFrame() error = %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("DecodeFrame() = % x, want % x", got, payload)
	}
}

func TestDecodeFrameRejects(t *testing.T) {
	t.Run("short", func(t *testing.T) {
		if _, err := jt808.DecodeFrame(nil, []byte{0x01}); !errors.Is(err, jt808.ErrShortFrame) {
			t.Errorf("error = %v, want ErrShortFrame", err)
		}
	})

	t.Run("checksum", func(t *testing.T) {
		payload := []byte{0x01, 0x02, 0x03}
		escaped := append(append([]byte{}, payload...), jt808.Checksum(payload)^0xff)
		_, err := jt808.DecodeFrame(nil, escaped)
		var csErr *jt808.ChecksumError
		if !errors.As(err, &csErr) {
			t.Fatalf("error = %v, want *ChecksumError", err)
		}
		if csErr.Want == csErr.Got {
			t.Errorf("ChecksumError reports matching values %+v", *csErr)
		}
	})
}

// genPayload draws a plausible unescaped frame payload. Bytes are drawn from a
// skewed alphabet so that Flag and Esc appear far more often than they would by
// chance — escape handling is the point of most of these properties.
func genPayload() *rapid.Generator[[]byte] {
	return rapid.Custom(func(t *rapid.T) []byte {
		n := rapid.IntRange(1, 64).Draw(t, "len")
		out := make([]byte, n)
		for i := range out {
			out[i] = rapid.SampledFrom([]byte{
				0x7e, 0x7d, 0x00, 0x01, 0x02, 0xff, 0x40, 0x81,
			}).Draw(t, "byte")
		}
		return out
	})
}

// TestFramerChunkInvariant is the highest-value property in this package. TCP
// delivers the stream with arbitrary segment boundaries, including boundaries
// that fall between an escape byte and the byte it escapes. The framer must
// recover exactly the frames that were sent, no matter how the stream is cut.
func TestFramerChunkInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		payloads := rapid.SliceOfN(genPayload(), 1, 12).Draw(t, "payloads")

		var stream []byte
		for _, p := range payloads {
			stream = jt808.AppendFrame(stream, p)
		}

		sizes := rapid.SliceOfN(rapid.IntRange(1, 17), 1, 64).Draw(t, "chunkSizes")

		f := jt808.NewFramer(0)
		var got [][]byte
		for _, chunk := range chunkify(stream, sizes) {
			frames, err := f.Feed(chunk)
			if err != nil {
				t.Fatalf("Feed() error = %v", err)
			}
			for _, fr := range frames {
				payload, err := jt808.DecodeFrame(nil, fr)
				if err != nil {
					t.Fatalf("DecodeFrame() error = %v", err)
				}
				got = append(got, payload)
			}
		}

		if len(got) != len(payloads) {
			t.Fatalf("recovered %d frames, sent %d", len(got), len(payloads))
		}
		for i := range payloads {
			if !bytes.Equal(got[i], payloads[i]) {
				t.Fatalf("frame %d = % x, want % x", i, got[i], payloads[i])
			}
		}
	})
}

// TestFrameRoundTrip asserts that encoding is canonical: re-encoding a decoded
// frame reproduces the original bytes exactly. Where this fails there is a
// non-canonical encoding that needs a deliberate decision.
func TestFrameRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		payload := genPayload().Draw(t, "payload")

		wire := jt808.AppendFrame(nil, payload)
		if bytes.Contains(wire[1:len(wire)-1], []byte{jt808.Flag}) {
			t.Fatalf("escaped body contains a delimiter: % x", wire)
		}

		decoded, err := jt808.DecodeFrame(nil, wire[1:len(wire)-1])
		if err != nil {
			t.Fatalf("DecodeFrame() error = %v", err)
		}
		if !bytes.Equal(decoded, payload) {
			t.Fatalf("round trip = % x, want % x", decoded, payload)
		}
		if again := jt808.AppendFrame(nil, decoded); !bytes.Equal(again, wire) {
			t.Fatalf("re-encode = % x, want % x", again, wire)
		}
	})
}

func TestEscapeRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		in := rapid.SliceOfN(rapid.Byte(), 0, 128).Draw(t, "bytes")
		escaped := jt808.AppendEscaped(nil, in)
		if bytes.IndexByte(escaped, jt808.Flag) >= 0 {
			t.Fatalf("escaped output contains a delimiter: % x", escaped)
		}
		out, err := jt808.AppendUnescaped(nil, escaped)
		if err != nil {
			t.Fatalf("AppendUnescaped() error = %v", err)
		}
		if !bytes.Equal(out, in) {
			t.Fatalf("round trip = % x, want % x", out, in)
		}
	})
}

// TestChecksumSensitivity flips every bit of every payload byte and asserts the
// frame stops verifying. This pins the checksum's byte range: a checksum
// computed over the wrong span would leave some of these flips undetected.
func TestChecksumSensitivity(t *testing.T) {
	payload := []byte{0x00, 0x02, 0x40, 0x00, 0x01, 0x13, 0x80, 0x00, 0x7b}

	for i := range payload {
		for bit := range 8 {
			corrupt := bytes.Clone(payload)
			corrupt[i] ^= 1 << bit

			escaped := jt808.AppendEscaped(nil, corrupt)
			escaped = jt808.AppendEscaped(escaped, []byte{jt808.Checksum(payload)})

			if _, err := jt808.DecodeFrame(nil, escaped); err == nil {
				t.Errorf("byte %d bit %d: corruption not detected", i, bit)
			}
		}
	}
}

func TestFramerBoundsMemory(t *testing.T) {
	const limit = 64
	f := jt808.NewFramer(limit)

	// A stream that opens a frame and never closes it must not grow without
	// bound: this is the memory-exhaustion vector across 100k connections.
	if _, err := f.Feed([]byte{jt808.Flag}); err != nil {
		t.Fatalf("Feed() error = %v", err)
	}
	var lastErr error
	for range 100 {
		if _, err := f.Feed(bytes.Repeat([]byte{0x41}, 32)); err != nil {
			lastErr = err
		}
		if f.Buffered() > limit {
			t.Fatalf("Buffered() = %d, exceeds limit %d", f.Buffered(), limit)
		}
	}
	if !errors.Is(lastErr, jt808.ErrFrameTooLarge) {
		t.Errorf("error = %v, want ErrFrameTooLarge", lastErr)
	}
}

func TestFramerResyncsAfterGarbage(t *testing.T) {
	payload := []byte{0x00, 0x02, 0x40, 0x00, 0x01}
	stream := append([]byte("garbage before any delimiter"), jt808.AppendFrame(nil, payload)...)

	f := jt808.NewFramer(0)
	frames, err := f.Feed(stream)
	if err != nil {
		t.Fatalf("Feed() error = %v", err)
	}
	if len(frames) != 1 {
		t.Fatalf("recovered %d frames, want 1", len(frames))
	}
	got, err := jt808.DecodeFrame(nil, frames[0])
	if err != nil {
		t.Fatalf("DecodeFrame() error = %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("payload = % x, want % x", got, payload)
	}
	if f.Stats().Discarded == 0 {
		t.Error("Stats().Discarded = 0, want the leading garbage counted")
	}
}

// TestFramerSkipsEmptySegments covers back-to-back delimiters, which devices
// emit as padding between messages.
func TestFramerSkipsEmptySegments(t *testing.T) {
	payload := []byte{0x01, 0x02}
	var stream []byte
	stream = append(stream, jt808.Flag, jt808.Flag, jt808.Flag)
	stream = jt808.AppendFrame(stream, payload)
	stream = append(stream, jt808.Flag, jt808.Flag)

	f := jt808.NewFramer(0)
	frames, err := f.Feed(stream)
	if err != nil {
		t.Fatalf("Feed() error = %v", err)
	}
	if len(frames) != 1 {
		t.Fatalf("recovered %d frames, want 1", len(frames))
	}
}

func chunkify(stream []byte, sizes []int) [][]byte {
	var out [][]byte
	for i := 0; len(stream) > 0; i++ {
		n := min(sizes[i%len(sizes)], len(stream))
		out = append(out, stream[:n])
		stream = stream[n:]
	}
	return out
}

func BenchmarkFramerFeed(b *testing.B) {
	payload := bytes.Repeat([]byte{0x41}, 60)
	stream := jt808.AppendFrame(nil, payload)
	f := jt808.NewFramer(0)

	b.ReportAllocs()
	b.SetBytes(int64(len(stream)))
	for b.Loop() {
		if _, err := f.Feed(stream); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecodeFrame(b *testing.B) {
	payload := bytes.Repeat([]byte{0x41}, 60)
	wire := jt808.AppendFrame(nil, payload)
	escaped := wire[1 : len(wire)-1]
	dst := make([]byte, 0, 128)

	b.ReportAllocs()
	for b.Loop() {
		if _, err := jt808.DecodeFrame(dst[:0], escaped); err != nil {
			b.Fatal(err)
		}
	}
}
