package jt808

// CameraShot is message 0x8801, platform to terminal: capture immediately, or
// start capturing at an interval.
//
//	off  len  field
//	  0    1  channel id
//	  1    2  shot count; 0 stops periodic capture, 0xFFFF captures continuously
//	  3    2  interval between shots, seconds
//	  5    1  save flag (0 = upload, 1 = store locally)
//	  6    1  resolution
//	  7    1  quality (1-10)
//	  8    1  brightness
//	  9    1  contrast
//	 10    1  saturation
//	 11    1  chroma
//
// Count and Interval together are the periodic-capture feature from the
// requirement documents. They are also the single easiest way to overwhelm
// object storage, so callers apply per-tenant admission control before issuing
// this with a short interval across many devices.
type CameraShot struct {
	Channel     uint8
	Count       uint16
	IntervalSec uint16
	SaveLocally bool
	Resolution  uint8
	Quality     uint8
	Brightness  uint8
	Contrast    uint8
	Saturation  uint8
	Chroma      uint8
}

// MsgID implements [Body].
func (*CameraShot) MsgID() MsgID { return MsgCameraShot }

// Periodic reports whether this command starts repeated capture rather than a
// single shot.
func (b *CameraShot) Periodic() bool { return b.Count != 1 && b.IntervalSec > 0 }

// DecodeBody implements [Body].
func (b *CameraShot) DecodeBody(c *Cursor, _ Options) error {
	b.Channel = c.U8()
	b.Count = c.U16()
	b.IntervalSec = c.U16()
	b.SaveLocally = c.U8() == 1
	b.Resolution = c.U8()
	b.Quality = c.U8()
	b.Brightness = c.U8()
	b.Contrast = c.U8()
	b.Saturation = c.U8()
	b.Chroma = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *CameraShot) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU8(dst, b.Channel)
	dst = AppendU16(dst, b.Count)
	dst = AppendU16(dst, b.IntervalSec)
	var save uint8
	if b.SaveLocally {
		save = 1
	}
	return append(dst, save, b.Resolution, b.Quality, b.Brightness, b.Contrast, b.Saturation, b.Chroma), nil
}
