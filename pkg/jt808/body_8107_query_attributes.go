package jt808

// Field widths for 0x0107, which differ between revisions exactly as 0x0100's
// do. Reading a 2019 frame with the 2013 widths puts the ICCID 30 bytes early
// and yields a plausible-looking string of digits.
const (
	attrManufacturerLen2013 = 5
	attrManufacturerLen2019 = 11
	attrModelLen2013        = 20
	attrModelLen2019        = 30
	attrTerminalIDLen2013   = 7
	attrTerminalIDLen2019   = 30
	attrICCIDLen            = 10
)

// GNSS and communication module attribute bits reported in [QueryAttributesResp].
const (
	GNSSGPS     uint8 = 1 << 0
	GNSSBeidou  uint8 = 1 << 1
	GNSSGlonass uint8 = 1 << 2
	GNSSGalileo uint8 = 1 << 3

	// Every bit is written out. A const block with no iota repeats the previous
	// expression for any line that omits one, which silently aliased TD-SCDMA
	// onto CDMA and CDMA2000 onto WCDMA and left bits 2 and 4 unnameable.
	CommGPRS     uint8 = 1 << 0
	CommCDMA     uint8 = 1 << 1
	CommTDSCDMA  uint8 = 1 << 2
	CommWCDMA    uint8 = 1 << 3
	CommCDMA2000 uint8 = 1 << 4
	CommTDLTE    uint8 = 1 << 5
	CommOther    uint8 = 1 << 7
)

// QueryAttributes is message 0x8107, platform to terminal. The body is empty.
type QueryAttributes struct{}

// MsgID implements [Body].
func (*QueryAttributes) MsgID() MsgID { return MsgQueryAttributes }

// DecodeBody implements [Body].
func (*QueryAttributes) DecodeBody(*Cursor, Options) error { return nil }

// AppendBody implements [Body].
func (*QueryAttributes) AppendBody(dst []byte, _ Options) ([]byte, error) { return dst, nil }

// QueryAttributesResp is message 0x0107, terminal to platform.
//
//	off  len  field
//	  0    2  terminal type bitfield
//	  2  5/11 manufacturer id (2013/2019)
//	      20/30 terminal model
//	       7/30 terminal id
//	      10  SIM ICCID, BCD
//	       1  hardware version length
//	       n  hardware version, GBK
//	       1  firmware version length
//	       n  firmware version, GBK
//	       1  GNSS module attributes (see GNSS* constants)
//	       1  communication module attributes (see Comm* constants)
//
// This is the message behind two requirement lines: "must report ICCID/MSISDN
// via platform query" and the firmware version an OTA rollout is targeted from.
// The MSISDN is not here — the standard has no field for it, and the number is
// held in provisioning rather than asked of the device.
type QueryAttributesResp struct {
	// Type is the terminal type bitfield. Vendors populate it inconsistently.
	Type uint16
	// Manufacturer selects the vendor quirk profile.
	Manufacturer string
	// Model is the terminal model string.
	Model string
	// TerminalID is the vendor's own serial for the unit.
	TerminalID string
	// ICCID identifies the SIM. It is personal data under the DPDP Act and is
	// never logged above debug level.
	ICCID string
	// HardwareVersion and FirmwareVersion are what an upgrade decision is made
	// from.
	HardwareVersion string
	FirmwareVersion string
	// GNSS and Comm are capability bitfields.
	GNSS uint8
	Comm uint8
}

// MsgID implements [Body].
func (*QueryAttributesResp) MsgID() MsgID { return MsgQueryAttributesResp }

func attrWidths(v Version) (manufacturer, model, terminal int) {
	if v == Version2019 {
		return attrManufacturerLen2019, attrModelLen2019, attrTerminalIDLen2019
	}
	return attrManufacturerLen2013, attrModelLen2013, attrTerminalIDLen2013
}

// DecodeBody implements [Body].
func (b *QueryAttributesResp) DecodeBody(c *Cursor, opts Options) error {
	mfr, model, term := attrWidths(opts.Version)
	b.Type = c.U16()
	b.Manufacturer = c.GBK(mfr)
	b.Model = c.GBK(model)
	b.TerminalID = c.GBK(term)
	b.ICCID = c.BCD(attrICCIDLen)
	b.HardwareVersion = c.GBK(int(c.U8()))
	b.FirmwareVersion = c.GBK(int(c.U8()))
	b.GNSS = c.U8()
	b.Comm = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *QueryAttributesResp) AppendBody(dst []byte, opts Options) ([]byte, error) {
	mfr, model, term := attrWidths(opts.Version)
	dst = AppendU16(dst, b.Type)

	var err error
	if dst, err = AppendGBKPadded(dst, b.Manufacturer, mfr); err != nil {
		return dst, err
	}
	if dst, err = AppendGBKPadded(dst, b.Model, model); err != nil {
		return dst, err
	}
	if dst, err = AppendGBKPadded(dst, b.TerminalID, term); err != nil {
		return dst, err
	}
	if dst, err = AppendBCD(dst, b.ICCID, attrICCIDLen); err != nil {
		return dst, err
	}
	if dst, err = appendLenPrefixedGBK(dst, b.HardwareVersion); err != nil {
		return dst, err
	}
	if dst, err = appendLenPrefixedGBK(dst, b.FirmwareVersion); err != nil {
		return dst, err
	}
	dst = AppendU8(dst, b.GNSS)
	return AppendU8(dst, b.Comm), nil
}
