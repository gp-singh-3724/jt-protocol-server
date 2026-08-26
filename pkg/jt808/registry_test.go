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
