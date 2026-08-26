package jt808

import "time"

// Upload conditions carried by [FileUploadRequest].
const (
	// UploadAll transfers everything matching the window.
	UploadAll uint8 = 0
	// UploadUnsentOnly skips files the terminal believes it already sent.
	UploadUnsentOnly uint8 = 1
)

// FileUploadRequest is message 0x9206, platform to terminal: push matching
// recordings to an FTP target.
//
//	off  len  field
//	  0    1  server address length
//	  1    n  server address
//	       2  port
//	       1  username length
//	       n  username
//	       1  password length
//	       n  password
//	       1  upload path length
//	       n  upload path
//	       1  logical channel
//	       6  start time, BCD
//	       6  end time, BCD
//	       8  alarm filter
//	       1  media type
//	       1  stream type
//	       1  storage location
//	       1  upload condition
//
// This message carries an FTP password in clear text on a link with no
// transport security. Two consequences: the credential must be per-device and
// short-lived, and this body must never be written to a log or a wire capture
// at any level. See docs/04-operations/security.md.
type FileUploadRequest struct {
	ServerAddr string
	Port       uint16
	Username   string
	// Password is transmitted in clear. Never log this field.
	Password    string
	Path        string
	Channel     uint8
	Start       time.Time
	End         time.Time
	AlarmFilter uint64
	MediaType   uint8
	StreamType  uint8
	Storage     uint8
	Condition   uint8
}

// MsgID implements [Body].
func (*FileUploadRequest) MsgID() MsgID { return MsgFileUploadRequest }

// LogValue implements slog.LogValuer so that the credential cannot reach a log
// line by accident — including through a lazy %v of the whole struct.
func (b *FileUploadRequest) LogValue() any {
	return struct {
		ServerAddr string
		Port       uint16
		Username   string
		Path       string
		Channel    uint8
	}{b.ServerAddr, b.Port, b.Username, b.Path, b.Channel}
}

// DecodeBody implements [Body].
func (b *FileUploadRequest) DecodeBody(c *Cursor, _ Options) error {
	b.ServerAddr = c.GBK(int(c.U8()))
	b.Port = c.U16()
	b.Username = c.GBK(int(c.U8()))
	b.Password = c.GBK(int(c.U8()))
	b.Path = c.GBK(int(c.U8()))
	b.Channel = c.U8()
	start, end := c.BCD(6), c.BCD(6)
	b.AlarmFilter = c.U64()
	b.MediaType = c.U8()
	b.StreamType = c.U8()
	b.Storage = c.U8()
	b.Condition = c.U8()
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
func (b *FileUploadRequest) AppendBody(dst []byte, _ Options) ([]byte, error) {
	var err error
	for _, field := range []struct {
		name  string
		value string
	}{
		{"serverAddr", b.ServerAddr},
	} {
		if dst, err = appendLengthPrefixed(dst, field.name, field.value); err != nil {
			return dst, err
		}
	}
	dst = AppendU16(dst, b.Port)
	for _, field := range []struct {
		name  string
		value string
	}{
		{"username", b.Username},
		{"password", b.Password},
		{"path", b.Path},
	} {
		if dst, err = appendLengthPrefixed(dst, field.name, field.value); err != nil {
			return dst, err
		}
	}
	dst = AppendU8(dst, b.Channel)
	dst = AppendBCDTime(dst, b.Start)
	dst = AppendBCDTime(dst, b.End)
	dst = AppendU64(dst, b.AlarmFilter)
	return append(dst, b.MediaType, b.StreamType, b.Storage, b.Condition), nil
}

// appendLengthPrefixed writes a GBK string behind a single length byte.
func appendLengthPrefixed(dst []byte, name, value string) ([]byte, error) {
	enc, err := AppendGBK(nil, value)
	if err != nil {
		return dst, err
	}
	if len(enc) > 255 {
		return dst, &FieldError{Field: name, Value: len(enc), Reason: "exceeds the 255-byte length prefix"}
	}
	//nolint:gosec // G115: len(enc) bounds-checked against 255 immediately above
	dst = AppendU8(dst, byte(len(enc)))
	return append(dst, enc...), nil
}
