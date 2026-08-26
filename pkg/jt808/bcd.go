package jt808

import (
	"errors"
	"strings"
	"time"
)

// ErrInvalidBCD means a nibble outside 0-9 appeared where packed decimal was
// expected. Vendors that send ASCII into a BCD field trip this, which is
// exactly the signal a quirk profile needs.
var ErrInvalidBCD = errors.New("jt808: invalid BCD nibble")

// BeijingOffset is the fixed offset that JT/T 808 timestamps are specified in.
//
// This is UTC+8 regardless of where the vehicle is. Devices sold into India
// commonly leave their clock in Beijing time, so the value on the wire is
// interpreted with this offset and normalised to UTC on ingest. Server receive
// time remains authoritative for ordering — see invariant 10.
var BeijingOffset = time.FixedZone("UTC+8", 8*60*60)

func decodeBCD(p []byte) (string, error) {
	var b strings.Builder
	b.Grow(len(p) * 2)
	for _, x := range p {
		hi, lo := x>>4, x&0x0f
		if hi > 9 || lo > 9 {
			return "", ErrInvalidBCD
		}
		b.WriteByte('0' + hi)
		b.WriteByte('0' + lo)
	}
	return b.String(), nil
}

// AppendBCD appends s as packed BCD in exactly n bytes, left-padding with zeros
// when s is shorter than 2n digits and taking the rightmost digits when it is
// longer. It reports an error for any non-digit.
//
// Left-padding and right-truncation match how terminals populate these fields:
// a device identifier is a number written into a fixed-width slot.
func AppendBCD(dst []byte, s string, n int) ([]byte, error) {
	want := n * 2
	switch {
	case len(s) > want:
		s = s[len(s)-want:]
	case len(s) < want:
		s = strings.Repeat("0", want-len(s)) + s
	}
	for i := 0; i < want; i += 2 {
		hi, lo := s[i], s[i+1]
		if hi < '0' || hi > '9' || lo < '0' || lo > '9' {
			return dst, ErrInvalidBCD
		}
		dst = append(dst, (hi-'0')<<4|(lo-'0'))
	}
	return dst, nil
}

// DecodeBCDTime interprets a BCD[6] YYMMDDhhmmss timestamp as a UTC time.
//
// The two-digit year is windowed to 2000-2099: this protocol postdates 2000 and
// these devices will not outlive 2099. A zero timestamp — which unsynchronised
// terminals emit before their first GNSS fix — returns the zero Time so callers
// can distinguish "no clock yet" from a real 2000-01-01 reading.
func DecodeBCDTime(digits string) (time.Time, error) {
	if len(digits) != 12 {
		return time.Time{}, &FieldError{Field: "time", Value: digits, Reason: "expected 12 BCD digits"}
	}
	if digits == "000000000000" {
		return time.Time{}, nil
	}
	var v [6]int
	for i := range v {
		hi, lo := digits[i*2], digits[i*2+1]
		if hi < '0' || hi > '9' || lo < '0' || lo > '9' {
			return time.Time{}, ErrInvalidBCD
		}
		v[i] = int(hi-'0')*10 + int(lo-'0')
	}
	year, month, day, hour, minute, sec := 2000+v[0], v[1], v[2], v[3], v[4], v[5]

	if month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || sec > 60 {
		return time.Time{}, &FieldError{Field: "time", Value: digits, Reason: "component out of range"}
	}
	t := time.Date(year, time.Month(month), day, hour, minute, sec, 0, BeijingOffset)
	// time.Date normalises overflow silently, so 31 February would become
	// 3 March. Round-tripping catches that rather than storing a plausible lie.
	if t.Day() != day || int(t.Month()) != month {
		return time.Time{}, &FieldError{Field: "time", Value: digits, Reason: "date does not exist"}
	}
	return t.UTC(), nil
}

// AppendBCDTime appends t as a BCD[6] YYMMDDhhmmss timestamp in the protocol's
// UTC+8 frame. The zero Time encodes as all zeros.
func AppendBCDTime(dst []byte, t time.Time) []byte {
	if t.IsZero() {
		return append(dst, 0, 0, 0, 0, 0, 0)
	}
	t = t.In(BeijingOffset)
	return append(dst,
		bcdByte(t.Year()%100),
		bcdByte(int(t.Month())),
		bcdByte(t.Day()),
		bcdByte(t.Hour()),
		bcdByte(t.Minute()),
		bcdByte(t.Second()),
	)
}

func bcdByte(v int) byte {
	//nolint:gosec // G115: callers pass calendar components, all under 100
	return byte((v/10)<<4 | v%10)
}
