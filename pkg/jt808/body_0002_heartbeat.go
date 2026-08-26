package jt808

// Heartbeat is message 0x0002, terminal to platform. It has no body; its
// arrival is the entire signal.
//
// At the fleet's configured interval this is roughly a quarter of all inbound
// messages, so its decode path stays allocation-free.
type Heartbeat struct{}

// MsgID implements [Body].
func (*Heartbeat) MsgID() MsgID { return MsgHeartbeat }

// DecodeBody implements [Body].
func (*Heartbeat) DecodeBody(c *Cursor, _ Options) error {
	if c.Remaining() != 0 {
		c.Failf("heartbeat", c.Remaining(), "expected an empty body")
	}
	return c.Err()
}

// AppendBody implements [Body].
func (*Heartbeat) AppendBody(dst []byte, _ Options) ([]byte, error) { return dst, nil }
