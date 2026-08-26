package jt808

// MultimediaUpload is message 0x0801, terminal to platform: the capture itself.
//
//	off  len  field
//	  0    4  multimedia id
//	  4    1  kind (see MediaKind* constants)
//	  5    1  format
//	  6    1  event code
//	  7    1  channel id
//	  8   28  location report at the moment of capture (0x0200 layout)
//	 36    n  payload
//
// This is the snapshot path, and the highest-volume payload the signalling
// plane carries. Periodic capture across a large fleet produces tens of
// terabytes a day at aggressive intervals, so ingest applies per-tenant
// admission control rather than accepting whatever arrives.
type MultimediaUpload struct {
	// MediaID correlates with the preceding 0x0800 notice.
	MediaID uint32
	// Kind is image, audio, or video.
	Kind uint8
	// Format is the container or codec.
	Format uint8
	// Event is why the capture happened.
	Event uint8
	// Channel is the logical camera channel.
	Channel uint8
	// Location is the position at the moment of capture. Its extension list is
	// always empty here: the field is a fixed 28 bytes.
	Location LocationReport
	// Payload is the media bytes, copied out of the input.
	Payload []byte
}

// MsgID implements [Body].
func (*MultimediaUpload) MsgID() MsgID { return MsgMultimediaUpload }

// locationFixedLen is the 0x0200 body without its TLV extension list. The
// embedded location in 0x0801 is exactly this wide.
const locationFixedLen = 28

// DecodeBody implements [Body].
func (b *MultimediaUpload) DecodeBody(c *Cursor, opts Options) error {
	b.MediaID = c.U32()
	b.Kind = c.U8()
	b.Format = c.U8()
	b.Event = c.U8()
	b.Channel = c.U8()

	fixed := c.Bytes(locationFixedLen)
	if c.Err() != nil {
		return c.Err()
	}
	if err := b.Location.DecodeBody(NewCursor(fixed), opts); err != nil {
		return err
	}
	b.Payload = c.Rest()
	return c.Err()
}

// AppendBody implements [Body].
func (b *MultimediaUpload) AppendBody(dst []byte, opts Options) ([]byte, error) {
	dst = AppendU32(dst, b.MediaID)
	dst = append(dst, b.Kind, b.Format, b.Event, b.Channel)

	loc, err := b.Location.AppendBody(nil, opts)
	if err != nil {
		return dst, err
	}
	if len(loc) != locationFixedLen {
		return dst, &FieldError{
			Field:  "location",
			Value:  len(loc),
			Reason: "embedded location must be exactly 28 bytes with no TLV extensions",
		}
	}
	dst = append(dst, loc...)
	return append(dst, b.Payload...), nil
}
