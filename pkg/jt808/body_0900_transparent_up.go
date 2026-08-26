package jt808

// Transparent-transmission channel identifiers.
const (
	TransparentGNSSModule    uint8 = 0x00
	TransparentRoadTransport uint8 = 0x0b
	TransparentSerial1       uint8 = 0x41
	TransparentSerial2       uint8 = 0x42
	// Identifiers at 0xF0 and above are vendor-defined. This is where SD card
	// health and SIM ICCID/MSISDN arrive, neither of which has a standard
	// message despite both being required by the product specification.
	TransparentVendorBase uint8 = 0xf0
)

// TransparentUp is message 0x0900, terminal to platform: an opaque payload on a
// numbered channel.
//
//	off  len  field
//	  0    1  channel type
//	  1    n  payload
//
// The payload is deliberately left uninterpreted here. Meaning is
// vendor-specific and belongs in a device profile, not in the shared codec.
type TransparentUp struct {
	// Channel identifies the transparent channel.
	Channel uint8
	// Payload is the opaque body, copied out of the input.
	Payload []byte
}

// MsgID implements [Body].
func (*TransparentUp) MsgID() MsgID { return MsgTransparentUp }

// VendorDefined reports whether the channel falls in the vendor range.
func (b *TransparentUp) VendorDefined() bool { return b.Channel >= TransparentVendorBase }

// DecodeBody implements [Body].
func (b *TransparentUp) DecodeBody(c *Cursor, _ Options) error {
	b.Channel = c.U8()
	b.Payload = c.Rest()
	return c.Err()
}

// AppendBody implements [Body].
func (b *TransparentUp) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU8(dst, b.Channel)
	return append(dst, b.Payload...), nil
}
