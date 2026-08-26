package jt808

// Registration outcomes carried by [TerminalRegisterResp].
const (
	RegisterOK                 uint8 = 0
	RegisterVehicleRegistered  uint8 = 1
	RegisterNoSuchVehicle      uint8 = 2
	RegisterTerminalRegistered uint8 = 3
	RegisterNoSuchTerminal     uint8 = 4
)

// TerminalRegisterResp is message 0x8100, platform to terminal.
//
//	off  len  field
//	  0    2  serial number of the registration being answered
//	  2    1  result (see Register* constants)
//	  3    n  authentication code, present only when result is RegisterOK
type TerminalRegisterResp struct {
	// AckSerial is the serial of the 0x0100 being answered.
	AckSerial uint16
	// Result is the outcome, one of the Register* constants.
	Result uint8
	// AuthCode is issued on success and presented by the terminal at 0x0102.
	// It is empty for every other result.
	AuthCode string
}

// MsgID implements [Body].
func (*TerminalRegisterResp) MsgID() MsgID { return MsgTerminalRegisterResp }

// DecodeBody implements [Body].
func (b *TerminalRegisterResp) DecodeBody(c *Cursor, _ Options) error {
	b.AckSerial = c.U16()
	b.Result = c.U8()
	if c.Err() == nil && b.Result == RegisterOK {
		b.AuthCode = c.GBK(c.Remaining())
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *TerminalRegisterResp) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU16(dst, b.AckSerial)
	dst = AppendU8(dst, b.Result)
	if b.Result != RegisterOK {
		return dst, nil
	}
	return AppendGBK(dst, b.AuthCode)
}
