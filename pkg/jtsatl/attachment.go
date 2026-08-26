package jtsatl

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// Attachment errors.
var (
	// ErrBadMarker means a file packet did not begin with the frame marker.
	ErrBadMarker = errors.New("jtsatl: file packet does not begin with the frame marker")
	// ErrOversize means a declared length exceeds the configured maximum.
	ErrOversize = errors.New("jtsatl: declared length exceeds the maximum")
)

// FileMarker begins every file-transfer packet on the attachment channel.
//
// It is the same four bytes JT/T 1078 uses for media. That is not a mistake in
// this implementation — the extension reuses the marker — but it does mean the
// attachment channel and the media channel must never share a port, because a
// packet from one would resynchronise a reader for the other.
var FileMarker = [4]byte{0x30, 0x31, 0x63, 0x64}

// File types carried by [FileInfo].
const (
	FileImage uint8 = 0x00
	FileAudio uint8 = 0x01
	FileVideo uint8 = 0x02
	FileText  uint8 = 0x03
	FileOther uint8 = 0x04
)

// FileTypeName renders a file type for a log line.
func FileTypeName(t uint8) string {
	switch t {
	case FileImage:
		return "image"
	case FileAudio:
		return "audio"
	case FileVideo:
		return "video"
	case FileText:
		return "text"
	default:
		return "other"
	}
}

// FileInfo describes one attachment.
type FileInfo struct {
	Name string
	Type uint8
	Size uint32
}

// Extension guesses a file extension from the declared type. Terminals often
// supply a name with no extension at all.
func (f FileInfo) Extension() string {
	switch f.Type {
	case FileImage:
		return ".jpg"
	case FileAudio:
		return ".wav"
	case FileVideo:
		return ".mp4"
	case FileText:
		return ".txt"
	default:
		return ".bin"
	}
}

// AttachmentInfo is message 0x1210: the manifest a terminal sends when it
// begins uploading evidence for an alarm.
//
//	off  len  field
//	  0    7  terminal id, ASCII
//	  7   16  alarm identifier
//	 23   32  alarm number, platform-assigned
//	 55    1  information type
//	 56    1  attachment count
//	 57    n  repeated: name length, name, size
type AttachmentInfo struct {
	TerminalID  string
	Identifier  AlarmIdentifier
	AlarmNumber string
	InfoType    uint8
	Files       []FileInfo
}

// TotalBytes reports how much the terminal intends to upload, which is what an
// admission decision needs before any of it arrives.
func (a *AttachmentInfo) TotalBytes() uint64 {
	var n uint64
	for _, f := range a.Files {
		n += uint64(f.Size)
	}
	return n
}

const (
	terminalIDLen  = 7
	alarmNumberLen = 32
	attachHeadLen  = terminalIDLen + alarmIdentifierLen + alarmNumberLen + 2
)

// DecodeAttachmentInfo parses a 0x1210 body.
func DecodeAttachmentInfo(b []byte, maxFiles int) (*AttachmentInfo, error) {
	if len(b) < attachHeadLen {
		return nil, fmt.Errorf("%w: %d bytes, want at least %d", ErrTruncated, len(b), attachHeadLen)
	}

	a := &AttachmentInfo{
		TerminalID: strings.TrimRight(string(b[0:terminalIDLen]), "\x00 "),
	}
	id, err := decodeAlarmIdentifier(b[terminalIDLen : terminalIDLen+alarmIdentifierLen])
	if err != nil {
		return nil, err
	}
	a.Identifier = id

	off := terminalIDLen + alarmIdentifierLen
	a.AlarmNumber = strings.TrimRight(string(b[off:off+alarmNumberLen]), "\x00 ")
	off += alarmNumberLen

	a.InfoType = b[off]
	count := int(b[off+1])
	off += 2

	if maxFiles > 0 && count > maxFiles {
		return nil, fmt.Errorf("%w: %d files declared, limit %d", ErrOversize, count, maxFiles)
	}

	// Sized against what the body can hold rather than the declared count: the
	// smallest encoded entry is one length byte plus four size bytes.
	const minEntry = 5
	a.Files = make([]FileInfo, 0, min(count, (len(b)-off)/minEntry+1))

	for range count {
		if off >= len(b) {
			return nil, ErrTruncated
		}
		nameLen := int(b[off])
		off++
		if off+nameLen+4 > len(b) {
			return nil, ErrTruncated
		}
		a.Files = append(a.Files, FileInfo{
			Name: strings.TrimRight(string(b[off:off+nameLen]), "\x00 "),
			Size: binary.BigEndian.Uint32(b[off+nameLen : off+nameLen+4]),
		})
		off += nameLen + 4
	}
	return a, nil
}

// AppendAttachmentInfo encodes a 0x1210 body.
func AppendAttachmentInfo(dst []byte, a *AttachmentInfo) ([]byte, error) {
	if len(a.Files) > 255 {
		return dst, fmt.Errorf("%w: %d files, limit 255", ErrOversize, len(a.Files))
	}

	var head [terminalIDLen]byte
	copy(head[:], a.TerminalID)
	dst = append(dst, head[:]...)
	dst = appendAlarmIdentifier(dst, a.Identifier)

	var number [alarmNumberLen]byte
	copy(number[:], a.AlarmNumber)
	dst = append(dst, number[:]...)

	//nolint:gosec // G115: len(a.Files) bounds-checked against 255 immediately above
	dst = append(dst, a.InfoType, byte(len(a.Files)))
	for _, f := range a.Files {
		if len(f.Name) > 255 {
			return dst, fmt.Errorf("%w: file name of %d bytes", ErrOversize, len(f.Name))
		}
		//nolint:gosec // G115: len(f.Name) bounds-checked against 255 immediately above
		dst = append(dst, byte(len(f.Name)))
		dst = append(dst, f.Name...)
		dst = binary.BigEndian.AppendUint32(dst, f.Size)
	}
	return dst, nil
}

// FileTransfer is message 0x1211 (announcing a file) and 0x1212 (confirming it
// finished). The two share a layout.
//
//	off  len  field
//	  0    1  name length
//	  1    n  name
//	       1  file type
//	       4  size
type FileTransfer struct {
	Info FileInfo
}

// DecodeFileTransfer parses a 0x1211 or 0x1212 body.
func DecodeFileTransfer(b []byte) (*FileTransfer, error) {
	if len(b) < 1 {
		return nil, ErrTruncated
	}
	nameLen := int(b[0])
	if len(b) < 1+nameLen+5 {
		return nil, ErrTruncated
	}
	off := 1 + nameLen
	return &FileTransfer{Info: FileInfo{
		Name: strings.TrimRight(string(b[1:off]), "\x00 "),
		Type: b[off],
		Size: binary.BigEndian.Uint32(b[off+1 : off+5]),
	}}, nil
}

// AppendFileTransfer encodes a 0x1211 or 0x1212 body.
func AppendFileTransfer(dst []byte, f *FileTransfer) ([]byte, error) {
	if len(f.Info.Name) > 255 {
		return dst, fmt.Errorf("%w: file name of %d bytes", ErrOversize, len(f.Info.Name))
	}
	//nolint:gosec // G115: len(f.Info.Name) bounds-checked against 255 immediately above
	dst = append(dst, byte(len(f.Info.Name)))
	dst = append(dst, f.Info.Name...)
	dst = append(dst, f.Info.Type)
	return binary.BigEndian.AppendUint32(dst, f.Info.Size), nil
}

// FilePacketNameLen is the fixed width of the name field in a file-transfer
// packet.
//
// ⚠ Implementations differ on how this field is padded — NUL in some, space in
// others, and at least one pads with 0xFF. Trimming all three is the only safe
// reading until a capture settles it.
const FilePacketNameLen = 50

// FilePacket is one chunk of a file on the attachment channel.
//
//	off  len  field
//	  0    4  frame marker
//	  4   50  file name, padded
//	 54    4  offset of this chunk within the file
//	 58    4  chunk length
//	 62    n  chunk
type FilePacket struct {
	Name   string
	Offset uint32
	Data   []byte
}

// FilePacketHeaderLen is the encoded header width.
const FilePacketHeaderLen = 4 + FilePacketNameLen + 4 + 4

// DecodeFilePacket parses one chunk from the front of b and reports how many
// bytes it consumed.
func DecodeFilePacket(b []byte, maxChunk int) (*FilePacket, int, error) {
	if len(b) < FilePacketHeaderLen {
		return nil, 0, ErrTruncated
	}
	if b[0] != FileMarker[0] || b[1] != FileMarker[1] || b[2] != FileMarker[2] || b[3] != FileMarker[3] {
		return nil, 0, ErrBadMarker
	}

	name := trimNamePadding(b[4 : 4+FilePacketNameLen])
	offset := binary.BigEndian.Uint32(b[54:58])
	length := int(binary.BigEndian.Uint32(b[58:62]))

	if maxChunk > 0 && length > maxChunk {
		return nil, 0, fmt.Errorf("%w: chunk of %d bytes, limit %d", ErrOversize, length, maxChunk)
	}
	if len(b) < FilePacketHeaderLen+length {
		return nil, 0, ErrTruncated
	}

	data := make([]byte, length)
	copy(data, b[FilePacketHeaderLen:FilePacketHeaderLen+length])
	return &FilePacket{Name: name, Offset: offset, Data: data}, FilePacketHeaderLen + length, nil
}

// AppendFilePacket encodes one chunk.
func AppendFilePacket(dst []byte, p *FilePacket) ([]byte, error) {
	if len(p.Name) > FilePacketNameLen {
		return dst, fmt.Errorf("%w: file name of %d bytes, limit %d",
			ErrOversize, len(p.Name), FilePacketNameLen)
	}
	dst = append(dst, FileMarker[:]...)

	var name [FilePacketNameLen]byte
	copy(name[:], p.Name)
	dst = append(dst, name[:]...)

	dst = binary.BigEndian.AppendUint32(dst, p.Offset)
	//nolint:gosec // G115: a slice length cannot exceed uint32 on any supported platform
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(p.Data)))
	return append(dst, p.Data...), nil
}

// trimNamePadding strips the padding from a fixed-width name field.
//
// This works byte by byte rather than through strings.TrimRight because 0xFF is
// not valid UTF-8: a rune-based trim would never match it, leaving the padding
// of at least one vendor's firmware embedded in every filename.
func trimNamePadding(b []byte) string {
	end := len(b)
	for end > 0 {
		switch b[end-1] {
		case 0x00, ' ', 0xff:
			end--
		default:
			return string(b[:end])
		}
	}
	return ""
}
