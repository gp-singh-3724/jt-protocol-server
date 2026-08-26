package jt808_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

var update = flag.Bool("update", false, "regenerate spec fixtures")

// Fixtures are txtar-shaped: a free-text comment, then named sections. The
// format is parsed here rather than pulled from x/tools so that the codec's
// test dependencies stay as small as its runtime ones.
//
// Two roots with deliberately different rules:
//
//   - testdata/spec/    hand-built from the standard. -update may rewrite them.
//   - testdata/capture/ real device bytes. -update must refuse to touch them,
//     so that a failing test can never be "fixed" by accepting corrupted
//     output. Changing one requires a reviewed edit and a written reason.
const (
	specDir    = "testdata/spec"
	captureDir = "testdata/capture"
)

type fixture struct {
	path     string
	comment  string
	sections map[string]string
}

func (f *fixture) section(t *testing.T, name string) string {
	t.Helper()
	s, ok := f.sections[name]
	if !ok {
		t.Fatalf("%s: missing section %q", f.path, name)
	}
	return s
}

func parseFixture(t *testing.T, path string) *fixture {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	f := &fixture{path: path, sections: map[string]string{}}
	var name string
	var buf []string
	flush := func() {
		if name != "" {
			f.sections[name] = strings.Join(buf, "\n")
		} else {
			f.comment = strings.Join(buf, "\n")
		}
		buf = nil
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "-- ") && strings.HasSuffix(strings.TrimRight(line, " "), " --") {
			flush()
			name = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "-- "), " --"))
			continue
		}
		buf = append(buf, line)
	}
	flush()
	return f
}

func (f *fixture) write(t *testing.T) {
	t.Helper()
	if strings.Contains(f.path, captureDir) {
		t.Fatalf("%s: refusing to rewrite a device capture; captures are evidence", f.path)
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(f.comment, "\n"))
	b.WriteString("\n\n")
	for _, name := range []string{"frame.hex", "want.json"} {
		if s, ok := f.sections[name]; ok {
			b.WriteString("-- " + name + " --\n")
			b.WriteString(strings.TrimRight(s, "\n"))
			b.WriteString("\n\n")
		}
	}
	if err := os.WriteFile(f.path, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
}

func decodeHexSection(t *testing.T, s string) []byte {
	t.Helper()
	var clean strings.Builder
	for _, r := range s {
		if strings.ContainsRune("0123456789abcdefABCDEF", r) {
			clean.WriteRune(r)
		}
	}
	b, err := hex.DecodeString(clean.String())
	if err != nil {
		t.Fatalf("decode hex: %v", err)
	}
	return b
}

func fixturePaths(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, dir := range []string{specDir, captureDir} {
		matches, err := filepath.Glob(filepath.Join(dir, "*.txtar"))
		if err != nil {
			t.Fatalf("glob %s: %v", dir, err)
		}
		out = append(out, matches...)
	}
	return out
}

// TestFixtures decodes every fixture and asserts two things: the decode matches
// the recorded expectation, and re-encoding reproduces the original bytes
// exactly. The second half is what catches an encoder and decoder drifting
// apart in compensating ways.
func TestFixtures(t *testing.T) {
	paths := fixturePaths(t)
	if len(paths) == 0 {
		t.Fatal("no fixtures found; run with -update to bootstrap the spec set")
	}

	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			t.Parallel()
			f := parseFixture(t, path)
			wire := decodeHexSection(t, f.section(t, "frame.hex"))

			fr := jt808.NewFramer(0)
			frames, err := fr.Feed(wire)
			if err != nil {
				t.Fatalf("Feed() error = %v", err)
			}
			if len(frames) != 1 {
				t.Fatalf("fixture holds %d frames, want exactly 1", len(frames))
			}

			payload, err := jt808.DecodeFrame(nil, frames[0])
			if err != nil {
				t.Fatalf("DecodeFrame() error = %v", err)
			}

			msg, err := jt808.Decode(payload, jt808.Options{})
			if err != nil {
				t.Fatalf("Decode() error = %v", err)
			}
			if !msg.Decoded() {
				t.Fatalf("%s has no decoder", msg.Header.MsgID)
			}

			got, err := json.MarshalIndent(map[string]any{
				"header": msg.Header,
				"body":   msg.Body,
			}, "", "  ")
			if err != nil {
				t.Fatalf("marshal decoded message: %v", err)
			}

			if *update {
				f.sections["want.json"] = string(got)
				f.write(t)
				return
			}

			want := strings.TrimSpace(f.section(t, "want.json"))
			if strings.TrimSpace(string(got)) != want {
				t.Errorf("decode mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
			}

			// Re-encoding must reproduce the original bytes. Escaping and the
			// checksum are deterministic, so anything else is a real defect.
			reencoded, err := jt808.EncodeFrame(nil, msg.Header, msg.Body, jt808.Options{Version: msg.Header.Version})
			if err != nil {
				t.Fatalf("EncodeFrame() error = %v", err)
			}
			if !bytes.Equal(reencoded, wire) {
				t.Errorf("re-encode mismatch\n got: %s\nwant: %s", hexDump(reencoded), hexDump(wire))
			}
		})
	}
}

// TestFixtureCompleteness fails when a message has a decoder but no fixture.
// The ratio of fixtures to implemented messages is a more honest measure of
// protocol confidence than a coverage percentage.
func TestFixtureCompleteness(t *testing.T) {
	covered := map[jt808.MsgID]bool{}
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
		h, _, err := jt808.DecodeHeader(payload, jt808.Options{})
		if err != nil {
			continue
		}
		covered[h.MsgID] = true
	}

	var missing []string
	for _, id := range jt808.ImplementedIDs() {
		if !covered[id] {
			missing = append(missing, id.String())
		}
	}
	if len(missing) > 0 {
		t.Errorf("%d implemented messages have no fixture:\n  %s",
			len(missing), strings.Join(missing, "\n  "))
	}
	t.Logf("fixture coverage: %d/%d implemented messages", len(covered), len(jt808.ImplementedIDs()))
}

func hexDump(b []byte) string {
	var parts []string
	for _, x := range b {
		parts = append(parts, hex.EncodeToString([]byte{x}))
	}
	return strings.Join(parts, " ")
}
