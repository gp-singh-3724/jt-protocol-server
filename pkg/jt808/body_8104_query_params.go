package jt808

// QueryParams is message 0x8104, platform to terminal: read back the whole
// parameter set. It has no body; the terminal answers with 0x0104.
type QueryParams struct{}

// MsgID implements [Body].
func (*QueryParams) MsgID() MsgID { return MsgQueryParams }

// DecodeBody implements [Body].
func (*QueryParams) DecodeBody(c *Cursor, _ Options) error {
	if c.Remaining() != 0 {
		c.Failf("queryParams", c.Remaining(), "expected an empty body")
	}
	return c.Err()
}

// AppendBody implements [Body].
func (*QueryParams) AppendBody(dst []byte, _ Options) ([]byte, error) { return dst, nil }
