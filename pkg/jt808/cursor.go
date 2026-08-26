package jt808

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// ErrTruncated means a read ran past the end of the body. Every length in a
// JT/T 808 frame is attacker-controlled, so this is an expected outcome rather
// than an exceptional one.
var ErrTruncated = errors.New("jt808: body truncated")

// FieldError reports a value outside the range the specification allows. It
// carries the field name and the offending value because those are exactly
// what a decode-error metric and an incident investigation need.
type FieldError struct {
	Field  string
	Value  any
	Reason string
}

func (e *FieldError) Error() string {
	return fmt.Sprintf("jt808: field %s: %v: %s", e.Field, e.Value, e.Reason)
}

// Cursor is a bounds-checked reader over a message body.
//
// Errors are sticky: once a read runs past the end, every subsequent read
// yields a zero value and Err stays set. That lets a decoder be written as a
// flat sequence of reads with a single error check at the end, which is both
// far more readable than per-field checks and much harder to get wrong — a
// forgotten check cannot produce an out-of-range read, only a zero value.
//
// A Cursor never retains the slice it was given beyond the decode call; any
// field that outlives the call is copied by the decoder.
type Cursor struct {
	b   []byte
	i   int
	err error
}

// NewCursor returns a Cursor reading b.
func NewCursor(b []byte) *Cursor { return &Cursor{b: b} }

// Err returns the first error encountered, or nil.
func (c *Cursor) Err() error { return c.err }

// Remaining reports the unread byte count. It is zero once an error is set.
func (c *Cursor) Remaining() int {
	if c.err != nil {
		return 0
	}
	return len(c.b) - c.i
}

// Offset reports how many bytes have been consumed. Useful in error messages
// when correlating against a hexdump.
func (c *Cursor) Offset() int { return c.i }

// Fail records err if no error is set yet.
func (c *Cursor) Fail(err error) {
	if c.err == nil {
		c.err = err
	}
}

// Failf records a FieldError describing an out-of-range value.
func (c *Cursor) Failf(field string, value any, reason string) {
	c.Fail(&FieldError{Field: field, Value: value, Reason: reason})
}

func (c *Cursor) take(n int) []byte {
	if c.err != nil {
		return nil
	}
	if n < 0 || c.i+n > len(c.b) {
		c.err = ErrTruncated
		return nil
	}
	out := c.b[c.i : c.i+n]
	c.i += n
	return out
}

// U8 reads one byte.
func (c *Cursor) U8() uint8 {
	p := c.take(1)
	if p == nil {
		return 0
	}
	return p[0]
}

// U16 reads a big-endian uint16.
func (c *Cursor) U16() uint16 {
	p := c.take(2)
	if p == nil {
		return 0
	}
	return binary.BigEndian.Uint16(p)
}

// U32 reads a big-endian uint32.
func (c *Cursor) U32() uint32 {
	p := c.take(4)
	if p == nil {
		return 0
	}
	return binary.BigEndian.Uint32(p)
}

// U64 reads a big-endian uint64.
func (c *Cursor) U64() uint64 {
	p := c.take(8)
	if p == nil {
		return 0
	}
	return binary.BigEndian.Uint64(p)
}

// Bytes reads n bytes and copies them. The copy is deliberate: decoders never
// retain the input slice, so anything that outlives the call must not alias it.
func (c *Cursor) Bytes(n int) []byte {
	p := c.take(n)
	if p == nil {
		return nil
	}
	out := make([]byte, n)
	copy(out, p)
	return out
}

// Peek returns the next n bytes without consuming them. The result aliases the
// input and is only valid for the duration of the decode call.
func (c *Cursor) Peek(n int) []byte {
	if c.err != nil || n < 0 || c.i+n > len(c.b) {
		return nil
	}
	return c.b[c.i : c.i+n]
}

// Skip advances past n bytes.
func (c *Cursor) Skip(n int) { c.take(n) }

// Rest reads and copies everything remaining.
func (c *Cursor) Rest() []byte {
	if c.err != nil {
		return nil
	}
	return c.Bytes(len(c.b) - c.i)
}

// BCD reads n bytes of packed BCD and returns the 2n decimal digits.
func (c *Cursor) BCD(n int) string {
	p := c.take(n)
	if p == nil {
		return ""
	}
	s, err := decodeBCD(p)
	if err != nil {
		c.Fail(err)
		return ""
	}
	return s
}

// GBK reads n bytes of GBK-encoded text and returns it as UTF-8, with trailing
// NUL and space padding removed. Text conversion happens here so that
// everything above the codec is UTF-8.
func (c *Cursor) GBK(n int) string {
	p := c.take(n)
	if p == nil {
		return ""
	}
	s, err := decodeGBK(p)
	if err != nil {
		c.Fail(err)
		return ""
	}
	return s
}

// AppendU8 appends one byte.
func AppendU8(dst []byte, v uint8) []byte { return append(dst, v) }

// AppendU16 appends a big-endian uint16.
func AppendU16(dst []byte, v uint16) []byte { return binary.BigEndian.AppendUint16(dst, v) }

// AppendU32 appends a big-endian uint32.
func AppendU32(dst []byte, v uint32) []byte { return binary.BigEndian.AppendUint32(dst, v) }

// AppendU64 appends a big-endian uint64.
func AppendU64(dst []byte, v uint64) []byte { return binary.BigEndian.AppendUint64(dst, v) }

// AppendPadded appends p truncated or NUL-padded to exactly n bytes. Fixed-width
// fields in this protocol are padded rather than length-prefixed.
func AppendPadded(dst, p []byte, n int) []byte {
	if len(p) >= n {
		return append(dst, p[:n]...)
	}
	dst = append(dst, p...)
	return append(dst, make([]byte, n-len(p))...)
}
