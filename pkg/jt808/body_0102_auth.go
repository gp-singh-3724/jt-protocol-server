package jt808

// Fixed field widths added by the 2019 revision to 0x0102.
const (
	authIMEILen    = 15
	authVersionLen = 20
)

// TerminalAuth is message 0x0102, terminal to platform.
//
// The revisions differ in shape, not just in width: 2013 carries a bare
// authentication code filling the body, while 2019 length-prefixes it and adds
// the IMEI and firmware version.
//
//	2019 off  len  field
//	       0    1  auth code length
//	       1    n  auth code
//	     1+n   15  IMEI, ASCII
//	    16+n   20  software version, ASCII
type TerminalAuth struct {
	// AuthCode is the value issued at registration.
	AuthCode string
	// IMEI is present only in the 2019 revision. It is the identity the
	// requirement documents designate as canonical.
	IMEI string
	// SoftwareVersion is present only in the 2019 revision. It selects the
	// firmware-specific quirk profile and is what makes a fleet-wide OTA
	// rollout visible in metrics.
	SoftwareVersion string
}

// MsgID implements [Body].
func (*TerminalAuth) MsgID() MsgID { return MsgTerminalAuth }

// DecodeBody implements [Body].
func (b *TerminalAuth) DecodeBody(c *Cursor, opts Options) error {
	if opts.Version != Version2019 {
		b.AuthCode = c.GBK(c.Remaining())
		return c.Err()
	}
	n := int(c.U8())
	b.AuthCode = c.GBK(n)
	b.IMEI = c.GBK(authIMEILen)
	b.SoftwareVersion = c.GBK(authVersionLen)
	return c.Err()
}

// AppendBody implements [Body].
func (b *TerminalAuth) AppendBody(dst []byte, opts Options) ([]byte, error) {
	if opts.Version != Version2019 {
		return AppendGBK(dst, b.AuthCode)
	}
	code, err := AppendGBK(nil, b.AuthCode)
	if err != nil {
		return dst, err
	}
	if len(code) > 255 {
		return dst, &FieldError{Field: "authCode", Value: len(code), Reason: "exceeds the 255-byte length prefix"}
	}
	//nolint:gosec // G115: len(code) bounds-checked against 255 immediately above
	dst = AppendU8(dst, byte(len(code)))
	dst = append(dst, code...)
	if dst, err = AppendGBKPadded(dst, b.IMEI, authIMEILen); err != nil {
		return dst, err
	}
	return AppendGBKPadded(dst, b.SoftwareVersion, authVersionLen)
}
