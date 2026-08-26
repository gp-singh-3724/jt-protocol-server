package jt808

// Bulk upload types carried by [BulkLocationUpload].
const (
	// BulkNormal is a routine batch.
	BulkNormal uint8 = 0
	// BulkBlindSpot is a replay of positions buffered while the terminal had
	// no network. These arrive in a burst after connectivity returns and are a
	// genuine memory-pressure source at fleet scale.
	BulkBlindSpot uint8 = 1
)

// BulkLocationUpload is message 0x0704, terminal to platform.
//
//	off  len  field
//	  0    2  item count
//	  2    1  type (see Bulk* constants)
//	  3    n  repeated: length (2 bytes) then a 0x0200-shaped location body
//
// This message routinely exceeds a single frame and arrives sub-packaged.
type BulkLocationUpload struct {
	// Type distinguishes a routine batch from a blind-spot replay.
	Type uint8
	// Items are the positions, in wire order.
	Items []LocationReport
}

// MsgID implements [Body].
func (*BulkLocationUpload) MsgID() MsgID { return MsgBulkLocationUpload }

// DecodeBody implements [Body].
func (b *BulkLocationUpload) DecodeBody(c *Cursor, opts Options) error {
	count := int(c.U16())
	b.Type = c.U8()
	if err := c.Err(); err != nil {
		return err
	}

	// The declared count is attacker-controlled, so the slice is sized against
	// what the body could actually hold rather than against the claim. The
	// minimum encoded item is 2 length bytes plus a 28-byte location body.
	const minItemLen = 2 + 28
	b.Items = make([]LocationReport, 0, min(count, c.Remaining()/minItemLen+1))

	for range count {
		n := int(c.U16())
		item := c.Bytes(n)
		if c.Err() != nil {
			return c.Err()
		}
		var loc LocationReport
		ic := NewCursor(item)
		if err := loc.DecodeBody(ic, opts); err != nil {
			return err
		}
		b.Items = append(b.Items, loc)
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *BulkLocationUpload) AppendBody(dst []byte, opts Options) ([]byte, error) {
	if len(b.Items) > 0xffff {
		return dst, &FieldError{Field: "items", Value: len(b.Items), Reason: "exceeds the 16-bit count field"}
	}
	//nolint:gosec // G115: bounds-checked immediately above
	dst = AppendU16(dst, uint16(len(b.Items)))
	dst = AppendU8(dst, b.Type)

	for i := range b.Items {
		item, err := b.Items[i].AppendBody(nil, opts)
		if err != nil {
			return dst, err
		}
		if len(item) > 0xffff {
			return dst, &FieldError{Field: "item", Value: len(item), Reason: "exceeds the 16-bit length field"}
		}
		//nolint:gosec // G115: bounds-checked immediately above
		dst = AppendU16(dst, uint16(len(item)))
		dst = append(dst, item...)
	}
	return dst, nil
}
