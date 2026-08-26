package jt808

// AttachmentUploadCommand is message 0x9208, platform to terminal: send the
// evidence for this alarm to the given attachment server.
//
//	off  len  field
//	  0    1  server address length
//	  1    n  server address
//	       2  TCP port
//	       2  UDP port
//	      16  alarm identifier
//	      32  platform-assigned alarm number
//	      16  reserved
//
// The attachment server is a third listener, separate from both the JT/T 808
// gateway and the JT/T 1078 media relay. It must not share a port with the
// media relay: the two use the same four-byte frame marker, so a packet from
// one would resynchronise a reader for the other.
type AttachmentUploadCommand struct {
	ServerAddr string
	TCPPort    uint16
	UDPPort    uint16
	// AlarmIdentifier is the sixteen-byte token the alarm carried. Every
	// uploaded file repeats it, and it is the only way to attach evidence to
	// the event it evidences.
	AlarmIdentifier [16]byte
	// AlarmNumber is the platform's own reference for the alarm.
	AlarmNumber string
	Reserved    [16]byte
}

// MsgID implements [Body].
func (*AttachmentUploadCommand) MsgID() MsgID { return MsgAttachmentUploadCommand }

const (
	attachIdentifierLen = 16
	attachNumberLen     = 32
	attachReservedLen   = 16
)

// DecodeBody implements [Body].
func (b *AttachmentUploadCommand) DecodeBody(c *Cursor, _ Options) error {
	b.ServerAddr = c.GBK(int(c.U8()))
	b.TCPPort = c.U16()
	b.UDPPort = c.U16()

	id := c.Bytes(attachIdentifierLen)
	number := c.GBK(attachNumberLen)
	reserved := c.Bytes(attachReservedLen)
	if err := c.Err(); err != nil {
		return err
	}
	copy(b.AlarmIdentifier[:], id)
	copy(b.Reserved[:], reserved)
	b.AlarmNumber = number
	return nil
}

// AppendBody implements [Body].
func (b *AttachmentUploadCommand) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst, err := appendLengthPrefixed(dst, "serverAddr", b.ServerAddr)
	if err != nil {
		return dst, err
	}
	dst = AppendU16(dst, b.TCPPort)
	dst = AppendU16(dst, b.UDPPort)
	dst = append(dst, b.AlarmIdentifier[:]...)
	if dst, err = AppendGBKPadded(dst, b.AlarmNumber, attachNumberLen); err != nil {
		return dst, err
	}
	return append(dst, b.Reserved[:]...), nil
}
