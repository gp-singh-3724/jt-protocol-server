package jt808

// Text delivery flag bits carried by [TextMessage].
const (
	TextFlagEmergency   uint8 = 1 << 0
	TextFlagDisplay     uint8 = 1 << 2
	TextFlagTTS         uint8 = 1 << 3
	TextFlagAdvertising uint8 = 1 << 4
	TextFlagCAN         uint8 = 1 << 5
)

// TextMessage is message 0x8300, platform to terminal: text for the driver.
//
//	off  len  field
//	  0    1  flags (see TextFlag* constants)
//	  1    1  text type (2019 only)
//	  2    n  text, GBK (offset 1 for the 2013 revision)
//
// The 2019 revision inserts a type byte after the flags. Decoding a 2019 frame
// with the 2013 layout shifts the text by one byte, which surfaces as mojibake
// rather than as an error.
type TextMessage struct {
	// Flags selects delivery behaviour.
	Flags uint8
	// Type is the 2019 text classification. It is ignored for 2013.
	Type uint8
	// Text is the message body, decoded to UTF-8.
	Text string
}

// MsgID implements [Body].
func (*TextMessage) MsgID() MsgID { return MsgTextMessage }

// DecodeBody implements [Body].
func (b *TextMessage) DecodeBody(c *Cursor, opts Options) error {
	b.Flags = c.U8()
	if opts.Version == Version2019 {
		b.Type = c.U8()
	}
	if c.Err() != nil {
		return c.Err()
	}
	b.Text = c.GBK(c.Remaining())
	return c.Err()
}

// AppendBody implements [Body].
func (b *TextMessage) AppendBody(dst []byte, opts Options) ([]byte, error) {
	dst = AppendU8(dst, b.Flags)
	if opts.Version == Version2019 {
		dst = AppendU8(dst, b.Type)
	}
	return AppendGBK(dst, b.Text)
}
