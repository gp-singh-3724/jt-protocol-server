package jt808

// AVAttributes is message 0x1003, terminal to platform: what this device can
// encode.
//
//	off  len  field
//	  0    1  audio encoding
//	  1    1  audio channel count
//	  2    1  audio sample rate index
//	  3    1  audio sample depth
//	  4    2  audio frame length
//	  6    1  audio output supported
//	  7    1  video encoding
//	  8    1  maximum audio channels
//	  9    1  maximum video channels
//
// The video encoding field is what a live-view request must check first: a
// terminal reporting H.265 cannot be streamed to a browser without transcoding,
// which is not something this system does. See ADR-0013.
type AVAttributes struct {
	AudioEncoding    uint8
	AudioChannels    uint8
	AudioSampleRate  uint8
	AudioSampleBits  uint8
	AudioFrameLength uint16
	AudioOutput      bool
	VideoEncoding    uint8
	MaxAudioChannels uint8
	MaxVideoChannels uint8
}

// MsgID implements [Body].
func (*AVAttributes) MsgID() MsgID { return MsgAVAttributes }

// DecodeBody implements [Body].
func (b *AVAttributes) DecodeBody(c *Cursor, _ Options) error {
	b.AudioEncoding = c.U8()
	b.AudioChannels = c.U8()
	b.AudioSampleRate = c.U8()
	b.AudioSampleBits = c.U8()
	b.AudioFrameLength = c.U16()
	b.AudioOutput = c.U8() == 1
	b.VideoEncoding = c.U8()
	b.MaxAudioChannels = c.U8()
	b.MaxVideoChannels = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *AVAttributes) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = append(dst, b.AudioEncoding, b.AudioChannels, b.AudioSampleRate, b.AudioSampleBits)
	dst = AppendU16(dst, b.AudioFrameLength)
	var out uint8
	if b.AudioOutput {
		out = 1
	}
	return append(dst, out, b.VideoEncoding, b.MaxAudioChannels, b.MaxVideoChannels), nil
}
