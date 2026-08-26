package jt808

// Outcomes reported by [CameraShotResp].
const (
	ShotOK                 uint8 = 0
	ShotFailed             uint8 = 1
	ShotChannelUnsupported uint8 = 2
)

// CameraShotResp is message 0x0805, terminal to platform.
//
//	off  len  field
//	  0    2  serial of the 0x8801 being answered
//	  2    1  result (see Shot* constants)
//	  3    2  multimedia identifier count
//	  5   4n  multimedia identifiers
//
// The platform could already command a snapshot with 0x8801 and had no decoder
// for the reply, which meant the identifiers needed to fetch the resulting
// image were being thrown away. The periodic-image-capture requirement depends
// on this message.
//
// The count and identifier list are absent when the result is not ShotOK, which
// is why the count is read only after the result is known good.
type CameraShotResp struct {
	// AckSerial identifies the 0x8801 this answers.
	AckSerial uint16
	// Result is the outcome.
	Result uint8
	// MediaIDs are the items produced, empty unless Result is ShotOK.
	MediaIDs []uint32
}

// MsgID implements [Body].
func (*CameraShotResp) MsgID() MsgID { return MsgCameraShotResp }

// DecodeBody implements [Body].
func (b *CameraShotResp) DecodeBody(c *Cursor, _ Options) error {
	b.AckSerial = c.U16()
	b.Result = c.U8()
	b.MediaIDs = nil
	if c.Err() != nil || b.Result != ShotOK {
		return c.Err()
	}
	// A terminal that reports success and then stops is not an error: some
	// firmware omits the list entirely when nothing was captured.
	if c.Remaining() == 0 {
		return nil
	}

	n := int(c.U16())
	if c.Err() != nil {
		return c.Err()
	}
	b.MediaIDs = make([]uint32, 0, min(n, c.Remaining()/4))
	for range n {
		id := c.U32()
		if c.Err() != nil {
			return c.Err()
		}
		b.MediaIDs = append(b.MediaIDs, id)
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *CameraShotResp) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU8(AppendU16(dst, b.AckSerial), b.Result)
	if b.Result != ShotOK {
		return dst, nil
	}
	if len(b.MediaIDs) > 0xFFFF {
		return dst, &FieldError{Field: "media id count", Value: len(b.MediaIDs), Reason: "exceeds 65535"}
	}
	//nolint:gosec // G115: bounds-checked immediately above
	dst = AppendU16(dst, uint16(len(b.MediaIDs)))
	for _, id := range b.MediaIDs {
		dst = AppendU32(dst, id)
	}
	return dst, nil
}
