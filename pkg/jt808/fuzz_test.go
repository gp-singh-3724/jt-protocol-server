package jt808_test

import (
	"bytes"
	"testing"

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
