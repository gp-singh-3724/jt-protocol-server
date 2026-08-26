package jt808

// MsgID implements [Body].
func (*QueryParamsResp) MsgID() MsgID { return MsgQueryParamsResp }

// QueryParamsResp is message 0x0104, terminal to platform: the parameter values
// answering a 0x8104 query.
//
//	off  len  field
//	  0    2  serial number of the query being answered
//	  2    1  parameter count
//	  3    n  repeated: id (4 bytes), length (1 byte), value
type QueryParamsResp struct {
	// AckSerial is the serial of the 0x8104 being answered.
	AckSerial uint16
	// Params are the reported values.
	Params []Param
}

// DecodeBody implements [Body].
func (b *QueryParamsResp) DecodeBody(c *Cursor, _ Options) error {
	b.AckSerial = c.U16()
	if err := c.Err(); err != nil {
		return err
	}
	b.Params = decodeParams(c)
	return c.Err()
}

// AppendBody implements [Body].
func (b *QueryParamsResp) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU16(dst, b.AckSerial)
	return appendParams(dst, b.Params)
}
