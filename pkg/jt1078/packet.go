package jt1078

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Magic is the four-byte marker beginning every media packet. It is the
// resynchronisation point after a desynchronised stream.
var Magic = [4]byte{0x30, 0x31, 0x63, 0x64}

// DataType classifies a packet's payload. It occupies the high nibble of the
// type byte.
type DataType uint8

// Payload classifications.
const (
	// DataVideoI is a video key frame.
	DataVideoI DataType = 0x0
	// DataVideoP is a predicted video frame.
	DataVideoP DataType = 0x1
	// DataVideoB is a bidirectionally predicted video frame.
	DataVideoB DataType = 0x2
	// DataAudio is an audio frame. These omit the interval fields.
	DataAudio DataType = 0x3
	// DataTransparent is pass-through data. These omit the timestamp too.
	DataTransparent DataType = 0x4
)

// String implements fmt.Stringer.
func (d DataType) String() string {
	switch d {
	case DataVideoI:
		return "video-i"
	case DataVideoP:
		return "video-p"
	case DataVideoB:
		return "video-b"
	case DataAudio:
		return "audio"
	case DataTransparent:
		return "transparent"
	default:
		return fmt.Sprintf("data(%d)", uint8(d))
	}
}

// Video reports whether this is a video frame, which is what decides whether
// the interval fields are present.
func (d DataType) Video() bool {
	return d == DataVideoI || d == DataVideoP || d == DataVideoB
}

// Fragment says how a packet relates to the frame it belongs to. It occupies
// the low nibble of the type byte.
type Fragment uint8

// Fragment positions.
const (
	// FragmentWhole is a complete frame in one packet.
	FragmentWhole Fragment = 0x0
	// FragmentFirst begins a frame.
	FragmentFirst Fragment = 0x1
	// FragmentLast ends a frame.
	FragmentLast Fragment = 0x2
	// FragmentMiddle continues a frame.
	FragmentMiddle Fragment = 0x3
)

// String implements fmt.Stringer.
func (f Fragment) String() string {
	switch f {
	case FragmentWhole:
		return "whole"
	case FragmentFirst:
		return "first"
	case FragmentLast:
		return "last"
	case FragmentMiddle:
		return "middle"
	default:
		return fmt.Sprintf("fragment(%d)", uint8(f))
	}
}

// PayloadType identifies the codec, carried in the low seven bits of the second
// header byte.
type PayloadType uint8

// Codecs defined by the standard. H.264 is the only video codec permitted for
// live streaming here: browsers do not universally decode H.265 over WebRTC,
// and transcoding at fleet scale is not viable. See ADR-0013.
const (
	PayloadG711A PayloadType = 6
	PayloadG711U PayloadType = 7
	PayloadG726  PayloadType = 8
	PayloadG729A PayloadType = 9
	PayloadAAC   PayloadType = 19
	PayloadH264  PayloadType = 98
	PayloadH265  PayloadType = 99
	PayloadAVS   PayloadType = 100
	PayloadSVAC  PayloadType = 101
)

// String implements fmt.Stringer.
func (p PayloadType) String() string {
	switch p {
	case PayloadG711A:
		return "G.711A"
	case PayloadG711U:
		return "G.711U"
	case PayloadG726:
		return "G.726"
	case PayloadG729A:
		return "G.729A"
	case PayloadAAC:
		return "AAC"
	case PayloadH264:
		return "H.264"
	case PayloadH265:
		return "H.265"
	case PayloadAVS:
		return "AVS"
	case PayloadSVAC:
		return "SVAC"
	default:
		return fmt.Sprintf("payload(%d)", uint8(p))
	}
}

// Video reports whether this codec carries video.
func (p PayloadType) Video() bool {
	return p == PayloadH264 || p == PayloadH265 || p == PayloadAVS || p == PayloadSVAC
}

// BrowserPlayable reports whether a browser can decode this codec over WebRTC
// without transcoding.
//
// This gates live streaming. A device negotiating H.265 for a live session
// raises an alarm rather than being silently transcoded, because transcoding
// five thousand concurrent streams is not something this system can do.
func (p PayloadType) BrowserPlayable() bool {
	return p == PayloadH264 || p == PayloadG711A || p == PayloadG711U
}

// Header field sizes. The three totals are the whole reason this package needs
// care: assuming the video size on an audio packet reads four bytes of payload
// as intervals.
const (
	headerBase        = 16 // magic through the type byte
	timestampLen      = 8
	intervalLen       = 4 // two 16-bit interval fields
	bodyLenLen        = 2
	HeaderLenVideo    = headerBase + timestampLen + intervalLen + bodyLenLen // 30
	HeaderLenAudio    = headerBase + timestampLen + bodyLenLen               // 26
	HeaderLenPassthru = headerBase + bodyLenLen                              // 18

	// MaxBodyLen bounds a single packet's payload. The length field is 16-bit,
	// but a real 1078 packet stays near the network MTU; anything approaching
	// the field's maximum is a desynchronised stream.
	MaxBodyLen = 4096
)

// Packet errors.
var (
	// ErrBadMagic means the packet did not begin with the frame marker.
	ErrBadMagic = errors.New("jt1078: packet does not begin with the frame marker")
	// ErrShortPacket means the buffer is too small for the header this
	// packet's data type implies.
	ErrShortPacket = errors.New("jt1078: packet shorter than its header")
	// ErrBodyTooLarge means the declared payload exceeds MaxBodyLen.
	ErrBodyTooLarge = errors.New("jt1078: declared payload exceeds the maximum")
	// ErrInvalidBCD means the SIM field held a non-decimal nibble.
	ErrInvalidBCD = errors.New("jt1078: invalid BCD in the SIM field")
)

// Packet is one decoded media packet.
type Packet struct {
	// Marker is the RTP marker bit, set on the last packet of a frame.
	Marker bool
	// PayloadType identifies the codec.
	PayloadType PayloadType
	// Sequence is the packet counter. It is 16-bit and wraps.
	Sequence uint16
	// SIM is the terminal identifier as it appears here: twelve digits, which
	// is not wide enough for an IMEI. Resolve it through a provisioning
	// registry rather than by truncating one.
	SIM jtid.SIM1078
	// Channel is the logical camera channel.
	Channel uint8
	// DataType classifies the payload.
	DataType DataType
	// Fragment says how this packet relates to its frame.
	Fragment Fragment
	// Timestamp is milliseconds since the epoch as the terminal sees it.
	// Absent for transparent packets.
	Timestamp uint64
	// LastIFrameInterval and LastFrameInterval are milliseconds, video only.
	LastIFrameInterval uint16
	LastFrameInterval  uint16
	// Payload is a copy of the media bytes.
	Payload []byte
}

// HeaderLen returns the encoded header size implied by this packet's data type.
func (p *Packet) HeaderLen() int { return headerLenFor(p.DataType) }

// Time renders the timestamp as a UTC time.
func (p *Packet) Time() time.Time {
	if p.Timestamp == 0 {
		return time.Time{}
	}
	//nolint:gosec // G115: a millisecond timestamp fits int64 for ~292 million years
	return time.UnixMilli(int64(p.Timestamp)).UTC()
}

// Keyframe reports whether this packet carries a video key frame, which is
// where a new viewer can begin decoding.
func (p *Packet) Keyframe() bool { return p.DataType == DataVideoI }

func headerLenFor(d DataType) int {
	switch {
	case d == DataTransparent:
		return HeaderLenPassthru
	case d.Video():
		return HeaderLenVideo
	default:
		return HeaderLenAudio
	}
}

// Decode parses one packet from the front of b and returns it along with the
// number of bytes consumed.
//
// The returned payload is copied, so b may be reused immediately.
func Decode(b []byte) (*Packet, int, error) {
	if len(b) < headerBase {
		return nil, 0, ErrShortPacket
	}
	if b[0] != Magic[0] || b[1] != Magic[1] || b[2] != Magic[2] || b[3] != Magic[3] {
		return nil, 0, ErrBadMagic
	}

	p := &Packet{
		Marker:      b[5]&0x80 != 0,
		PayloadType: PayloadType(b[5] & 0x7f),
		Sequence:    binary.BigEndian.Uint16(b[6:8]),
		Channel:     b[14],
		DataType:    DataType(b[15] >> 4),
		Fragment:    Fragment(b[15] & 0x0f),
	}

	sim, err := decodeBCD(b[8:14])
	if err != nil {
		return nil, 0, err
	}
	// Leading zeros are padding, not identity, and are stripped so that the
	// value matches what provisioning recorded.
	p.SIM = jtid.SIM1078(strings.TrimLeft(sim, "0"))
	if p.SIM == "" {
		p.SIM = "0"
	}

	// The header length depends on the data type just read, which is why this
	// cannot be a fixed-offset parse.
	hLen := headerLenFor(p.DataType)
	if len(b) < hLen {
		return nil, 0, ErrShortPacket
	}

	off := headerBase
	if p.DataType != DataTransparent {
		p.Timestamp = binary.BigEndian.Uint64(b[off : off+timestampLen])
		off += timestampLen
	}
	if p.DataType.Video() {
		p.LastIFrameInterval = binary.BigEndian.Uint16(b[off : off+2])
		p.LastFrameInterval = binary.BigEndian.Uint16(b[off+2 : off+4])
		off += intervalLen
	}

	bodyLen := int(binary.BigEndian.Uint16(b[off : off+bodyLenLen]))
	off += bodyLenLen

	if bodyLen > MaxBodyLen {
		return nil, 0, fmt.Errorf("%w: %d bytes", ErrBodyTooLarge, bodyLen)
	}
	if len(b) < off+bodyLen {
		return nil, 0, ErrShortPacket
	}

	p.Payload = make([]byte, bodyLen)
	copy(p.Payload, b[off:off+bodyLen])
	return p, off + bodyLen, nil
}

// Append encodes p onto dst.
func Append(dst []byte, p *Packet) ([]byte, error) {
	if len(p.Payload) > MaxBodyLen {
		return dst, fmt.Errorf("%w: %d bytes", ErrBodyTooLarge, len(p.Payload))
	}

	dst = append(dst, Magic[:]...)
	// Version 2, no padding, no extension, no CSRCs: the fixed value every
	// implementation of this protocol emits.
	dst = append(dst, 0x81)

	pt := byte(p.PayloadType) & 0x7f
	if p.Marker {
		pt |= 0x80
	}
	dst = append(dst, pt)
	dst = binary.BigEndian.AppendUint16(dst, p.Sequence)

	sim, err := appendBCD(nil, string(p.SIM), 6)
	if err != nil {
		return dst, err
	}
	dst = append(dst, sim...)
	dst = append(dst, p.Channel)
	dst = append(dst, byte(p.DataType)<<4|byte(p.Fragment)&0x0f)

	if p.DataType != DataTransparent {
		dst = binary.BigEndian.AppendUint64(dst, p.Timestamp)
	}
	if p.DataType.Video() {
		dst = binary.BigEndian.AppendUint16(dst, p.LastIFrameInterval)
		dst = binary.BigEndian.AppendUint16(dst, p.LastFrameInterval)
	}
	//nolint:gosec // G115: bounds-checked against MaxBodyLen above
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(p.Payload)))
	return append(dst, p.Payload...), nil
}

func decodeBCD(b []byte) (string, error) {
	var sb strings.Builder
	sb.Grow(len(b) * 2)
	for _, x := range b {
		hi, lo := x>>4, x&0x0f
		if hi > 9 || lo > 9 {
			return "", ErrInvalidBCD
		}
		sb.WriteByte('0' + hi)
		sb.WriteByte('0' + lo)
	}
	return sb.String(), nil
}

func appendBCD(dst []byte, s string, n int) ([]byte, error) {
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
