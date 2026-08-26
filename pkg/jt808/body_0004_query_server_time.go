package jt808

import "time"

// QueryServerTime is message 0x0004, terminal to platform. The body is empty.
//
// This exists because the protocol's timestamps are the weakest part of it.
// They are BCD in UTC+8, they carry no timezone, and a device with a wrong
// clock produces positions that look entirely reasonable and sort into the
// wrong order. Letting the terminal ask is cheaper than reconciling afterwards.
type QueryServerTime struct{}

// MsgID implements [Body].
func (*QueryServerTime) MsgID() MsgID { return MsgQueryServerTime }

// DecodeBody implements [Body].
func (*QueryServerTime) DecodeBody(*Cursor, Options) error { return nil }

// AppendBody implements [Body].
func (*QueryServerTime) AppendBody(dst []byte, _ Options) ([]byte, error) { return dst, nil }

// QueryServerTimeResp is message 0x8004, platform to terminal.
//
//	off  len  field
//	  0    6  platform time, BCD YYMMDDhhmmss in UTC+8
type QueryServerTimeResp struct {
	// Time is the platform's clock, normalised to UTC. It is encoded in the
	// protocol's UTC+8 frame on the way out, like every other timestamp here.
	Time time.Time
}

// MsgID implements [Body].
func (*QueryServerTimeResp) MsgID() MsgID { return MsgQueryServerTimeResp }

// DecodeBody implements [Body].
func (b *QueryServerTimeResp) DecodeBody(c *Cursor, _ Options) error {
	digits := c.BCD(6)
	if err := c.Err(); err != nil {
		return err
	}
	t, err := DecodeBCDTime(digits)
	if err != nil {
		return err
	}
	b.Time = t
	return nil
}

// AppendBody implements [Body].
func (b *QueryServerTimeResp) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return AppendBCDTime(dst, b.Time), nil
}
