package jt808

// TerminalLogout is message 0x0003, terminal to platform: an orderly
// deregistration. It has no body.
//
// Most disconnections are not preceded by this — devices lose signal, are
// powered down, or crash — so offline detection cannot depend on it.
type TerminalLogout struct{}

// MsgID implements [Body].
func (*TerminalLogout) MsgID() MsgID { return MsgTerminalLogout }

// DecodeBody implements [Body].
func (*TerminalLogout) DecodeBody(c *Cursor, _ Options) error {
	if c.Remaining() != 0 {
		c.Failf("logout", c.Remaining(), "expected an empty body")
	}
	return c.Err()
}

// AppendBody implements [Body].
func (*TerminalLogout) AppendBody(dst []byte, _ Options) ([]byte, error) { return dst, nil }
