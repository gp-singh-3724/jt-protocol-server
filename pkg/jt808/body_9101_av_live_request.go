package jt808

// Live stream data types carried by [AVLiveRequest].
const (
	// AVAudioVideo requests both streams.
	AVAudioVideo uint8 = 0
	// AVVideoOnly requests video without audio, which halves bandwidth when
	// nobody is listening.
	AVVideoOnly uint8 = 1
	// AVTwoWayTalk opens an intercom to the cab.
	AVTwoWayTalk uint8 = 2
	// AVListen opens a one-way listen from the cab.
	AVListen uint8 = 3
	// AVBroadcast plays audio into the cab.
	AVBroadcast uint8 = 4
	// AVTransparent carries pass-through data.
	AVTransparent uint8 = 5
)

// Stream selection carried by [AVLiveRequest].
const (
	// StreamMain is the full-bitrate stream.
	StreamMain uint8 = 0
	// StreamSub is the low-bitrate stream and our live-view default.
	//
	// At fleet scale this choice dominates the cost model: sub-stream is
	// roughly a quarter of main-stream bandwidth, and egress is the largest
	// single line item in the system. Main stream is opt-in and quota'd.
	// See ADR-0014 and docs/03-capacity/GENERATED-cost.md.
	StreamSub uint8 = 1
)

// AVLiveRequest is message 0x9101, platform to terminal: begin streaming to the
// given relay address.
//
//	off  len  field
//	  0    1  server address length
//	  1    n  server address, ASCII
//	       2  TCP port
//	       2  UDP port
//	       1  logical channel
//	       1  data type (see AV* constants)
//	       1  stream type (see Stream* constants)
//
// The address is handed to the terminal rather than being implied, which is
// what lets the media relay live somewhere other than the gateway — including
// on entirely different infrastructure, which is the point.
type AVLiveRequest struct {
	// ServerAddr is where the terminal should connect. Hostname or IP.
	ServerAddr string
	// TCPPort is the relay's TCP port; zero means do not use TCP.
	TCPPort uint16
	// UDPPort is the relay's UDP port; zero means do not use UDP.
	UDPPort uint16
	// Channel is the logical camera channel.
	Channel uint8
	// DataType selects audio, video, or an intercom mode.
	DataType uint8
	// StreamType selects main or sub stream.
	StreamType uint8
}

// MsgID implements [Body].
func (*AVLiveRequest) MsgID() MsgID { return MsgAVLiveRequest }

// DecodeBody implements [Body].
func (b *AVLiveRequest) DecodeBody(c *Cursor, _ Options) error {
	n := int(c.U8())
	b.ServerAddr = c.GBK(n)
	b.TCPPort = c.U16()
	b.UDPPort = c.U16()
	b.Channel = c.U8()
	b.DataType = c.U8()
	b.StreamType = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *AVLiveRequest) AppendBody(dst []byte, _ Options) ([]byte, error) {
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
	return append(dst, b.Channel, b.DataType, b.StreamType), nil
}
