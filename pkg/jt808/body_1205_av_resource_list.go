package jt808

import "time"

// Resource is one stored recording a terminal reports.
type Resource struct {
	Channel    uint8
	Start      time.Time
	End        time.Time
	AlarmFlags uint64
	MediaType  uint8
	StreamType uint8
	Storage    uint8
	// SizeBytes is the file size, used to estimate transfer cost before
	// asking for an upload.
	SizeBytes uint32
}

// resourceLen is the encoded width of one entry.
const resourceLen = 28

// AVResourceList is message 0x1205, terminal to platform: the recordings it
// holds.
//
//	off  len  field
//	  0    2  serial of the query being answered
//	  2    4  item count
//	  6   28  repeated: channel, start, end, alarms, types, size
//
// A terminal with a full 512 GB card can list thousands of entries, so this
// message routinely arrives sub-packaged.
type AVResourceList struct {
	AckSerial uint16
	Resources []Resource
}

// MsgID implements [Body].
func (*AVResourceList) MsgID() MsgID { return MsgAVResourceList }

// DecodeBody implements [Body].
func (b *AVResourceList) DecodeBody(c *Cursor, _ Options) error {
	b.AckSerial = c.U16()
	count := int(c.U32())
	if err := c.Err(); err != nil {
		return err
	}

	// Sized against what the body can hold rather than the declared count,
	// which is attacker-controlled.
	b.Resources = make([]Resource, 0, min(count, c.Remaining()/resourceLen+1))
	for range count {
		var r Resource
		r.Channel = c.U8()
		start, end := c.BCD(6), c.BCD(6)
		r.AlarmFlags = c.U64()
		r.MediaType = c.U8()
		r.StreamType = c.U8()
		r.Storage = c.U8()
		r.SizeBytes = c.U32()
		if err := c.Err(); err != nil {
			return err
		}
		var err error
		if r.Start, err = DecodeBCDTime(start); err != nil {
			return err
		}
		if r.End, err = DecodeBCDTime(end); err != nil {
			return err
		}
		b.Resources = append(b.Resources, r)
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *AVResourceList) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU16(dst, b.AckSerial)
	//nolint:gosec // G115: a slice length cannot exceed uint32 on any supported platform
	dst = AppendU32(dst, uint32(len(b.Resources)))
	for _, r := range b.Resources {
		dst = AppendU8(dst, r.Channel)
		dst = AppendBCDTime(dst, r.Start)
		dst = AppendBCDTime(dst, r.End)
		dst = AppendU64(dst, r.AlarmFlags)
		dst = append(dst, r.MediaType, r.StreamType, r.Storage)
		dst = AppendU32(dst, r.SizeBytes)
	}
	return dst, nil
}
