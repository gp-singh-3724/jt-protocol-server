package jt808

import "time"

// Playback control actions carried by [PlaybackControl].
const (
	PlaybackStart uint8 = 0
	PlaybackPause uint8 = 1
	PlaybackStop  uint8 = 2
	PlaybackFast  uint8 = 3
	PlaybackSlow  uint8 = 4
	PlaybackSeek  uint8 = 5
)

// PlaybackControl is message 0x9202, platform to terminal.
//
//	off  len  field
//	  0    1  logical channel
//	  1    1  control action (see Playback* constants)
//	  2    1  speed multiplier
//	  3    6  seek position, BCD; only meaningful for PlaybackSeek
type PlaybackControl struct {
	Channel    uint8
	Control    uint8
	Multiplier uint8
	SeekTo     time.Time
}

// MsgID implements [Body].
func (*PlaybackControl) MsgID() MsgID { return MsgPlaybackControl }

// DecodeBody implements [Body].
func (b *PlaybackControl) DecodeBody(c *Cursor, _ Options) error {
	b.Channel = c.U8()
	b.Control = c.U8()
	b.Multiplier = c.U8()
	digits := c.BCD(6)
	if err := c.Err(); err != nil {
		return err
	}
	var err error
	b.SeekTo, err = DecodeBCDTime(digits)
	return err
}

// AppendBody implements [Body].
func (b *PlaybackControl) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = append(dst, b.Channel, b.Control, b.Multiplier)
	return AppendBCDTime(dst, b.SeekTo), nil
}
