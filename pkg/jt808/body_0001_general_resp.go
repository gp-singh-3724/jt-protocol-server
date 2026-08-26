package jt808

// TerminalGeneralResp is message 0x0001, terminal to platform: the universal
// acknowledgement of a platform-issued message.
//
//	off  len  field
//	  0    2  serial number of the message being answered
//	  2    2  identifier of the message being answered
//	  4    1  result (see Result* constants)
type TerminalGeneralResp struct {
	// AckSerial is the serial of the message being answered. Paired with the
	// device identity this is the command correlation key — and because it is
	// 16-bit and wraps, a correlation table needs a monotonic epoch alongside.
	AckSerial uint16
	// AckMsgID is the identifier being answered.
	AckMsgID MsgID
	// Result is the outcome, one of the Result* constants.
	Result uint8
}

// MsgID implements [Body].
func (*TerminalGeneralResp) MsgID() MsgID { return MsgTerminalGeneralResp }

// OK reports whether the terminal accepted the message.
func (b *TerminalGeneralResp) OK() bool { return b.Result == ResultOK }

// DecodeBody implements [Body].
func (b *TerminalGeneralResp) DecodeBody(c *Cursor, _ Options) error {
	b.AckSerial = c.U16()
	b.AckMsgID = MsgID(c.U16())
	b.Result = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *TerminalGeneralResp) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU16(dst, b.AckSerial)
	dst = AppendU16(dst, uint16(b.AckMsgID))
	return AppendU8(dst, b.Result), nil
}
