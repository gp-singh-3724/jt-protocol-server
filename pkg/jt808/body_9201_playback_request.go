package jt808

import "time"

// Storage selection carried by playback and resource messages.
const (
	StorageAny    uint8 = 0
	StorageMain   uint8 = 1
	StorageBackup uint8 = 2
)

// Playback modes carried by [PlaybackRequest].
const (
	PlaybackNormal      uint8 = 0
	PlaybackFastForward uint8 = 1
	PlaybackKeyframe    uint8 = 2
	PlaybackSingleFrame uint8 = 3
)

// PlaybackRequest is message 0x9201, platform to terminal: stream a stored
// recording to the relay.
//
//	off  len  field
//	  0    1  server address length
//	  1    n  server address
//	       2  TCP port
//	       2  UDP port
//	       1  logical channel
//	       1  media type
//	       1  stream type
//	       1  storage location
//	       1  playback mode
//	       1  fast-forward multiplier
//	       6  start time, BCD
//	       6  end time, BCD
//
// An all-zero start and end time means "play from the beginning", which is how
// a terminal is asked for whatever it still has.
type PlaybackRequest struct {
	ServerAddr string
	TCPPort    uint16
	UDPPort    uint16
	Channel    uint8
	MediaType  uint8
	StreamType uint8
	Storage    uint8
	Mode       uint8
	Multiplier uint8
	Start      time.Time
	End        time.Time
}

// MsgID implements [Body].
func (*PlaybackRequest) MsgID() MsgID { return MsgPlaybackRequest }

// DecodeBody implements [Body].
func (b *PlaybackRequest) DecodeBody(c *Cursor, _ Options) error {
	n := int(c.U8())
	b.ServerAddr = c.GBK(n)
	b.TCPPort = c.U16()
	b.UDPPort = c.U16()
	b.Channel = c.U8()
	b.MediaType = c.U8()
	b.StreamType = c.U8()
	b.Storage = c.U8()
	b.Mode = c.U8()
	b.Multiplier = c.U8()

	start, end := c.BCD(6), c.BCD(6)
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
func (b *PlaybackRequest) AppendBody(dst []byte, _ Options) ([]byte, error) {
	addr, err := AppendGBK(nil, b.ServerAddr)
	if err != nil {
		return dst, err
	}
	if len(addr) > 255 {
		return dst, &FieldError{Field: "serverAddr", Value: len(addr), Reason: "exceeds the 255-byte length prefix"}
	}
	//nolint:gosec // G115: len(addr) bounds-checked against 255 immediately above
	dst = AppendU8(dst, byte(len(addr)))
	dst = append(dst, addr...)
	dst = AppendU16(dst, b.TCPPort)
	dst = AppendU16(dst, b.UDPPort)
	dst = append(dst, b.Channel, b.MediaType, b.StreamType, b.Storage, b.Mode, b.Multiplier)
	dst = AppendBCDTime(dst, b.Start)
	return AppendBCDTime(dst, b.End), nil
}
