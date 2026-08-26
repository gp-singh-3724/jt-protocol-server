package jt808

// LocationQueryResp is message 0x0201, terminal to platform: a position report
// answering a specific 0x8201 request.
//
//	off  len  field
//	  0    2  serial number of the query being answered
//	  2    n  location report, identical in layout to 0x0200
type LocationQueryResp struct {
	// AckSerial is the serial of the 0x8201 being answered.
	AckSerial uint16
	// Location is the position, in the same layout as a 0x0200 body.
	Location LocationReport
}

// MsgID implements [Body].
func (*LocationQueryResp) MsgID() MsgID { return MsgLocationQueryResp }

// DecodeBody implements [Body].
func (b *LocationQueryResp) DecodeBody(c *Cursor, opts Options) error {
	b.AckSerial = c.U16()
	if err := c.Err(); err != nil {
		return err
	}
	return b.Location.DecodeBody(c, opts)
}

// AppendBody implements [Body].
func (b *LocationQueryResp) AppendBody(dst []byte, opts Options) ([]byte, error) {
	dst = AppendU16(dst, b.AckSerial)
	return b.Location.AppendBody(dst, opts)
}
