package jt808

// Recording commands for [RecordStart].
const (
	RecordStop  uint8 = 0
	RecordBegin uint8 = 1
)

// Disposition of a recording made by [RecordStart].
const (
	RecordUploadLive uint8 = 0
	RecordSaveToCard uint8 = 1
)

// Audio sample rates for [RecordStart].
const (
	SampleRate8k  uint8 = 0
	SampleRate11k uint8 = 1
	SampleRate23k uint8 = 2
	SampleRate32k uint8 = 3
)

// RecordStart is message 0x8804, platform to terminal.
//
//	off  len  field
//	  0    1  command (see Record* constants)
//	  1    2  duration in seconds, 0 to record until stopped
//	  3    1  disposition (see RecordUploadLive, RecordSaveToCard)
//	  4    1  sample rate (see SampleRate* constants)
//
// Audio, not video: every variant specifies a microphone and G.711a, and this
// is how the platform captures from it. A duration of zero with
// RecordUploadLive is an open-ended stream and should be given a duration
// unless something is watching it.
type RecordStart struct {
	// Command starts or stops recording.
	Command uint8
	// DurationSec bounds the recording. Zero means until stopped.
	DurationSec uint16
	// Disposition selects live upload or storage on the card.
	Disposition uint8
	// SampleRate selects the audio rate.
	SampleRate uint8
}

// MsgID implements [Body].
func (*RecordStart) MsgID() MsgID { return MsgRecordStart }

// DecodeBody implements [Body].
func (b *RecordStart) DecodeBody(c *Cursor, _ Options) error {
	b.Command = c.U8()
	b.DurationSec = c.U16()
	b.Disposition = c.U8()
	b.SampleRate = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *RecordStart) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU16(AppendU8(dst, b.Command), b.DurationSec)
	return AppendU8(AppendU8(dst, b.Disposition), b.SampleRate), nil
}
