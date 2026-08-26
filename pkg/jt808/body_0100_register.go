package jt808

// Field widths for 0x0100, which differ between revisions. A decoder that used
// the 2013 widths on a 2019 frame would read the plate colour out of the middle
// of the model string, so the revision must be resolved before decoding.
const (
	regManufacturerLen2013 = 5
	regManufacturerLen2019 = 11
	regModelLen2013        = 20
	regModelLen2019        = 30
	regTerminalIDLen2013   = 7
	regTerminalIDLen2019   = 30
)

// TerminalRegister is message 0x0100, terminal to platform.
//
//	off  len  field
//	  0    2  province id
//	  2    2  city id
//	  4    5/11  manufacturer id (2013/2019)
//	       20/30 terminal model
//	        7/30 terminal id
//	       1  plate colour (0 = unlicensed)
//	       n  plate number, GBK
type TerminalRegister struct {
	// ProvinceID and CityID are Chinese administrative division codes. Devices
	// deployed outside China commonly leave these at zero or at the factory
	// default, so they carry no meaning for this fleet.
	ProvinceID uint16
	CityID     uint16
	// Manufacturer identifies the ODM and selects the vendor quirk profile.
	Manufacturer string
	// Model is the terminal model string.
	Model string
	// TerminalID is the vendor's own serial for the unit.
	TerminalID string
	// PlateColour is zero when the vehicle is unlicensed, in which case the
	// terminal identifier is the only identity available.
	PlateColour uint8
	// Plate is the registration number.
	Plate string
}

// MsgID implements [Body].
func (*TerminalRegister) MsgID() MsgID { return MsgTerminalRegister }

func regWidths(v Version) (manufacturer, model, terminal int) {
	if v == Version2019 {
		return regManufacturerLen2019, regModelLen2019, regTerminalIDLen2019
	}
	return regManufacturerLen2013, regModelLen2013, regTerminalIDLen2013
}

// DecodeBody implements [Body].
func (b *TerminalRegister) DecodeBody(c *Cursor, opts Options) error {
	mfr, model, term := regWidths(opts.Version)
	b.ProvinceID = c.U16()
	b.CityID = c.U16()
	b.Manufacturer = c.GBK(mfr)
	b.Model = c.GBK(model)
	b.TerminalID = c.GBK(term)
	b.PlateColour = c.U8()
	b.Plate = c.GBK(c.Remaining())
	return c.Err()
}

// AppendBody implements [Body].
func (b *TerminalRegister) AppendBody(dst []byte, opts Options) ([]byte, error) {
	mfr, model, term := regWidths(opts.Version)
	dst = AppendU16(dst, b.ProvinceID)
	dst = AppendU16(dst, b.CityID)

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
	dst = AppendU8(dst, b.PlateColour)
	return AppendGBK(dst, b.Plate)
}
