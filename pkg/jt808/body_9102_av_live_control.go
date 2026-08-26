package jt808

// Live stream control actions carried by [AVLiveControl].
const (
	// LiveClose stops the stream.
	LiveClose uint8 = 0
	// LiveSwitchStream changes between main and sub stream mid-session, which
	// is how a viewer opening one camera full-screen gets the better picture
	// without every tile in a grid paying for it.
	LiveSwitchStream uint8 = 1
	// LivePause suspends the stream.
	LivePause uint8 = 2
	// LiveResume restarts a paused stream.
	LiveResume uint8 = 3
	// LiveCloseTalk ends an intercom session.
	LiveCloseTalk uint8 = 4
)

// What to close, carried by [AVLiveControl].
const (
	CloseAudioVideo uint8 = 0
	CloseAudioOnly  uint8 = 1
	CloseVideoOnly  uint8 = 2
)

// AVLiveControl is message 0x9102, platform to terminal.
//
//	off  len  field
//	  0    1  logical channel
//	  1    1  control action (see Live* constants)
//	  2    1  what to close (see Close* constants)
//	  3    1  stream type to switch to
type AVLiveControl struct {
	Channel    uint8
	Control    uint8
	CloseWhat  uint8
	StreamType uint8
}

// MsgID implements [Body].
func (*AVLiveControl) MsgID() MsgID { return MsgAVLiveControl }

// DecodeBody implements [Body].
func (b *AVLiveControl) DecodeBody(c *Cursor, _ Options) error {
	b.Channel = c.U8()
	b.Control = c.U8()
	b.CloseWhat = c.U8()
	b.StreamType = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *AVLiveControl) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return append(dst, b.Channel, b.Control, b.CloseWhat, b.StreamType), nil
}
