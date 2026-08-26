package jt808

// Terminal control commands carried by [TerminalControl].
const (
	ControlUpgrade      uint8 = 1
	ControlQueryUpgrade uint8 = 2
	ControlShutdown     uint8 = 3
	ControlReset        uint8 = 4
	ControlFactoryReset uint8 = 5
	ControlCloseData    uint8 = 6
	ControlCloseAll     uint8 = 7
)

// TerminalControl is message 0x8105, platform to terminal.
//
//	off  len  field
//	  0    1  command (see Control* constants)
//	  1    n  command arguments, GBK, semicolon-separated
//
// Several of these are destructive and unacknowledged in any useful sense: a
// terminal that reboots cannot report that it rebooted. Dispatch treats them as
// at-most-once and never retries them automatically.
type TerminalControl struct {
	// Command is the action, one of the Control* constants.
	Command uint8
	// Args carries command-specific arguments, semicolon-separated.
	Args string
}

// MsgID implements [Body].
func (*TerminalControl) MsgID() MsgID { return MsgTerminalControl }

// Destructive reports whether this command loses state or interrupts service,
// and so must never be retried automatically.
func (b *TerminalControl) Destructive() bool {
	switch b.Command {
	case ControlShutdown, ControlReset, ControlFactoryReset, ControlCloseAll:
		return true
	default:
		return false
	}
}

// DecodeBody implements [Body].
func (b *TerminalControl) DecodeBody(c *Cursor, _ Options) error {
	b.Command = c.U8()
	if c.Err() == nil && c.Remaining() > 0 {
		b.Args = c.GBK(c.Remaining())
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *TerminalControl) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU8(dst, b.Command)
	if b.Args == "" {
		return dst, nil
	}
	return AppendGBK(dst, b.Args)
}
