package jt808

// TrackingControl is message 0x8202, platform to terminal: temporary
// position-tracking at a tighter interval than the standing configuration.
//
//	off  len  field
//	  0    2  reporting interval, seconds; zero cancels tracking
//	  2    4  duration, seconds
//
// This is a live-cost lever: at fleet scale, dropping the interval to one
// second multiplies the ingest rate for every device it is applied to. Callers
// should treat it as rate-limited and quota'd rather than freely available.
type TrackingControl struct {
	// IntervalSec is the temporary reporting interval. Zero cancels tracking,
	// in which case Duration is ignored.
	IntervalSec uint16
	// DurationSec is how long the tighter interval remains in effect.
	DurationSec uint32
}

// MsgID implements [Body].
func (*TrackingControl) MsgID() MsgID { return MsgTrackingControl }

// Cancels reports whether this message ends tracking rather than starting it.
func (b *TrackingControl) Cancels() bool { return b.IntervalSec == 0 }

// DecodeBody implements [Body].
func (b *TrackingControl) DecodeBody(c *Cursor, _ Options) error {
	b.IntervalSec = c.U16()
	if b.IntervalSec != 0 {
		b.DurationSec = c.U32()
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *TrackingControl) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU16(dst, b.IntervalSec)
	if b.IntervalSec == 0 {
		return dst, nil
	}
	return AppendU32(dst, b.DurationSec), nil
}
