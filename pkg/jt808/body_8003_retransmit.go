package jt808

// RetransmitSubpackage is message 0x8003, platform to terminal: a request to
// resend specific parts of a sub-packaged message.
//
//	off  len  field
//	  0    2  original message serial number
//	  2    1  count of parts requested
//	  3   2n  part indices, 1-based
//
// Terminals vary in whether they honour this. A device that ignores it leaves
// the platform holding an incomplete message until the reassembly TTL expires,
// which is why that TTL exists rather than being optional.
type RetransmitSubpackage struct {
	// OriginalSerial identifies the sub-packaged message.
	OriginalSerial uint16
	// Indices lists the 1-based part numbers to resend.
	Indices []uint16
}

// MsgID implements [Body].
func (*RetransmitSubpackage) MsgID() MsgID { return MsgRetransmitSubpackage }

// DecodeBody implements [Body].
func (b *RetransmitSubpackage) DecodeBody(c *Cursor, _ Options) error {
	b.OriginalSerial = c.U16()
	n := int(c.U8())
	if c.Err() != nil {
		return c.Err()
	}
	b.Indices = make([]uint16, 0, min(n, c.Remaining()/2))
	for range n {
		b.Indices = append(b.Indices, c.U16())
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *RetransmitSubpackage) AppendBody(dst []byte, _ Options) ([]byte, error) {
	if len(b.Indices) > 255 {
		return dst, &FieldError{Field: "indices", Value: len(b.Indices), Reason: "exceeds the 255-entry count field"}
	}
	dst = AppendU16(dst, b.OriginalSerial)
	//nolint:gosec // G115: len(b.Indices) bounds-checked against 255 immediately above
	dst = AppendU8(dst, byte(len(b.Indices)))
	for _, i := range b.Indices {
		dst = AppendU16(dst, i)
	}
	return dst, nil
}
