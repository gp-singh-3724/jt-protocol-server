package jt808

import "time"

// Section attribute bits carried by each [RoutePoint].
//
// Note that the travel-time and speed rules are per section, not per route:
// a route through a town and out onto a highway has different limits on
// different legs, and the standard models that here rather than at the route
// level.
const (
	SectionByTravelTime uint8 = 1 << 0
	SectionSpeedLimit   uint8 = 1 << 1
	SectionSouthLat     uint8 = 1 << 2
	SectionWestLon      uint8 = 1 << 3
)

// Route attribute bits. Unlike an area, a route carries no speed bit of its
// own — see the section attributes above.
const (
	RouteByTime             uint16 = 1 << 0
	RouteAlarmDriverEnter   uint16 = 1 << 2
	RouteAlarmPlatformEnter uint16 = 1 << 3
	RouteAlarmDriverExit    uint16 = 1 << 4
	RouteAlarmPlatformExit  uint16 = 1 << 5
)

// RoutePoint is one inflection point of a route.
//
//	off  len  field
//	  0    4  point identifier
//	  4    4  section identifier
//	  8    4  latitude, degrees × 10⁶, unsigned
//	 12    4  longitude
//	 16    1  section width in metres
//	 17    1  section attribute bitfield
//	 18    4  travel time thresholds, when SectionByTravelTime is set
//	 ..     3  speed limit and duration, when SectionSpeedLimit is set
//	 ..     2  night maximum speed, when SectionSpeedLimit is set (2019)
type RoutePoint struct {
	ID        uint32
	SectionID uint32
	LatRaw    uint32
	LonRaw    uint32
	// WidthM is how far either side of the line still counts as on-route.
	WidthM uint8
	// Attr is the section attribute bitfield. See the Section* constants.
	Attr uint8
	// MaxTravelSec and MinTravelSec apply when SectionByTravelTime is set.
	// Both thresholds raise an alarm: too slow suggests a diversion, too fast
	// suggests the route was not driven.
	MaxTravelSec uint16
	MinTravelSec uint16
	// MaxSpeed, OverspeedSec and NightMaxSpeed apply when SectionSpeedLimit is
	// set. NightMaxSpeed is a 2019 addition.
	MaxSpeed      uint16
	OverspeedSec  uint8
	NightMaxSpeed uint16
}

// SetRoute is message 0x8606, platform to terminal.
//
//	off  len  field
//	  0    4  route identifier
//	  4    2  route attribute bitfield
//	  6   12  window start and end, BCD, when RouteByTime is set
//	 ..    2  inflection point count
//	 ..    n  points
//	 ..    n  name length and name, GBK (2019)
type SetRoute struct {
	ID uint32
	// Attr is the route attribute bitfield. See the Route* constants.
	Attr uint16
	// From and To bound when the route is enforced, when RouteByTime is set.
	From time.Time
	To   time.Time
	// Points are the inflection points, in order. Two consecutive points
	// define a section, so a route needs at least two to mean anything.
	Points []RoutePoint
	// Name is a 2019 addition.
	Name string
}

// MsgID implements [Body].
func (*SetRoute) MsgID() MsgID { return MsgSetRoute }

// DecodeBody implements [Body].
func (b *SetRoute) DecodeBody(c *Cursor, opts Options) error {
	b.ID = c.U32()
	b.Attr = c.U16()
	if b.Attr&RouteByTime != 0 {
		var err error
		if b.From, err = readBCDTime(c); err != nil {
			return err
		}
		if b.To, err = readBCDTime(c); err != nil {
			return err
		}
	}

	n := int(c.U16())
	if c.Err() != nil {
		return c.Err()
	}
	b.Points = make([]RoutePoint, 0, min(n, c.Remaining()/18))
	for i := range n {
		var p RoutePoint
		p.ID = c.U32()
		p.SectionID = c.U32()
		p.LatRaw = c.U32()
		p.LonRaw = c.U32()
		p.WidthM = c.U8()
		p.Attr = c.U8()
		if p.Attr&SectionByTravelTime != 0 {
			p.MaxTravelSec = c.U16()
			p.MinTravelSec = c.U16()
		}
		if p.Attr&SectionSpeedLimit != 0 {
			p.MaxSpeed = c.U16()
			p.OverspeedSec = c.U8()
			// Strict for every point but the last: what follows is another
			// point, and assuming the night-speed field absent would consume
			// its identifier instead.
			if opts.Version == Version2019 && c.Err() == nil && (i < n-1 || c.Remaining() >= 2) {
				p.NightMaxSpeed = c.U16()
			}
		}
		if c.Err() != nil {
			return c.Err()
		}
		b.Points = append(b.Points, p)
	}

	// The 2019 name trailer, taken only when bytes remain — see [AreaRule] for
	// why this is decoded defensively rather than strictly.
	r := AreaRule{}
	if err := r.decodeName(c, opts, true); err != nil {
		return err
	}
	b.Name = r.Name
	return c.Err()
}

// AppendBody implements [Body].
func (b *SetRoute) AppendBody(dst []byte, opts Options) ([]byte, error) {
	if len(b.Points) > 0xFFFF {
		return dst, &FieldError{Field: "route point count", Value: len(b.Points), Reason: "exceeds 65535"}
	}
	dst = AppendU16(AppendU32(dst, b.ID), b.Attr)
	if b.Attr&RouteByTime != 0 {
		dst = AppendBCDTime(dst, b.From)
		dst = AppendBCDTime(dst, b.To)
	}
	//nolint:gosec // G115: bounds-checked immediately above
	dst = AppendU16(dst, uint16(len(b.Points)))
	for i := range b.Points {
		p := &b.Points[i]
		dst = AppendU32(AppendU32(dst, p.ID), p.SectionID)
		dst = AppendU32(AppendU32(dst, p.LatRaw), p.LonRaw)
		dst = AppendU8(AppendU8(dst, p.WidthM), p.Attr)
		if p.Attr&SectionByTravelTime != 0 {
			dst = AppendU16(AppendU16(dst, p.MaxTravelSec), p.MinTravelSec)
		}
		if p.Attr&SectionSpeedLimit != 0 {
			dst = AppendU8(AppendU16(dst, p.MaxSpeed), p.OverspeedSec)
			if opts.Version == Version2019 {
				dst = AppendU16(dst, p.NightMaxSpeed)
			}
		}
	}
	return (&AreaRule{Name: b.Name}).appendName(dst, opts)
}
