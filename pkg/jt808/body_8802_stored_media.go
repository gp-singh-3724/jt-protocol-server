package jt808

import "time"

// ChannelAll addresses every channel in a stored-media query.
const ChannelAll uint8 = 0

// MediaEventAll matches any event code in a stored-media query.
const MediaEventAll uint8 = 0xFF

// Deletion policies for [StoredMediaUpload].
const (
	MediaKeep   uint8 = 0
	MediaDelete uint8 = 1
)

// StoredMediaQuery is message 0x8802, platform to terminal.
//
//	off  len  field
//	  0    1  media kind (see MediaKind* constants)
//	  1    1  channel, 0 for all
//	  2    1  event code, 0xFF for all
//	  3    6  window start, BCD YYMMDDhhmmss
//	  9    6  window end, BCD
//
// This is the "event-based video retrieval" of the requirement documents: find
// what the device recorded around a collision without streaming the whole card.
type StoredMediaQuery struct {
	// Kind selects images, audio or video.
	Kind uint8
	// Channel is the logical channel, or ChannelAll.
	Channel uint8
	// Event filters by what triggered the recording, or MediaEventAll.
	Event uint8
	// From and To bound the search. Both are normalised to UTC and encoded in
	// the protocol's UTC+8 frame.
	From time.Time
	To   time.Time
}

// MsgID implements [Body].
func (*StoredMediaQuery) MsgID() MsgID { return MsgStoredMediaQuery }

// DecodeBody implements [Body].
func (b *StoredMediaQuery) DecodeBody(c *Cursor, _ Options) error {
	b.Kind = c.U8()
	b.Channel = c.U8()
	b.Event = c.U8()
	var err error
	if b.From, err = readBCDTime(c); err != nil {
		return err
	}
	if b.To, err = readBCDTime(c); err != nil {
		return err
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *StoredMediaQuery) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = append(dst, b.Kind, b.Channel, b.Event)
	dst = AppendBCDTime(dst, b.From)
	return AppendBCDTime(dst, b.To), nil
}

// readBCDTime reads a BCD[6] timestamp through the cursor's sticky error.
func readBCDTime(c *Cursor) (time.Time, error) {
	digits := c.BCD(6)
	if err := c.Err(); err != nil {
		return time.Time{}, err
	}
	return DecodeBCDTime(digits)
}

// StoredMediaItem is one entry in a [StoredMediaQueryResp].
//
//	off  len  field
//	  0    4  multimedia identifier
//	  4    1  media kind
//	  5    1  channel
//	  6    1  event code
//	  7   28  location at the time of recording, no TLV extensions
type StoredMediaItem struct {
	MediaID  uint32
	Kind     uint8
	Channel  uint8
	Event    uint8
	Location LocationReport
}

// StoredMediaQueryResp is message 0x0802, terminal to platform.
//
//	off  len  field
//	  0    2  serial of the 0x8802 being answered
//	  2    2  item count
//	  4   35n items
//
// The response carries a position per item, which is what makes an index
// useful: an operator asks "what did this vehicle record near this junction"
// rather than "what did it record at some time".
type StoredMediaQueryResp struct {
	// AckSerial identifies the query this answers.
	AckSerial uint16
	// Items is the index. It can be long enough to be sub-packaged.
	Items []StoredMediaItem
}

// MsgID implements [Body].
func (*StoredMediaQueryResp) MsgID() MsgID { return MsgStoredMediaQueryResp }

// storedMediaItemLen is one item: 4+1+1+1 header plus a fixed location.
const storedMediaItemLen = 7 + locationFixedLen

// DecodeBody implements [Body].
func (b *StoredMediaQueryResp) DecodeBody(c *Cursor, opts Options) error {
	b.AckSerial = c.U16()
	n := int(c.U16())
	if c.Err() != nil {
		return c.Err()
	}

	// Bound the allocation by what is actually present rather than by what the
	// count claims: never trust a length field.
	b.Items = make([]StoredMediaItem, 0, min(n, c.Remaining()/storedMediaItemLen))
	for range n {
		var it StoredMediaItem
		it.MediaID = c.U32()
		it.Kind = c.U8()
		it.Channel = c.U8()
		it.Event = c.U8()
		fixed := c.Bytes(locationFixedLen)
		if c.Err() != nil {
			return c.Err()
		}
		if err := it.Location.DecodeBody(NewCursor(fixed), opts); err != nil {
			return err
		}
		b.Items = append(b.Items, it)
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *StoredMediaQueryResp) AppendBody(dst []byte, opts Options) ([]byte, error) {
	if len(b.Items) > 0xFFFF {
		return dst, &FieldError{Field: "item count", Value: len(b.Items), Reason: "exceeds 65535"}
	}
	//nolint:gosec // G115: bounds-checked immediately above
	dst = AppendU16(AppendU16(dst, b.AckSerial), uint16(len(b.Items)))
	for i := range b.Items {
		it := &b.Items[i]
		dst = AppendU32(dst, it.MediaID)
		dst = append(dst, it.Kind, it.Channel, it.Event)

		loc, err := it.Location.AppendBody(nil, opts)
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
	}
	return dst, nil
}

// StoredMediaUpload is message 0x8803, platform to terminal.
//
//	off  len  field
//	  0   15  the same selection fields as 0x8802
//	 15    1  delete flag (see MediaKeep, MediaDelete)
//
// Uploading with MediaDelete is irreversible and the only copy of a clip may be
// on the card, so dispatch treats it as destructive and requires confirmation.
type StoredMediaUpload struct {
	// Selection is which media to upload.
	Selection StoredMediaQuery
	// Delete removes the media from the card once uploaded.
	Delete uint8
}

// MsgID implements [Body].
func (*StoredMediaUpload) MsgID() MsgID { return MsgStoredMediaUpload }

// Destructive reports whether this command loses data, which it does whenever
// it is asked to delete what it uploads.
func (b *StoredMediaUpload) Destructive() bool { return b.Delete == MediaDelete }

// DecodeBody implements [Body].
func (b *StoredMediaUpload) DecodeBody(c *Cursor, opts Options) error {
	if err := b.Selection.DecodeBody(c, opts); err != nil {
		return err
	}
	b.Delete = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *StoredMediaUpload) AppendBody(dst []byte, opts Options) ([]byte, error) {
	dst, err := b.Selection.AppendBody(dst, opts)
	if err != nil {
		return dst, err
	}
	return AppendU8(dst, b.Delete), nil
}

// SingleMediaUpload is message 0x8805, platform to terminal.
//
//	off  len  field
//	  0    4  multimedia identifier
//	  4    1  delete flag
//
// The identifier comes from 0x0800, 0x0802 or 0x0805.
type SingleMediaUpload struct {
	// MediaID is the item to upload.
	MediaID uint32
	// Delete removes it from the card once uploaded.
	Delete uint8
}

// MsgID implements [Body].
func (*SingleMediaUpload) MsgID() MsgID { return MsgSingleMediaUpload }

// Destructive reports whether this command loses data.
func (b *SingleMediaUpload) Destructive() bool { return b.Delete == MediaDelete }

// DecodeBody implements [Body].
func (b *SingleMediaUpload) DecodeBody(c *Cursor, _ Options) error {
	b.MediaID = c.U32()
	b.Delete = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *SingleMediaUpload) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return AppendU8(AppendU32(dst, b.MediaID), b.Delete), nil
}
