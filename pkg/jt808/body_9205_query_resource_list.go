package jt808

import "time"

// QueryResourceList is message 0x9205, platform to terminal: what recordings do
// you hold for this channel and window?
//
//	off  len  field
//	  0    1  logical channel; zero means every channel
//	  1    6  start time, BCD
//	  7    6  end time, BCD
//	 13    8  alarm filter bitmask
//	 21    1  media type
//	 22    1  stream type
//	 23    1  storage location
type QueryResourceList struct {
	Channel uint8
	Start   time.Time
	End     time.Time
	// AlarmFilter restricts results to recordings tagged with these alarms.
	// Zero means no filter, which is what an evidence search normally wants.
	AlarmFilter uint64
	MediaType   uint8
	StreamType  uint8
	Storage     uint8
}

// MsgID implements [Body].
func (*QueryResourceList) MsgID() MsgID { return MsgQueryResourceList }

// DecodeBody implements [Body].
func (b *QueryResourceList) DecodeBody(c *Cursor, _ Options) error {
	b.Channel = c.U8()
	start, end := c.BCD(6), c.BCD(6)
	b.AlarmFilter = c.U64()
	b.MediaType = c.U8()
	b.StreamType = c.U8()
	b.Storage = c.U8()
	if err := c.Err(); err != nil {
		return err
	}
	var err error
	if b.Start, err = DecodeBCDTime(start); err != nil {
		return err
	}
	b.End, err = DecodeBCDTime(end)
	return err
}

// AppendBody implements [Body].
func (b *QueryResourceList) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU8(dst, b.Channel)
	dst = AppendBCDTime(dst, b.Start)
	dst = AppendBCDTime(dst, b.End)
	dst = AppendU64(dst, b.AlarmFilter)
	return append(dst, b.MediaType, b.StreamType, b.Storage), nil
}
