package jt808

// AttachmentFileComplete is message 0x1212, terminal to platform: a file
// finished uploading. Its body shares the 0x1211 layout.
//
// Not every terminal sends this. A device that omits it leaves the platform
// waiting, which is why attachment sessions carry their own timeout rather than
// relying on the message arriving.
type AttachmentFileComplete struct {
	// Payload is the raw body, for pkg/jtsatl.DecodeFileTransfer.
	Payload []byte
}

// MsgID implements [Body].
func (*AttachmentFileComplete) MsgID() MsgID { return MsgAttachmentFileComplete }

// DecodeBody implements [Body].
func (b *AttachmentFileComplete) DecodeBody(c *Cursor, _ Options) error {
	b.Payload = c.Rest()
	return c.Err()
}

// AppendBody implements [Body].
func (b *AttachmentFileComplete) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return append(dst, b.Payload...), nil
}
