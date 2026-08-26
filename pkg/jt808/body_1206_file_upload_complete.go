package jt808

// FileUploadComplete is message 0x1206, terminal to platform: the outcome of a
// 0x9206 upload instruction.
//
//	off  len  field
//	  0    2  serial of the instruction being answered
//	  2    1  result (0 succeeded, 1 failed, 2 cancelled)
type FileUploadComplete struct {
	AckSerial uint16
	Result    uint8
}

// Upload outcomes carried by [FileUploadComplete].
const (
	UploadSucceeded uint8 = 0
	UploadFailed    uint8 = 1
	UploadCancelled uint8 = 2
)

// MsgID implements [Body].
func (*FileUploadComplete) MsgID() MsgID { return MsgFileUploadComplete }

// OK reports whether the transfer succeeded.
func (b *FileUploadComplete) OK() bool { return b.Result == UploadSucceeded }

// DecodeBody implements [Body].
func (b *FileUploadComplete) DecodeBody(c *Cursor, _ Options) error {
	b.AckSerial = c.U16()
	b.Result = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *FileUploadComplete) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU16(dst, b.AckSerial)
	return AppendU8(dst, b.Result), nil
}
