package jt808

// TransparentDown is message 0x8900, platform to terminal: an opaque payload on
// a numbered channel.
//
//	off  len  field
//	  0    1  channel type
//	  1    n  payload
type TransparentDown struct {
	// Channel identifies the transparent channel.
	Channel uint8
	// Payload is the opaque body.
	Payload []byte
}

// MsgID implements [Body].
func (*TransparentDown) MsgID() MsgID { return MsgTransparentDown }

// DecodeBody implements [Body].
func (b *TransparentDown) DecodeBody(c *Cursor, _ Options) error {
	b.Channel = c.U8()
	b.Payload = c.Rest()
	return c.Err()
}

// AppendBody implements [Body].
func (b *TransparentDown) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU8(dst, b.Channel)
	return append(dst, b.Payload...), nil
}
