package jt808

import "time"

// Driver card states reported by [DriverIdentity].
const (
	DriverCardInserted uint8 = 1
	DriverCardRemoved  uint8 = 2
)

// IC card read outcomes.
const (
	CardReadOK       uint8 = 0
	CardReadFailed   uint8 = 1
	CardAuthFailed   uint8 = 2
	CardLocked       uint8 = 3
	CardRemoved      uint8 = 4
	CardSAMAuthFaile uint8 = 5
)

// Fixed field widths in 0x0702. The driver identity number is a 2019 addition.
const (
	driverCertLen      = 20
	driverIDNumberLen  = 20
	driverValidBCDLen  = 4
	driverAuthorityMax = 255
)

// QueryDriverIdentity is message 0x8702, platform to terminal. The body is
// empty; the terminal answers with 0x0702.
type QueryDriverIdentity struct{}

// MsgID implements [Body].
func (*QueryDriverIdentity) MsgID() MsgID { return MsgQueryDriverIdentity }

// DecodeBody implements [Body].
func (*QueryDriverIdentity) DecodeBody(*Cursor, Options) error { return nil }

// AppendBody implements [Body].
func (*QueryDriverIdentity) AppendBody(dst []byte, _ Options) ([]byte, error) { return dst, nil }

// DriverIdentity is message 0x0702, terminal to platform.
//
//	off  len  field
//	  0    1  state (see DriverCard* constants)
//	  1    6  time of the event, BCD
//	  7    1  card read result, present only when the card was inserted
//	  8    1  driver name length, present only when the read succeeded
//	  ..   n  driver name, GBK
//	  ..  20  qualification certificate code
//	  ..   1  issuing authority name length
//	  ..   n  issuing authority name, GBK
//	  ..   4  certificate expiry, BCD YYYYMMDD
//	  ..  20  driver identity number (2019)
//
// The cabin variant is sold on driver monitoring and accountability, and a
// fatigue alarm attached to a vehicle rather than to a person is most of the
// way to useless. This is the message that attaches it.
//
// Everything below the state and the timestamp is conditional. A card removal
// carries neither a result nor a name, and a failed read carries a result and
// nothing else — reading unconditionally would produce a driver named from
// whatever followed.
//
// Every field here is personal data under the DPDP Act: a name, a licence
// number and an identity number. None of it is logged above debug level, and
// it must not become a metric label.
type DriverIdentity struct {
	// State says whether the card went in or came out.
	State uint8
	// At is when it happened, normalised to UTC.
	At time.Time
	// Result is the card read outcome, meaningful only when State is
	// DriverCardInserted.
	Result uint8
	// Name is the driver's name.
	Name string
	// CertificateCode is the qualification certificate number.
	CertificateCode string
	// Authority is the issuing authority.
	Authority string
	// ExpiresOn is the certificate expiry. Only the date is meaningful.
	ExpiresOn time.Time
	// IDNumber is the driver's identity number, a 2019 addition. Terminals
	// speaking 2013 leave it empty.
	IDNumber string
}

// MsgID implements [Body].
func (*DriverIdentity) MsgID() MsgID { return MsgDriverIdentity }

// DecodeBody implements [Body].
func (b *DriverIdentity) DecodeBody(c *Cursor, opts Options) error {
	b.State = c.U8()
	var err error
	if b.At, err = readBCDTime(c); err != nil {
		return err
	}
	if b.State != DriverCardInserted {
		return c.Err()
	}

	b.Result = c.U8()
	if c.Err() != nil || b.Result != CardReadOK {
		return c.Err()
	}

	b.Name = c.GBK(int(c.U8()))
	b.CertificateCode = c.GBK(driverCertLen)
	b.Authority = c.GBK(int(c.U8()))

	expiry := c.BCD(driverValidBCDLen)
	if c.Err() != nil {
		return c.Err()
	}
	if b.ExpiresOn, err = decodeCertExpiry(expiry); err != nil {
		return err
	}

	// The identity number is a 2019 addition. A 2013 terminal stops here, and
	// so does a 2019 one that leaves the field out.
	if opts.Version == Version2019 && c.Remaining() >= driverIDNumberLen {
		b.IDNumber = c.GBK(driverIDNumberLen)
	}
	return c.Err()
}

// decodeCertExpiry reads a BCD YYYYMMDD date. Unlike the BCD[6] timestamps
// elsewhere in this protocol it carries a four-digit year and no time, so it
// does not go through [DecodeBCDTime].
func decodeCertExpiry(digits string) (time.Time, error) {
	if digits == "00000000" || digits == "" {
		return time.Time{}, nil
	}
	if len(digits) != 8 {
		return time.Time{}, &FieldError{Field: "certificate expiry", Value: digits, Reason: "expected 8 BCD digits"}
	}
	t, err := time.Parse("20060102", digits)
	if err != nil {
		return time.Time{}, &FieldError{Field: "certificate expiry", Value: digits, Reason: "not a valid date"}
	}
	return t, nil
}

// AppendBody implements [Body].
func (b *DriverIdentity) AppendBody(dst []byte, opts Options) ([]byte, error) {
	dst = AppendBCDTime(AppendU8(dst, b.State), b.At)
	if b.State != DriverCardInserted {
		return dst, nil
	}

	dst = AppendU8(dst, b.Result)
	if b.Result != CardReadOK {
		return dst, nil
	}

	var err error
	if dst, err = appendLenPrefixedGBK(dst, b.Name); err != nil {
		return dst, err
	}
	if dst, err = AppendGBKPadded(dst, b.CertificateCode, driverCertLen); err != nil {
		return dst, err
	}
	if dst, err = appendLenPrefixedGBK(dst, b.Authority); err != nil {
		return dst, err
	}
	dst = appendCertExpiry(dst, b.ExpiresOn)

	if opts.Version == Version2019 {
		if dst, err = AppendGBKPadded(dst, b.IDNumber, driverIDNumberLen); err != nil {
			return dst, err
		}
	}
	return dst, nil
}

func appendCertExpiry(dst []byte, t time.Time) []byte {
	if t.IsZero() {
		return append(dst, 0, 0, 0, 0)
	}
	out, err := AppendBCD(dst, t.Format("20060102"), driverValidBCDLen)
	if err != nil {
		// Format produces exactly eight digits, so this cannot fail. Falling
		// back to zeros rather than panicking keeps the encoder total.
		return append(dst, 0, 0, 0, 0)
	}
	return out
}
