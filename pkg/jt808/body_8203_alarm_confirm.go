package jt808

// Manual alarm bits that [AlarmConfirm] can clear. These mirror the alarm
// bitfield in [LocationReport]; only the manually-raised ones are confirmable,
// because the rest clear themselves when the condition ends.
// These mirror the alarm bitfield in [LocationReport], and only the manually
// raised alarms are confirmable — the rest clear themselves when the condition
// ends. Bit 20 is the area-crossing alarm, not a storage fault: 0x8203 has no
// storage bit, and naming it one would have the platform clear an unseen
// geofence breach while the fault it meant to acknowledge kept re-raising.
const (
	ConfirmEmergency       uint32 = 1 << 0
	ConfirmDangerWarning   uint32 = 1 << 3
	ConfirmAreaCrossing    uint32 = 1 << 20
	ConfirmRouteCrossing   uint32 = 1 << 21
	ConfirmRouteTimeAbnorm uint32 = 1 << 22
	ConfirmIllegalIgnition uint32 = 1 << 27
	ConfirmIllegalMovement uint32 = 1 << 28
)

// AlarmConfirm is message 0x8203, platform to terminal.
//
//	off  len  field
//	  0    2  serial of the alarm message being confirmed, 0 for all of the type
//	  2    4  alarm type bitfield (see Confirm* constants)
//
// This is how an SOS press is cleared. Both variants that carry an SOS input
// latch the alarm bit until the platform confirms it, so without this message
// one press leaves the vehicle in alarm indefinitely and every later position
// report carries the bit.
type AlarmConfirm struct {
	// AckSerial identifies the alarm message. Zero confirms every outstanding
	// alarm of the given types.
	AckSerial uint16
	// Types is the bitfield of alarms to confirm.
	Types uint32
}

// MsgID implements [Body].
func (*AlarmConfirm) MsgID() MsgID { return MsgAlarmConfirm }

// DecodeBody implements [Body].
func (b *AlarmConfirm) DecodeBody(c *Cursor, _ Options) error {
	b.AckSerial = c.U16()
	b.Types = c.U32()
	return c.Err()
}

// AppendBody implements [Body].
func (b *AlarmConfirm) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return AppendU32(AppendU16(dst, b.AckSerial), b.Types), nil
}

// LinkDetection is message 0x8204, platform to terminal. The body is empty.
//
// A 2019 addition, and the only way the platform can test a connection it
// believes is live. A TCP socket that has lost its path stays open and writable
// for a long time; the terminal's general response is the proof that something
// is at the other end.
type LinkDetection struct{}

// MsgID implements [Body].
func (*LinkDetection) MsgID() MsgID { return MsgLinkDetection }

// DecodeBody implements [Body].
func (*LinkDetection) DecodeBody(*Cursor, Options) error { return nil }

// AppendBody implements [Body].
func (*LinkDetection) AppendBody(dst []byte, _ Options) ([]byte, error) { return dst, nil }
