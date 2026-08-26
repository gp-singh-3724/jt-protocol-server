package jt808

import (
	"errors"
	"fmt"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Version is the revision of JT/T 808 a frame is encoded in.
type Version uint8

// Protocol revisions.
const (
	// VersionAuto asks the decoder to detect the revision from the frame.
	VersionAuto Version = iota
	// Version2013 has a 12-byte header with a BCD[6] device identifier.
	Version2013
	// Version2019 has a 17-byte header with a protocol version byte and a
	// BCD[10] device identifier.
	Version2019
)

// String implements fmt.Stringer.
func (v Version) String() string {
	switch v {
	case Version2013:
		return "2013"
	case Version2019:
		return "2019"
	case VersionAuto:
		return "auto"
	default:
		return "auto"
	}
}

// Encryption identifies the body encryption declared in the header. Only None
// is supported; RSA appears in the standard but no device in this fleet uses it.
type Encryption uint8

// Body encryption modes.
const (
	// EncryptionNone means the body is plaintext.
	EncryptionNone Encryption = 0
	// EncryptionRSA means the body is RSA-encrypted.
	EncryptionRSA Encryption = 1
)

// Body-properties bit layout. Getting the version mask wrong is the defect that
// shifts every subsequent field by five bytes while still yielding a
// plausible-looking position, so these are named rather than inlined.
const (
	propsBodyLenMask  = 0x03ff
	propsEncryptShift = 10
	propsEncryptMask  = 0x07
	propsSubpackage   = 0x2000 // bit 13
	propsVersion      = 0x4000 // bit 14

	headerLen2013 = 12
	headerLen2019 = 17
	subpackageLen = 4

	// MaxBodyLen is the largest body the 10-bit length field can express.
	MaxBodyLen = propsBodyLenMask
)

// Header errors.
var (
	// ErrShortHeader means the payload is too small to contain a header.
	ErrShortHeader = errors.New("jt808: payload shorter than a header")
	// ErrEncrypted means the frame declares an encryption mode we do not support.
	ErrEncrypted = errors.New("jt808: encrypted bodies are not supported")
)

// VersionMismatchError reports a frame whose declared revision does not
// reconcile with its length.
//
// This is the most consequential error in the codec. A device that sets the
// 2019 version bit but sends a 2013-shaped header will otherwise decode into a
// well-formed message with every field shifted, producing coordinates that look
// real. Failing loudly here is what keeps that out of the database.
type VersionMismatchError struct {
	// Declared is the revision the version bit claims.
	Declared Version
	// Reconciles is the revision whose header length matches the payload, or
	// VersionAuto when neither does.
	Reconciles Version
	// MsgID is the identifier read from the first two bytes, which are
	// positioned identically in both revisions and so are trustworthy.
	MsgID MsgID
	// BodyLen is the declared body length.
	BodyLen int
	// PayloadLen is the actual byte count available.
	PayloadLen int
}

func (e *VersionMismatchError) Error() string {
	return fmt.Sprintf(
		"jt808: %s declares version %s but its length reconciles with %s (body %d, payload %d)",
		e.MsgID, e.Declared, e.Reconciles, e.BodyLen, e.PayloadLen)
}

// Options configures decoding and encoding. It is passed explicitly rather than
// consulted from a profile lookup, which is what keeps this package pure.
type Options struct {
	// Version pins the revision. VersionAuto detects it from the version bit
	// and reconciles that against the payload length.
	Version Version
	// Encoding selects how text fields are interpreted. Zero means GBK.
	Encoding Encoding
	// TrustLengthOverVersionBit accepts a frame whose version bit disagrees
	// with its length, decoding with whichever revision reconciles and setting
	// Header.VersionCorrected.
	//
	// This is a vendor quirk, not a default. Enable it only for a device
	// profile with a capture proving the firmware does this.
	TrustLengthOverVersionBit bool
}

// Header is a decoded JT/T 808 message header.
type Header struct {
	// MsgID identifies the message type.
	MsgID MsgID
	// Version is the revision this header was decoded as.
	Version Version
	// DeviceID is the terminal identifier, leading zeros removed.
	DeviceID jtid.DeviceID808
	// Serial is the sender's message counter. It is 16-bit and wraps, so
	// correlation keys built from it need a monotonic epoch.
	Serial uint16
	// Encryption is the declared body encryption.
	Encryption Encryption
	// BodyLen is the declared body length in bytes.
	BodyLen int
	// Subpackage reports whether this frame is one part of a split message.
	Subpackage bool
	// Total is the part count when Subpackage is set.
	Total uint16
	// Index is this part's 1-based position when Subpackage is set.
	Index uint16
	// VersionCorrected records that the version bit disagreed with the payload
	// length and was overridden. Count this — a rising rate means a firmware
	// rollout is shipping malformed headers.
	VersionCorrected bool
}

// Len returns the encoded size of this header in bytes.
func (h Header) Len() int { return headerLen(h.Version, h.Subpackage) }

func headerLen(v Version, subpackage bool) int {
	n := headerLen2013
	if v == Version2019 {
		n = headerLen2019
	}
	if subpackage {
		n += subpackageLen
	}
	return n
}

// DecodeHeader decodes the header at the start of payload — the unescaped,
// checksum-verified bytes a [Framer] and [DecodeFrame] produce — and returns it
// along with the body that follows.
//
// The returned body aliases payload and must not be retained; decoders copy
// what they keep.
func DecodeHeader(payload []byte, opts Options) (Header, []byte, error) {
	if len(payload) < 4 {
		return Header{}, nil, ErrShortHeader
	}

	msgID := MsgID(uint16(payload[0])<<8 | uint16(payload[1]))
	props := uint16(payload[2])<<8 | uint16(payload[3])

	bodyLen := int(props & propsBodyLenMask)
	subpackage := props&propsSubpackage != 0
	encryption := Encryption((props >> propsEncryptShift) & propsEncryptMask)

	declared := Version2013
	if props&propsVersion != 0 {
		declared = Version2019
	}

	version, corrected, err := reconcile(declared, opts, msgID, bodyLen, subpackage, len(payload))
	if err != nil {
		return Header{}, nil, err
	}

	hLen := headerLen(version, subpackage)
	if len(payload) < hLen {
		return Header{}, nil, ErrShortHeader
	}
	if encryption != EncryptionNone {
		return Header{}, nil, fmt.Errorf("%w: mode %d", ErrEncrypted, encryption)
	}

	c := NewCursor(payload[4:hLen])
	h := Header{
		MsgID:            msgID,
		Version:          version,
		Encryption:       encryption,
		BodyLen:          bodyLen,
		Subpackage:       subpackage,
		VersionCorrected: corrected,
	}

	idWidth := jtid.WidthDeviceID808Legacy / 2
	if version == Version2019 {
		c.Skip(1) // protocol version byte; its value is not load-bearing
		idWidth = jtid.WidthDeviceID808 / 2
	}
	digits := c.BCD(idWidth)
	h.Serial = c.U16()
	if subpackage {
		h.Total = c.U16()
		h.Index = c.U16()
	}
	if err := c.Err(); err != nil {
		return Header{}, nil, err
	}

	if h.DeviceID, err = jtid.ParseDeviceID808(digits); err != nil {
		return Header{}, nil, err
	}
	if subpackage {
		if h.Total == 0 || h.Index == 0 || h.Index > h.Total {
			return Header{}, nil, &FieldError{
				Field:  "subpackage",
				Value:  fmt.Sprintf("%d/%d", h.Index, h.Total),
				Reason: "index must be 1-based and within total",
			}
		}
	}

	body := payload[hLen:]
	if len(body) < bodyLen {
		return Header{}, nil, ErrTruncated
	}
	return h, body[:bodyLen], nil
}

// reconcile decides which revision to decode as, cross-checking the version bit
// against the only independent evidence available: whether header plus declared
// body length accounts for the payload.
func reconcile(declared Version, opts Options, msgID MsgID, bodyLen int, subpackage bool, payloadLen int) (Version, bool, error) {
	if opts.Version != VersionAuto {
		return opts.Version, false, nil
	}

	fits := func(v Version) bool { return headerLen(v, subpackage)+bodyLen == payloadLen }
	if fits(declared) {
		return declared, false, nil
	}

	other := Version2013
	if declared == Version2013 {
		other = Version2019
	}

	reconciles := VersionAuto
	if fits(other) {
		reconciles = other
	}
	if reconciles != VersionAuto && opts.TrustLengthOverVersionBit {
		return reconciles, true, nil
	}
	return VersionAuto, false, &VersionMismatchError{
		Declared:   declared,
		Reconciles: reconciles,
		MsgID:      msgID,
		BodyLen:    bodyLen,
		PayloadLen: payloadLen,
	}
}

// AppendHeader appends h followed by body to dst, producing the unescaped
// payload that [AppendFrame] wraps. The body length in the encoded header is
// taken from len(body), so h.BodyLen is ignored.
func AppendHeader(dst []byte, h Header, body []byte) ([]byte, error) {
	if len(body) > MaxBodyLen {
		return dst, &FieldError{
			Field:  "bodyLen",
			Value:  len(body),
			Reason: fmt.Sprintf("exceeds the 10-bit maximum of %d; split into sub-packages", MaxBodyLen),
		}
	}
	version := h.Version
	if version == VersionAuto {
		version = Version2019
	}

	//nolint:gosec // G115: bounds-checked against MaxBodyLen immediately above
	props := uint16(len(body)) & propsBodyLenMask
	props |= (uint16(h.Encryption) & propsEncryptMask) << propsEncryptShift
	if h.Subpackage {
		props |= propsSubpackage
	}
	if version == Version2019 {
		props |= propsVersion
	}

	dst = AppendU16(dst, uint16(h.MsgID))
	dst = AppendU16(dst, props)

	idWidth := jtid.WidthDeviceID808Legacy / 2
	if version == Version2019 {
		dst = append(dst, 0x01)
		idWidth = jtid.WidthDeviceID808 / 2
	}

	var err error
	if dst, err = AppendBCD(dst, string(h.DeviceID), idWidth); err != nil {
		return dst, err
	}
	dst = AppendU16(dst, h.Serial)
	if h.Subpackage {
		dst = AppendU16(dst, h.Total)
		dst = AppendU16(dst, h.Index)
	}
	return append(dst, body...), nil
}
