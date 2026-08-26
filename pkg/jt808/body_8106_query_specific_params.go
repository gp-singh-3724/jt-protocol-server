package jt808

// QuerySpecificParams is message 0x8106, platform to terminal.
//
//	off  len  field
//	  0    1  parameter count
//	  1   4n  parameter identifiers
//
// The answer is 0x0104, the same message that answers a query for everything.
// Asking for a subset matters at fleet scale: a full parameter dump from
// 100,000 terminals is a lot of bytes to move in order to read one interval.
type QuerySpecificParams struct {
	// IDs are the parameter identifiers to return. See the Param* constants.
	IDs []uint32
}

// MsgID implements [Body].
func (*QuerySpecificParams) MsgID() MsgID { return MsgQuerySpecificParams }

// DecodeBody implements [Body].
func (b *QuerySpecificParams) DecodeBody(c *Cursor, _ Options) error {
	n := int(c.U8())
	if c.Err() != nil {
		return c.Err()
	}
	b.IDs = make([]uint32, 0, min(n, c.Remaining()/4))
	for range n {
		id := c.U32()
		if c.Err() != nil {
			return c.Err()
		}
		b.IDs = append(b.IDs, id)
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *QuerySpecificParams) AppendBody(dst []byte, _ Options) ([]byte, error) {
	if len(b.IDs) > 255 {
		return dst, &FieldError{Field: "parameter count", Value: len(b.IDs), Reason: "exceeds 255"}
	}
	//nolint:gosec // G115: bounds-checked immediately above
	dst = AppendU8(dst, uint8(len(b.IDs)))
	for _, id := range b.IDs {
		dst = AppendU32(dst, id)
	}
	return dst, nil
}
