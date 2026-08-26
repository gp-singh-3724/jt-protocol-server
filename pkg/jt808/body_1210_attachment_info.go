package jt808

// AttachmentInfo is message 0x1210, terminal to platform: the manifest of files
// it is about to upload for an alarm.
//
// The body layout belongs to the T/JSATL12 extension rather than to JT/T 808,
// so it is decoded by pkg/jtsatl. Keeping the payload opaque here avoids this
// package depending on an extension whose framing is still unconfirmed against
// hardware.
type AttachmentInfo struct {
	// Payload is the raw body, for pkg/jtsatl.DecodeAttachmentInfo.
	Payload []byte
}

// MsgID implements [Body].
func (*AttachmentInfo) MsgID() MsgID { return MsgAttachmentInfo }

// DecodeBody implements [Body].
func (b *AttachmentInfo) DecodeBody(c *Cursor, _ Options) error {
	b.Payload = c.Rest()
	return c.Err()
}

// AppendBody implements [Body].
func (b *AttachmentInfo) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return append(dst, b.Payload...), nil
}
