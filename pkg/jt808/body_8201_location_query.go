package jt808

// LocationQuery is message 0x8201, platform to terminal: an immediate position
// request. It has no body; the terminal answers with 0x0201.
type LocationQuery struct{}

// MsgID implements [Body].
func (*LocationQuery) MsgID() MsgID { return MsgLocationQuery }

// DecodeBody implements [Body].
func (*LocationQuery) DecodeBody(c *Cursor, _ Options) error {
	if c.Remaining() != 0 {
		c.Failf("locationQuery", c.Remaining(), "expected an empty body")
	}
	return c.Err()
}

// AppendBody implements [Body].
func (*LocationQuery) AppendBody(dst []byte, _ Options) ([]byte, error) { return dst, nil }
