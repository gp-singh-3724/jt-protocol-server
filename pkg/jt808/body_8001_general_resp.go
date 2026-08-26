package jt808

// PlatformGeneralResp is message 0x8001, platform to terminal: the universal
// acknowledgement of a terminal-issued message.
//
//	off  len  field
//	  0    2  serial number of the message being answered
//	  2    2  identifier of the message being answered
//	  4    1  result (see Result* constants)
type PlatformGeneralResp struct {
	// AckSerial is the serial of the message being answered.
	AckSerial uint16
	// AckMsgID is the identifier being answered.
	AckMsgID MsgID
	// Result is the outcome, one of the Result* constants.
	Result uint8
}

// MsgID implements [Body].
func (*PlatformGeneralResp) MsgID() MsgID { return MsgPlatformGeneralResp }

// DecodeBody implements [Body].
func (b *PlatformGeneralResp) DecodeBody(c *Cursor, _ Options) error {
	b.AckSerial = c.U16()
	b.AckMsgID = MsgID(c.U16())
	b.Result = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *PlatformGeneralResp) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU16(dst, b.AckSerial)
	dst = AppendU16(dst, uint16(b.AckMsgID))
	return AppendU8(dst, b.Result), nil
}
