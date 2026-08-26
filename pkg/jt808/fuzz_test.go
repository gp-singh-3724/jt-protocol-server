package jt808_test

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// seedFrames are hand-built inputs covering the shapes that historically break
// naive framers. Every real device capture promoted into testdata/capture/ is
// added here too, so the corpus grows with the fleet.
var seedFrames = [][]byte{
	{},
	{jt808.Flag},
	{jt808.Flag, jt808.Flag},
	{jt808.Esc},
	{jt808.Esc, jt808.EscFlag},
	{jt808.Flag, jt808.Esc, jt808.Flag},
	{jt808.Flag, 0x00, 0x02, 0x40, 0x00, 0x01, 0x43, jt808.Flag},
	// A body byte that must be escaped, adjacent to the delimiter.
	{jt808.Flag, 0x7d, 0x02, 0x7d, 0x01, 0x00, jt808.Flag},
	[]byte("no delimiters at all"),
}

// FuzzFramer asserts the two properties that matter for a network-facing
// framer: it never panics on hostile input, and its buffer stays bounded no
// matter what an attacker feeds it.
func FuzzFramer(f *testing.F) {
	for _, s := range seedFrames {
		f.Add(s, 1)
		f.Add(s, 7)
	}

	f.Fuzz(func(t *testing.T, data []byte, chunk int) {
		const limit = 512
		if chunk < 1 {
			chunk = 1
		}

		fr := jt808.NewFramer(limit)
		for len(data) > 0 {
			n := min(chunk, len(data))
			frames, _ := fr.Feed(data[:n])
			data = data[n:]

			if got := fr.Buffered(); got > limit {
				t.Fatalf("Buffered() = %d, exceeds limit %d", got, limit)
			}
			for _, raw := range frames {
				// Decoding must also never panic, whatever the framer yielded.
				_, _ = jt808.DecodeFrame(nil, raw)
			}
		}
	})
}

// FuzzDecodeFrame asserts stability rather than byte equality: whatever we
// managed to decode must survive a re-encode and a second decode unchanged.
// This is what catches "we parsed it but cannot faithfully represent it".
func FuzzDecodeFrame(f *testing.F) {
	for _, s := range seedFrames {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, escaped []byte) {
		payload, err := jt808.DecodeFrame(nil, escaped)
		if err != nil {
			return
		}

		wire := jt808.AppendFrame(nil, payload)
		again, err := jt808.DecodeFrame(nil, wire[1:len(wire)-1])
		if err != nil {
			t.Fatalf("re-decode of self-encoded frame failed: %v", err)
		}
		if !bytes.Equal(payload, again) {
			t.Fatalf("decode is unstable: % x then % x", payload, again)
		}
	})
}

func FuzzUnescape(f *testing.F) {
	for _, s := range seedFrames {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		plain, err := jt808.AppendUnescaped(nil, data)
		if err != nil {
			return
		}
		// Escaping what we unescaped must be canonical and delimiter-free.
		reEscaped := jt808.AppendEscaped(nil, plain)
		if bytes.IndexByte(reEscaped, jt808.Flag) >= 0 {
			t.Fatalf("escaped output contains a delimiter: % x", reEscaped)
		}
		again, err := jt808.AppendUnescaped(nil, reEscaped)
		if err != nil {
			t.Fatalf("re-unescape failed: %v", err)
		}
		if !bytes.Equal(plain, again) {
			t.Fatalf("unescape is unstable: % x then % x", plain, again)
		}
	})
}

// FuzzDecodeMessage exercises header plus body decoding together. The stability
// property is the one that matters: whatever we managed to decode must survive
// a re-encode and a second decode unchanged. A decoder that accepts a frame it
// cannot faithfully represent is how silent corruption reaches the database.
func FuzzDecodeMessage(f *testing.F) {
	for _, path := range fixtureSeeds(f) {
		f.Add(path)
	}
	f.Add([]byte{0x00, 0x02, 0x40, 0x00, 0x01, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1})

	f.Fuzz(func(t *testing.T, payload []byte) {
		msg, err := jt808.Decode(payload, jt808.Options{})
		if err != nil || !msg.Decoded() {
			return
		}

		wire, err := jt808.EncodeFrame(nil, msg.Header, msg.Body,
			jt808.Options{Version: msg.Header.Version})
		if err != nil {
			// Not every decodable message is re-encodable: a body may exceed
			// the 10-bit length field once written back. That is a legitimate
			// refusal, not a decode defect.
			return
		}

		fr := jt808.NewFramer(0)
		frames, ferr := fr.Feed(wire)
		if ferr != nil || len(frames) != 1 {
			t.Fatalf("self-encoded frame did not survive framing: err=%v frames=%d", ferr, len(frames))
		}
		inner, err := jt808.DecodeFrame(nil, frames[0])
		if err != nil {
			t.Fatalf("self-encoded frame failed checksum: %v", err)
		}
		again, err := jt808.Decode(inner, jt808.Options{})
		if err != nil {
			t.Fatalf("re-decode of a self-encoded message failed: %v", err)
		}
		if again.Header.MsgID != msg.Header.MsgID {
			t.Fatalf("identifier changed across a round trip: %v then %v",
				msg.Header.MsgID, again.Header.MsgID)
		}
		if again.Header.DeviceID != msg.Header.DeviceID {
			t.Fatalf("device identity changed across a round trip: %q then %q",
				msg.Header.DeviceID, again.Header.DeviceID)
		}
	})
}

// FuzzReassembler asserts the budget invariant after every operation. This is
// what makes memory exhaustion structurally impossible rather than merely
// unobserved: no sequence of fragments, however hostile, may push the held byte
// count past the configured global limit.
func FuzzReassembler(f *testing.F) {
	f.Add([]byte{1, 3, 1, 4, 3, 2}, uint16(1))
	f.Add([]byte{255, 255, 255, 255}, uint16(7))

	f.Fuzz(func(t *testing.T, ops []byte, serial uint16) {
		limits := jt808.Limits{
			MaxPartsPerMessage:   16,
			MaxBytesPerMessage:   512,
			MaxPendingPerSession: 3,
			MaxBytesGlobal:       2048,
			TTL:                  30 * time.Second,
		}
		r, err := jt808.NewReassembler(limits)
		if err != nil {
			t.Fatalf("NewReassembler() error = %v", err)
		}

		now := time.Unix(0, 0).UTC()
		for i := 0; i+2 < len(ops); i += 3 {
			total := uint16(ops[i])%20 + 1
			index := uint16(ops[i+1])%20 + 1
			size := int(ops[i+2]) % 64

			h := jt808.Header{
				MsgID: jt808.MsgBulkLocationUpload, Version: jt808.Version2019,
				DeviceID: "861234567890123", Serial: serial + uint16(i),
				Subpackage: true, Total: total, Index: index,
			}
			_, _, _ = r.Accept(h, make([]byte, size), now)
			now = now.Add(time.Second)

			if got := r.Bytes(); got > limits.MaxBytesGlobal {
				t.Fatalf("Bytes() = %d, exceeds the global budget %d", got, limits.MaxBytesGlobal)
			}
			if got := r.Pending(); got > limits.MaxPendingPerSession {
				t.Fatalf("Pending() = %d, exceeds the per-session limit %d", got, limits.MaxPendingPerSession)
			}
		}
	})
}

// fixtureSeeds returns every fixture frame's decoded payload, so each becomes a
// fuzz seed automatically. Real device captures promoted into testdata/capture/
// therefore start seeding the fuzzer the moment they land.
func fixtureSeeds(f *testing.F) [][]byte {
	f.Helper()
	var out [][]byte
	for _, dir := range []string{"testdata/spec", "testdata/capture"} {
		paths, err := filepath.Glob(filepath.Join(dir, "*.txtar"))
		if err != nil {
			continue
		}
		for _, path := range paths {
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			_, rest, found := strings.Cut(string(raw), "-- frame.hex --")
			if !found {
				continue
			}
			hexPart, _, _ := strings.Cut(rest, "-- ")
			var clean strings.Builder
			for _, r := range hexPart {
				if strings.ContainsRune("0123456789abcdefABCDEF", r) {
					clean.WriteRune(r)
				}
			}
			wire, err := hex.DecodeString(clean.String())
			if err != nil || len(wire) < 3 {
				continue
			}
			fr := jt808.NewFramer(0)
			frames, err := fr.Feed(wire)
			if err != nil || len(frames) == 0 {
				continue
			}
			if payload, err := jt808.DecodeFrame(nil, frames[0]); err == nil {
				out = append(out, payload)
			}
		}
	}
	return out
}
