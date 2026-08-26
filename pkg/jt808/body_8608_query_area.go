package jt808

// Shapes addressable by [QueryAreaOrRoute].
const (
	ShapeCircular    uint8 = 1
	ShapeRectangular uint8 = 2
	ShapePolygon     uint8 = 3
	ShapeRoute       uint8 = 4
)

// QueryAreaOrRoute is message 0x8608, platform to terminal.
//
//	off  len  field
//	  0    1  shape (see Shape* constants)
//	  1    4  identifier count, zero to query all of this shape
//	  5   4n  identifiers
//
// This is the only way to read back what a terminal actually holds. A platform
// that sets geofences and never queries them is trusting that every set
// succeeded on every device, which across a fleet is never true.
type QueryAreaOrRoute struct {
	// Shape selects which kind of definition to return.
	Shape uint8
	// IDs narrows the query. Empty returns everything of that shape.
	IDs []uint32
}

// MsgID implements [Body].
func (*QueryAreaOrRoute) MsgID() MsgID { return MsgQueryAreaOrRoute }

// DecodeBody implements [Body].
func (b *QueryAreaOrRoute) DecodeBody(c *Cursor, _ Options) error {
	b.Shape = c.U8()
	n := int(c.U32())
	if c.Err() != nil {
		return c.Err()
	}
	if n < 0 || n > c.Remaining()/4 {
		// Never trust a length field. A count of four billion in a five-byte
		// body is the shape of a malformed frame, not a large query.
		c.Failf("identifier count", n, "exceeds the bytes present")
		return c.Err()
	}
	b.IDs = make([]uint32, 0, n)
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
func (b *QueryAreaOrRoute) AppendBody(dst []byte, _ Options) ([]byte, error) {
	if len(b.IDs) > 0xffffffff {
		return dst, &FieldError{Field: "identifier count", Value: len(b.IDs), Reason: "exceeds the 32-bit count field"}
	}
	//nolint:gosec // G115: bounds-checked immediately above
	dst = AppendU32(AppendU8(dst, b.Shape), uint32(len(b.IDs)))
	for _, id := range b.IDs {
		dst = AppendU32(dst, id)
	}
	return dst, nil
}

// QueryAreaOrRouteResp is message 0x0608, terminal to platform.
//
//	off  len  field
//	  0    1  shape
//	  1    4  item count
//	  5    n  items, encoded exactly as in the matching set message
//
// The payload is deliberately kept as raw bytes rather than decoded into typed
// areas here.
//
// The standard specifies the items as "the same as in the corresponding
// setting message", but a setting message's items are preceded by a policy and
// a one-byte count that are absent here, and the per-item length is variable in
// a way that cannot be recovered without knowing the shape. Decoding it inline
// would mean three near-copies of decoders that already exist, each subtly
// different, which is exactly the kind of duplication that drifts.
//
// [QueryAreaOrRouteResp.Areas] reconstructs a synthetic set message and decodes
// through the real decoder instead, so there is one implementation of each
// item format and this message cannot disagree with the message that created
// the data.
type QueryAreaOrRouteResp struct {
	// Shape says how to read Payload.
	Shape uint8
	// Count is the item count the terminal declared.
	Count uint32
	// Payload is the encoded items, copied out of the frame.
	Payload []byte
}

// MsgID implements [Body].
func (*QueryAreaOrRouteResp) MsgID() MsgID { return MsgQueryAreaOrRouteResp }

// DecodeBody implements [Body].
func (b *QueryAreaOrRouteResp) DecodeBody(c *Cursor, _ Options) error {
	b.Shape = c.U8()
	b.Count = c.U32()
	if c.Err() != nil {
		return c.Err()
	}
	b.Payload = append([]byte(nil), c.Rest()...)
	return c.Err()
}

// AppendBody implements [Body].
func (b *QueryAreaOrRouteResp) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU32(AppendU8(dst, b.Shape), b.Count)
	return append(dst, b.Payload...), nil
}

// Areas decodes the payload into the typed body for its shape.
//
// It returns a [Body] that is one of [SetCircularArea], [SetRectangularArea],
// [SetPolygonArea] or [SetRoute], reusing those decoders rather than
// reimplementing them. The returned set body's policy field is not meaningful:
// nothing is being set, and the value is synthesised to make the framing match.
func (b *QueryAreaOrRouteResp) Areas(opts Options) (Body, error) {
	if b.Count > 255 {
		return nil, &FieldError{
			Field:  "item count",
			Value:  b.Count,
			Reason: "more items than a set message's one-byte count can express",
		}
	}
	count := uint8(b.Count)

	switch b.Shape {
	case ShapeCircular:
		var out SetCircularArea
		return &out, out.DecodeBody(NewCursor(append([]byte{AreaReplaceAll, count}, b.Payload...)), opts)
	case ShapeRectangular:
		var out SetRectangularArea
		return &out, out.DecodeBody(NewCursor(append([]byte{AreaReplaceAll, count}, b.Payload...)), opts)
	case ShapePolygon:
		// A polygon set message carries exactly one area and no count, so the
		// payload is already in the right shape.
		var out SetPolygonArea
		return &out, out.DecodeBody(NewCursor(b.Payload), opts)
	case ShapeRoute:
		var out SetRoute
		return &out, out.DecodeBody(NewCursor(b.Payload), opts)
	default:
		return nil, &FieldError{Field: "shape", Value: b.Shape, Reason: "not one of the four defined shapes"}
	}
}
