package jt808_test

import (
	"strings"
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// messages.yaml and body.go must agree in both directions.
//
// They drift the same way every time: a message is declared, the constants are
// generated, and the body is forgotten. The result is a decoder that returns
// "unknown message" for something the generated documentation says is
// supported — a gap that is otherwise found by a device in the field.
//
// Fixture coverage is checked separately, by TestFixtureCoverage.

func TestEveryDeclaredMessageHasADecoder(t *testing.T) {
	t.Parallel()

	var missing []string
	for _, id := range jt808.DeclaredIDs() {
		if !jt808.Implemented(id) {
			missing = append(missing, id.String())
		}
	}
	if len(missing) > 0 {
		t.Errorf("declared in messages.yaml with no decoder in body.go:\n  %s",
			strings.Join(missing, "\n  "))
	}
}

func TestNoDecoderExistsForAnUndeclaredMessage(t *testing.T) {
	t.Parallel()

	// The other direction. A body registered without a declaration would not
	// reach the generated protocol reference, so the documentation would be
	// quietly wrong about what this platform speaks.
	declared := map[jt808.MsgID]bool{}
	for _, id := range jt808.DeclaredIDs() {
		declared[id] = true
	}

	var orphans []string
	for _, id := range jt808.ImplementedIDs() {
		if !declared[id] {
			orphans = append(orphans, id.String())
		}
	}
	if len(orphans) > 0 {
		t.Errorf("decoder registered for a message messages.yaml does not declare:\n  %s",
			strings.Join(orphans, "\n  "))
	}
}

func TestAcknowledgementsAreDeclaredAndTravelTheOtherWay(t *testing.T) {
	t.Parallel()

	declared := map[jt808.MsgID]bool{}
	for _, id := range jt808.DeclaredIDs() {
		declared[id] = true
	}

	for _, id := range jt808.DeclaredIDs() {
		meta, ok := jt808.Meta(id)
		if !ok || meta.Ack == 0 {
			continue
		}
		if !declared[meta.Ack] {
			t.Errorf("%s declares acknowledgement %s, which is not itself declared", id, meta.Ack)
		}
		// An acknowledgement that travels the same way as the message it
		// answers is a transcription error: the identifier ranges encode
		// direction, so this catches a mistyped hex digit.
		if jt808.DirectionOf(id) == jt808.DirectionOf(meta.Ack) {
			t.Errorf("%s is acknowledged by %s, but both travel %s",
				id, meta.Ack, jt808.DirectionOf(id))
		}
	}
}

// A multi-area 0x8600 from a vendor that omits the 2019 name trailer must not
// silently mis-frame. "Take the trailer only if bytes remain" is vacuous when
// what remains is the next area: the guard is always satisfied and the
// decoder reads the next identifier as this area's name length, shifting
// every later field by two bytes into something that still looks plausible.
func TestAMultiAreaBodyWithNoNameTrailerFailsRatherThanMisframing(t *testing.T) {
	t.Parallel()

	// policy=append, count=2, then two circular areas with attr=0 (no time, no
	// speed) and no 2019 name trailer.
	body := []byte{
		0x01, 0x02,
		0x00, 0x00, 0x1b, 0x59, 0x00, 0x00,
		0x01, 0xb4, 0x9d, 0x0c, 0x04, 0x9a, 0x1d, 0xa8, 0x00, 0x00, 0x00, 0xfa,
		0x00, 0x00, 0x1b, 0x5a, 0x00, 0x00,
		0x01, 0xb4, 0x9d, 0x0c, 0x04, 0x9a, 0x1d, 0xa8, 0x00, 0x00, 0x00, 0xfa,
	}

	var out jt808.SetCircularArea
	err := out.DecodeBody(jt808.NewCursor(body), jt808.Options{Version: jt808.Version2019})

	if err == nil && len(out.Areas) == 2 &&
		out.Areas[0].ID == 7001 && out.Areas[1].ID == 7002 {
		t.Fatal("decoded cleanly; the fixture was meant to be missing its trailers")
	}
	if err == nil {
		t.Fatalf("silently mis-framed into %d areas: %+v", len(out.Areas), out.Areas)
	}
}

// The same body with the trailers present must decode exactly.
func TestAMultiAreaBodyWithNameTrailersDecodes(t *testing.T) {
	t.Parallel()

	body := []byte{
		0x01, 0x02,
		0x00, 0x00, 0x1b, 0x59, 0x00, 0x00,
		0x01, 0xb4, 0x9d, 0x0c, 0x04, 0x9a, 0x1d, 0xa8, 0x00, 0x00, 0x00, 0xfa,
		0x00, 0x00, // name length 0
		0x00, 0x00, 0x1b, 0x5a, 0x00, 0x00,
		0x01, 0xb4, 0x9d, 0x0c, 0x04, 0x9a, 0x1d, 0xa8, 0x00, 0x00, 0x00, 0xfa,
		0x00, 0x00,
	}

	var out jt808.SetCircularArea
	if err := out.DecodeBody(jt808.NewCursor(body), jt808.Options{Version: jt808.Version2019}); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Areas) != 2 {
		t.Fatalf("got %d areas, want 2", len(out.Areas))
	}
	if out.Areas[0].ID != 7001 || out.Areas[1].ID != 7002 {
		t.Errorf("ids = %d, %d; want 7001, 7002", out.Areas[0].ID, out.Areas[1].ID)
	}
	if out.Areas[1].RadiusM != 250 {
		t.Errorf("second area radius = %d, want 250 — fields shifted", out.Areas[1].RadiusM)
	}
}
