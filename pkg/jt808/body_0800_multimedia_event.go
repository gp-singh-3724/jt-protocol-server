package jt808

// Multimedia kinds carried by [MultimediaEvent] and [MultimediaUpload].
const (
	MediaKindImage uint8 = 0
	MediaKindAudio uint8 = 1
	MediaKindVideo uint8 = 2
)

// Multimedia event codes describing why a capture happened.
const (
	MediaEventPlatformCommand uint8 = 0
	MediaEventTimed           uint8 = 1
	MediaEventRobbery         uint8 = 2
	MediaEventCollision       uint8 = 3
	MediaEventDoorOpen        uint8 = 4
	MediaEventDoorClose       uint8 = 5
)

// MultimediaEvent is message 0x0800, terminal to platform: notice that a
// capture exists, sent before the data itself.
//
//	off  len  field
//	  0    4  multimedia id
//	  4    1  kind (see MediaKind* constants)
//	  5    1  format (0 = JPEG, 1 = TIF, 2 = MP3, 3 = WAV, 4 = WMV)
//	  6    1  event code (see MediaEvent* constants)
//	  7    1  channel id
type MultimediaEvent struct {
	// MediaID identifies the capture and correlates this notice with the
	// 0x0801 upload that follows.
	MediaID uint32
	// Kind is image, audio, or video.
	Kind uint8
	// Format is the container or codec.
	Format uint8
	// Event is why the capture happened.
	Event uint8
	// Channel is the logical camera channel.
	Channel uint8
}

// MsgID implements [Body].
func (*MultimediaEvent) MsgID() MsgID { return MsgMultimediaEvent }

// DecodeBody implements [Body].
func (b *MultimediaEvent) DecodeBody(c *Cursor, _ Options) error {
	b.MediaID = c.U32()
	b.Kind = c.U8()
	b.Format = c.U8()
	b.Event = c.U8()
	b.Channel = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *MultimediaEvent) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU32(dst, b.MediaID)
	return append(dst, b.Kind, b.Format, b.Event, b.Channel), nil
}
