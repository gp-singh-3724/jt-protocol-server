package jt808

// QueryAVAttributes is message 0x9003, platform to terminal. The body is empty.
//
// The answer is 0x1003, which this package could already decode and could not
// ask for. Without it the platform cannot discover what a terminal encodes and
// has to assume, which is how an H.265 stream ends up being offered to a
// browser that cannot play it.
type QueryAVAttributes struct{}

// MsgID implements [Body].
func (*QueryAVAttributes) MsgID() MsgID { return MsgQueryAVAttributes }

// DecodeBody implements [Body].
func (*QueryAVAttributes) DecodeBody(*Cursor, Options) error { return nil }

// AppendBody implements [Body].
func (*QueryAVAttributes) AppendBody(dst []byte, _ Options) ([]byte, error) { return dst, nil }

// AVTransmissionStatus is message 0x9105, platform to terminal.
//
//	off  len  field
//	  0    1  logical channel
//	  1    1  packet loss, percent
//
// The platform reports what it is receiving so the terminal can back off. This
// is the only congestion signal in JT/T 1078: the media transport is a bare TCP
// stream with no feedback of its own, so a terminal that is overrunning the
// link has no way to find out except by being told.
type AVTransmissionStatus struct {
	// Channel is the logical channel being reported on.
	Channel uint8
	// LossPercent is the packet loss the platform observed, 0 to 100.
	LossPercent uint8
}

// MsgID implements [Body].
func (*AVTransmissionStatus) MsgID() MsgID { return MsgAVTransmissionStatus }

// DecodeBody implements [Body].
func (b *AVTransmissionStatus) DecodeBody(c *Cursor, _ Options) error {
	b.Channel = c.U8()
	b.LossPercent = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *AVTransmissionStatus) AppendBody(dst []byte, _ Options) ([]byte, error) {
	if b.LossPercent > 100 {
		return dst, &FieldError{Field: "packet loss", Value: b.LossPercent, Reason: "is a percentage"}
	}
	return AppendU8(AppendU8(dst, b.Channel), b.LossPercent), nil
}

// Upload controls for [FileUploadControl].
const (
	UploadPause  uint8 = 0
	UploadResume uint8 = 1
	UploadCancel uint8 = 2
)

// FileUploadControl is message 0x9207, platform to terminal.
//
//	off  len  field
//	  0    2  serial of the 0x9206 being controlled
//	  2    1  control (see Upload* constants)
//
// Pausing matters more than it looks. A file upload competes with live video
// on the same uplink, and a fleet on 4G in India does not have the headroom to
// do both — this is how a live view request wins.
type FileUploadControl struct {
	// AckSerial identifies the 0x9206 that started the upload.
	AckSerial uint16
	// Control is the action.
	Control uint8
}

// MsgID implements [Body].
func (*FileUploadControl) MsgID() MsgID { return MsgFileUploadControl }

// DecodeBody implements [Body].
func (b *FileUploadControl) DecodeBody(c *Cursor, _ Options) error {
	b.AckSerial = c.U16()
	b.Control = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *FileUploadControl) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return AppendU8(AppendU16(dst, b.AckSerial), b.Control), nil
}
