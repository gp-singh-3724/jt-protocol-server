package jt808

// AttachmentFileInfo is message 0x1211, terminal to platform: the file it is
// about to send. Its body belongs to T/JSATL12 and is decoded by pkg/jtsatl.
type AttachmentFileInfo struct {
	// Payload is the raw body, for pkg/jtsatl.DecodeFileTransfer.
	Payload []byte
}

// MsgID implements [Body].
func (*AttachmentFileInfo) MsgID() MsgID { return MsgAttachmentFileInfo }

// DecodeBody implements [Body].
func (b *AttachmentFileInfo) DecodeBody(c *Cursor, _ Options) error {
	b.Payload = c.Rest()
	return c.Err()
}

// AppendBody implements [Body].
func (b *AttachmentFileInfo) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return append(dst, b.Payload...), nil
}
