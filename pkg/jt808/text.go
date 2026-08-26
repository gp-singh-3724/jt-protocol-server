package jt808

import (
	"bytes"
	"fmt"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// Encoding selects how text fields are interpreted. The standard specifies
// GBK; some vendors emit GB2312 (a strict subset, so GBK decodes it) and a few
// emit UTF-8 despite the specification.
type Encoding uint8

// Text encodings a terminal may use.
const (
	// EncodingGBK is the specified encoding and the default.
	EncodingGBK Encoding = iota
	// EncodingUTF8 is used by a minority of vendors. Selecting it requires a
	// quirk profile and a capture proving the device does this.
	EncodingUTF8
)

// TextError reports text that could not be decoded in the configured encoding.
type TextError struct {
	Encoding Encoding
	Err      error
}

func (e *TextError) Error() string {
	return fmt.Sprintf("jt808: decode text as %v: %v", e.Encoding, e.Err)
}

func (e *TextError) Unwrap() error { return e.Err }

// String implements fmt.Stringer.
func (e Encoding) String() string {
	if e == EncodingUTF8 {
		return "UTF-8"
	}
	return "GBK"
}

// decodeGBK converts a fixed-width text field to UTF-8, trimming the NUL and
// space padding that terminals use to fill these fields.
func decodeGBK(p []byte) (string, error) {
	p = trimPad(p)
	if len(p) == 0 {
		return "", nil
	}
	out, err := simplifiedchinese.GBK.NewDecoder().Bytes(p)
	if err != nil {
		return "", &TextError{Encoding: EncodingGBK, Err: err}
	}
	return string(out), nil
}

// AppendGBKPadded appends s encoded as GBK, truncated or NUL-padded to exactly
// n bytes.
//
// Truncation is applied to the encoded bytes and then backed off to the last
// whole character, because a GBK character is two bytes and cutting one in half
// produces a field the terminal cannot display.
func AppendGBKPadded(dst []byte, s string, n int) ([]byte, error) {
	enc, err := encodeGBK(s)
	if err != nil {
		return dst, err
	}
	if len(enc) > n {
		enc = truncateGBK(enc, n)
	}
	return AppendPadded(dst, enc, n), nil
}

// AppendGBK appends s encoded as GBK with no padding.
func AppendGBK(dst []byte, s string) ([]byte, error) {
	enc, err := encodeGBK(s)
	if err != nil {
		return dst, err
	}
	return append(dst, enc...), nil
}

// encodeGBK converts s to GBK bytes.
func encodeGBK(s string) ([]byte, error) {
	enc, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(s))
	if err != nil {
		return nil, &TextError{Encoding: EncodingGBK, Err: err}
	}
	return enc, nil
}

// appendLenPrefixedGBK writes a one-byte length followed by GBK bytes, the
// shape the standard uses for version strings, driver names and area names.
//
// A string encoding to more than 255 bytes cannot be represented and is an
// error rather than a silent truncation: truncating GBK can end mid-character
// and decode to something else entirely.
func appendLenPrefixedGBK(dst []byte, s string) ([]byte, error) {
	if s == "" {
		return AppendU8(dst, 0), nil
	}
	enc, err := encodeGBK(s)
	if err != nil {
		return dst, err
	}
	if len(enc) > 255 {
		return dst, &FieldError{Field: "length-prefixed text", Value: len(enc), Reason: "exceeds 255 bytes"}
	}
	//nolint:gosec // G115: bounds-checked immediately above
	return append(AppendU8(dst, uint8(len(enc))), enc...), nil
}

// truncateGBK cuts enc to at most n bytes without splitting a character. GBK
// lead bytes are 0x81-0xFE; scanning forward from the start is the only way to
// know whether a given byte is a lead or a trail.
func truncateGBK(enc []byte, n int) []byte {
	end := 0
	for end < n {
		width := 1
		if enc[end] >= 0x81 && enc[end] <= 0xfe {
			width = 2
		}
		if end+width > n {
			break
		}
		end += width
	}
	return enc[:end]
}

func trimPad(p []byte) []byte {
	return bytes.TrimRight(p, "\x00 ")
}
