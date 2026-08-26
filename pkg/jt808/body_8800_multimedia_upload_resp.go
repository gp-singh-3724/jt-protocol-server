package jt808

// MultimediaUploadResp is message 0x8800, platform to terminal: acknowledgement
// of a capture upload, optionally requesting missing parts.
//
//	off  len  field
//	  0    4  multimedia id
//	  4    1  count of parts to resend; absent entirely when none
//	  5   2n  part indices
//
// A body of exactly four bytes means the upload is complete. Anything longer is
// a retransmission request.
type MultimediaUploadResp struct {
	// MediaID identifies the upload being acknowledged.
	MediaID uint32
	// Retransmit lists the 1-based part indices to resend. Empty means the
	// upload was received in full.
	Retransmit []uint16
}

// MsgID implements [Body].
func (*MultimediaUploadResp) MsgID() MsgID { return MsgMultimediaUploadResp }

// Complete reports whether the platform received the whole upload.
func (b *MultimediaUploadResp) Complete() bool { return len(b.Retransmit) == 0 }

// DecodeBody implements [Body].
func (b *MultimediaUploadResp) DecodeBody(c *Cursor, _ Options) error {
	b.MediaID = c.U32()
	if c.Err() != nil || c.Remaining() == 0 {
		return c.Err()
	}
	n := int(c.U8())
	if c.Err() != nil {
		return c.Err()
	}
	b.Retransmit = make([]uint16, 0, min(n, c.Remaining()/2))
	for range n {
		b.Retransmit = append(b.Retransmit, c.U16())
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *MultimediaUploadResp) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU32(dst, b.MediaID)
	if len(b.Retransmit) == 0 {
		return dst, nil
	}
	if len(b.Retransmit) > 255 {
		return dst, &FieldError{Field: "retransmit", Value: len(b.Retransmit), Reason: "exceeds the 255-entry count field"}
	}
	//nolint:gosec // G115: len(b.Retransmit) bounds-checked against 255 immediately above
	dst = AppendU8(dst, byte(len(b.Retransmit)))
	for _, i := range b.Retransmit {
		dst = AppendU16(dst, i)
	}
	return dst, nil
}
