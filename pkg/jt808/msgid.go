package jt808

import (
	"slices"
	"strconv"
)

//go:generate go run ../../tools/gen

// MsgID identifies a JT/T 808 message type. The generated constants live in
// msgid_gen.go; messages.yaml is the source both are derived from.
type MsgID uint16

// String renders an identifier as hex and, where known, its semantic name —
// "0x0200 (LocationReport)". Log both: the hex is what appears in a capture,
// the name is what a reader understands.
func (m MsgID) String() string {
	hex := "0x" + pad4(strconv.FormatUint(uint64(m), 16))
	if name, ok := msgNames[m]; ok {
		return hex + " (" + name + ")"
	}
	return hex + " (unknown)"
}

// Name returns the semantic name, or the empty string for an unrecognised
// identifier. Callers that need to branch on recognition should use Known.
func (m MsgID) Name() string { return msgNames[m] }

// Known reports whether this identifier appears in messages.yaml. Unknown
// identifiers are expected in production — vendors invent them — and must be
// counted and skipped rather than treated as fatal.
func (m MsgID) Known() bool {
	_, ok := msgNames[m]
	return ok
}

// Direction is the side of the link a message originates from.
type Direction uint8

// Message directions.
const (
	// Uplink travels from terminal to platform (0x0xxx, 0x1xxx).
	Uplink Direction = iota
	// Downlink travels from platform to terminal (0x8xxx, 0x9xxx).
	Downlink
)

// String implements fmt.Stringer.
func (d Direction) String() string {
	if d == Uplink {
		return "up"
	}
	return "down"
}

// MessageMeta carries the per-message facts declared in messages.yaml.
type MessageMeta struct {
	// Name is the semantic name, without the Msg prefix.
	Name string
	// Dir is the direction this message legitimately travels in.
	Dir Direction
	// Family is "808", "1078", or "jsatl".
	Family string
	// Subpackage reports whether this message is commonly split across frames.
	Subpackage bool
	// Ack is the identifier that acknowledges this message, or zero when the
	// general response (0x0001 / 0x8001) does.
	Ack MsgID
}

// Meta returns the declared facts for an identifier.
func Meta(m MsgID) (MessageMeta, bool) {
	meta, ok := msgMeta[m]
	return meta, ok
}

// DeclaredIDs returns every identifier messages.yaml declares, sorted, so that
// the registry and the documentation can be checked against the same list.
func DeclaredIDs() []MsgID {
	out := make([]MsgID, 0, len(msgMeta))
	for id := range msgMeta {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// DirectionOf reports the direction implied by the identifier's range. This is
// derived from the encoding rather than from the registry, so it also answers
// for unknown identifiers.
func DirectionOf(m MsgID) Direction {
	if m&0x8000 != 0 {
		return Downlink
	}
	return Uplink
}

func pad4(s string) string {
	for len(s) < 4 {
		s = "0" + s
	}
	return s
}
