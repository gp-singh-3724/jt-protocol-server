package jt808

import "time"

// Area attribute bits, shared by circular, rectangular and polygon areas.
//
// Bits 6 and 7 are the same hemisphere trap as the position status bitfield:
// the coordinates in an area definition are unsigned, and the sign lives here.
// Setting an area in the southern or western hemisphere without setting these
// puts the geofence on the wrong side of the equator with no error anywhere.
const (
	AreaByTime             uint16 = 1 << 0
	AreaSpeedLimit         uint16 = 1 << 1
	AreaAlarmDriverEnter   uint16 = 1 << 2
	AreaAlarmPlatformEnter uint16 = 1 << 3
	AreaAlarmDriverExit    uint16 = 1 << 4
	AreaAlarmPlatformExit  uint16 = 1 << 5
	AreaSouthLatitude      uint16 = 1 << 6
	AreaWestLongitude      uint16 = 1 << 7
	AreaForbidDoorOpen     uint16 = 1 << 8
	AreaCloseComms         uint16 = 1 << 14
	AreaCollectGNSS        uint16 = 1 << 15
)

// Area set policies for the 0x86xx set messages.
const (
	AreaReplaceAll uint8 = 0
	AreaAppend     uint8 = 1
	AreaModify     uint8 = 2
)

// AreaRule is the optional trailer every area definition shares.
//
//	present when AreaByTime      6  window start, BCD
//	                             6  window end, BCD
//	present when AreaSpeedLimit  2  maximum speed, km/h
//	                             1  overspeed duration, seconds
//	present when AreaSpeedLimit  2  night maximum speed, km/h   (2019 only)
//	2019 only                    2  name length
//	                             n  name, GBK
//
// The 2019 additions are read strictly for every area but the last, and
// tolerantly for the last one.
//
// That asymmetry is the only honest reading. "Take it only if bytes remain" is
// vacuous in a multi-area body, because what remains is the *next area* — the
// guard is always satisfied and the decoder consumes the next identifier as
// this area's name length, shifting every later field. Tolerance is only safe
// where there is nothing after it to mis-frame.
//
// So a vendor that omits the trailer still works on a single-area message, and
// on a batch it produces a decode error rather than silently wrong geofences.
type AreaRule struct {
	// Attr is the attribute bitfield. See the Area* constants.
	Attr uint16
	// From and To bound when the area is active, when AreaByTime is set.
	From time.Time
	To   time.Time
	// MaxSpeed and OverspeedSec apply when AreaSpeedLimit is set.
	MaxSpeed     uint16
	OverspeedSec uint8
	// NightMaxSpeed is a 2019 addition and applies with AreaSpeedLimit.
	NightMaxSpeed uint16
	// Name is a 2019 addition, for display on the terminal.
	Name string
}

// decodeLimits reads the time and speed trailers, which precede a polygon's
// vertex list and a route's point list.
//
// last carries the same meaning as in decodeName: the 2019 night-speed field
// may only be assumed absent when nothing follows this area.
func (r *AreaRule) decodeLimits(c *Cursor, opts Options, last bool) error {
	if r.Attr&AreaByTime != 0 {
		var err error
		if r.From, err = readBCDTime(c); err != nil {
			return err
		}
		if r.To, err = readBCDTime(c); err != nil {
			return err
		}
	}
	if r.Attr&AreaSpeedLimit != 0 {
		r.MaxSpeed = c.U16()
		r.OverspeedSec = c.U8()
		if opts.Version == Version2019 && c.Err() == nil && (!last || c.Remaining() >= 2) {
			r.NightMaxSpeed = c.U16()
		}
	}
	return c.Err()
}

func (r *AreaRule) appendLimits(dst []byte, opts Options) []byte {
	if r.Attr&AreaByTime != 0 {
		dst = AppendBCDTime(dst, r.From)
		dst = AppendBCDTime(dst, r.To)
	}
	if r.Attr&AreaSpeedLimit != 0 {
		dst = AppendU8(AppendU16(dst, r.MaxSpeed), r.OverspeedSec)
		if opts.Version == Version2019 {
			dst = AppendU16(dst, r.NightMaxSpeed)
		}
	}
	return dst
}

// decodeName reads the 2019 name trailer.
//
// last says whether this is the final area in the message. Only then may the
// trailer be absent: anywhere else, what follows is another area, and treating
// its bytes as a name length mis-frames the rest of the batch.
func (r *AreaRule) decodeName(c *Cursor, opts Options, last bool) error {
	if opts.Version != Version2019 || c.Err() != nil {
		return c.Err()
	}
	if last && c.Remaining() < 2 {
		return c.Err()
	}
	n := int(c.U16())
	if c.Err() != nil {
		return c.Err()
	}
	if n == 0 {
		return nil
	}
	if n > c.Remaining() {
		c.Failf("area name length", n, "exceeds the bytes present")
		return c.Err()
	}
	r.Name = c.GBK(n)
	return c.Err()
}

func (r *AreaRule) appendName(dst []byte, opts Options) ([]byte, error) {
	if opts.Version != Version2019 {
		return dst, nil
	}
	if r.Name == "" {
		return AppendU16(dst, 0), nil
	}
	enc, err := encodeGBK(r.Name)
	if err != nil {
		return dst, err
	}
	if len(enc) > 0xFFFF {
		return dst, &FieldError{Field: "area name", Value: len(enc), Reason: "exceeds 65535 bytes"}
	}
	//nolint:gosec // G115: bounds-checked immediately above
	return append(AppendU16(dst, uint16(len(enc))), enc...), nil
}

// CircularArea is one entry of [SetCircularArea].
//
//	off  len  field
//	  0    4  area identifier
//	  4    2  attribute bitfield
//	  6    4  centre latitude, degrees × 10⁶, unsigned
//	 10    4  centre longitude, degrees × 10⁶, unsigned
//	 14    4  radius in metres
//	 18    n  the shared rule trailer
type CircularArea struct {
	ID           uint32
	Rule         AreaRule
	CentreLatRaw uint32
	CentreLonRaw uint32
	RadiusM      uint32
}

// SetCircularArea is message 0x8600, platform to terminal.
//
//	off  len  field
//	  0    1  policy (see AreaReplaceAll, AreaAppend, AreaModify)
//	  1    1  area count
//	  2    n  areas
type SetCircularArea struct {
	// Policy selects whether this replaces, appends to, or edits what the
	// terminal holds.
	Policy uint8
	// Areas are the definitions.
	Areas []CircularArea
}

// MsgID implements [Body].
func (*SetCircularArea) MsgID() MsgID { return MsgSetCircularArea }

// Destructive reports whether this command discards state the platform cannot
// read back, which AreaReplaceAll does to every existing area.
func (b *SetCircularArea) Destructive() bool { return b.Policy == AreaReplaceAll }

// DecodeBody implements [Body].
func (b *SetCircularArea) DecodeBody(c *Cursor, opts Options) error {
	b.Policy = c.U8()
	n := int(c.U8())
	if c.Err() != nil {
		return c.Err()
	}
	b.Areas = make([]CircularArea, 0, min(n, c.Remaining()/18))
	for i := range n {
		last := i == n-1
		var a CircularArea
		a.ID = c.U32()
		a.Rule.Attr = c.U16()
		a.CentreLatRaw = c.U32()
		a.CentreLonRaw = c.U32()
		a.RadiusM = c.U32()
		if err := a.Rule.decodeLimits(c, opts, last); err != nil {
			return err
		}
		if err := a.Rule.decodeName(c, opts, last); err != nil {
			return err
		}
		b.Areas = append(b.Areas, a)
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *SetCircularArea) AppendBody(dst []byte, opts Options) ([]byte, error) {
	if len(b.Areas) > 255 {
		return dst, &FieldError{Field: "area count", Value: len(b.Areas), Reason: "exceeds 255"}
	}
	//nolint:gosec // G115: bounds-checked immediately above
	dst = AppendU8(AppendU8(dst, b.Policy), uint8(len(b.Areas)))
	for i := range b.Areas {
		a := &b.Areas[i]
		dst = AppendU16(AppendU32(dst, a.ID), a.Rule.Attr)
		dst = AppendU32(AppendU32(AppendU32(dst, a.CentreLatRaw), a.CentreLonRaw), a.RadiusM)
		dst = a.Rule.appendLimits(dst, opts)
		var err error
		if dst, err = a.Rule.appendName(dst, opts); err != nil {
			return dst, err
		}
	}
	return dst, nil
}

// RectangularArea is one entry of [SetRectangularArea].
//
//	off  len  field
//	  0    4  area identifier
//	  4    2  attribute bitfield
//	  6    4  upper-left latitude
//	 10    4  upper-left longitude
//	 14    4  lower-right latitude
//	 18    4  lower-right longitude
//	 22    n  the shared rule trailer
type RectangularArea struct {
	ID             uint32
	Rule           AreaRule
	TopLeftLatRaw  uint32
	TopLeftLonRaw  uint32
	BotRightLatRaw uint32
	BotRightLonRaw uint32
}

// SetRectangularArea is message 0x8602, platform to terminal. Its framing
// matches 0x8600; only the geometry differs.
type SetRectangularArea struct {
	Policy uint8
	Areas  []RectangularArea
}

// MsgID implements [Body].
func (*SetRectangularArea) MsgID() MsgID { return MsgSetRectangularArea }

// Destructive reports whether this replaces every existing area.
func (b *SetRectangularArea) Destructive() bool { return b.Policy == AreaReplaceAll }

// DecodeBody implements [Body].
func (b *SetRectangularArea) DecodeBody(c *Cursor, opts Options) error {
	b.Policy = c.U8()
	n := int(c.U8())
	if c.Err() != nil {
		return c.Err()
	}
	b.Areas = make([]RectangularArea, 0, min(n, c.Remaining()/22))
	for i := range n {
		last := i == n-1
		var a RectangularArea
		a.ID = c.U32()
		a.Rule.Attr = c.U16()
		a.TopLeftLatRaw = c.U32()
		a.TopLeftLonRaw = c.U32()
		a.BotRightLatRaw = c.U32()
		a.BotRightLonRaw = c.U32()
		if err := a.Rule.decodeLimits(c, opts, last); err != nil {
			return err
		}
		if err := a.Rule.decodeName(c, opts, last); err != nil {
			return err
		}
		b.Areas = append(b.Areas, a)
	}
	return c.Err()
}

// AppendBody implements [Body].
func (b *SetRectangularArea) AppendBody(dst []byte, opts Options) ([]byte, error) {
	if len(b.Areas) > 255 {
		return dst, &FieldError{Field: "area count", Value: len(b.Areas), Reason: "exceeds 255"}
	}
	//nolint:gosec // G115: bounds-checked immediately above
	dst = AppendU8(AppendU8(dst, b.Policy), uint8(len(b.Areas)))
	for i := range b.Areas {
		a := &b.Areas[i]
		dst = AppendU16(AppendU32(dst, a.ID), a.Rule.Attr)
		dst = AppendU32(AppendU32(dst, a.TopLeftLatRaw), a.TopLeftLonRaw)
		dst = AppendU32(AppendU32(dst, a.BotRightLatRaw), a.BotRightLonRaw)
		dst = a.Rule.appendLimits(dst, opts)
		var err error
		if dst, err = a.Rule.appendName(dst, opts); err != nil {
			return dst, err
		}
	}
	return dst, nil
}

// Vertex is one corner of a polygon area, in the same unsigned degrees × 10⁶
// as everywhere else in this protocol.
type Vertex struct {
	LatRaw uint32
	LonRaw uint32
}

// SetPolygonArea is message 0x8604, platform to terminal.
//
//	off  len  field
//	  0    4  area identifier
//	  4    2  attribute bitfield
//	  6    n  time and speed trailers, when their bits are set
//	  ..   2  vertex count
//	  ..  8n  vertices, latitude then longitude
//	  ..   n  name trailer (2019)
//
// Unlike the circular and rectangular messages this carries exactly one area
// and has no policy byte, because the vertex list makes the body variable in a
// way a count could not describe. Setting a polygon always replaces the one
// with that identifier.
type SetPolygonArea struct {
	ID       uint32
	Rule     AreaRule
	Vertices []Vertex
}

// MsgID implements [Body].
func (*SetPolygonArea) MsgID() MsgID { return MsgSetPolygonArea }

// DecodeBody implements [Body].
func (b *SetPolygonArea) DecodeBody(c *Cursor, opts Options) error {
	b.ID = c.U32()
	b.Rule.Attr = c.U16()
	// One area per message, so it is always the last: the trailer may be absent.
	if err := b.Rule.decodeLimits(c, opts, true); err != nil {
		return err
	}

	n := int(c.U16())
	if c.Err() != nil {
		return c.Err()
	}
	b.Vertices = make([]Vertex, 0, min(n, c.Remaining()/8))
	for range n {
		v := Vertex{LatRaw: c.U32(), LonRaw: c.U32()}
		if c.Err() != nil {
			return c.Err()
		}
		b.Vertices = append(b.Vertices, v)
	}
	return b.Rule.decodeName(c, opts, true)
}

// AppendBody implements [Body].
func (b *SetPolygonArea) AppendBody(dst []byte, opts Options) ([]byte, error) {
	if len(b.Vertices) > 0xFFFF {
		return dst, &FieldError{Field: "vertex count", Value: len(b.Vertices), Reason: "exceeds 65535"}
	}
	dst = AppendU16(AppendU32(dst, b.ID), b.Rule.Attr)
	dst = b.Rule.appendLimits(dst, opts)
	//nolint:gosec // G115: bounds-checked immediately above
	dst = AppendU16(dst, uint16(len(b.Vertices)))
	for _, v := range b.Vertices {
		dst = AppendU32(AppendU32(dst, v.LatRaw), v.LonRaw)
	}
	return b.Rule.appendName(dst, opts)
}

// deleteByID is the shared body of the four delete messages.
//
//	off  len  field
//	  0    1  identifier count, zero to delete everything of this shape
//	  1   4n  identifiers
type deleteByID struct {
	IDs []uint32
}

func (d *deleteByID) decode(c *Cursor) error {
	n := int(c.U8())
	if c.Err() != nil {
		return c.Err()
	}
	d.IDs = make([]uint32, 0, min(n, c.Remaining()/4))
	for range n {
		id := c.U32()
		if c.Err() != nil {
			return c.Err()
		}
		d.IDs = append(d.IDs, id)
	}
	return c.Err()
}

func (d *deleteByID) append(dst []byte) ([]byte, error) {
	if len(d.IDs) > 255 {
		return dst, &FieldError{Field: "identifier count", Value: len(d.IDs), Reason: "exceeds 255"}
	}
	//nolint:gosec // G115: bounds-checked immediately above
	dst = AppendU8(dst, uint8(len(d.IDs)))
	for _, id := range d.IDs {
		dst = AppendU32(dst, id)
	}
	return dst, nil
}

// DeleteCircularArea is message 0x8601, platform to terminal.
//
// An empty identifier list deletes every circular area on the terminal, which
// is why this is destructive: the platform has no copy of what it removed
// unless it kept one, and 0x8608 is the only way to read them back.
type DeleteCircularArea struct{ IDs []uint32 }

// MsgID implements [Body].
func (*DeleteCircularArea) MsgID() MsgID { return MsgDeleteCircularArea }

// Destructive reports whether this deletes everything.
func (b *DeleteCircularArea) Destructive() bool { return len(b.IDs) == 0 }

// DecodeBody implements [Body].
func (b *DeleteCircularArea) DecodeBody(c *Cursor, _ Options) error {
	d := deleteByID{}
	err := d.decode(c)
	b.IDs = d.IDs
	return err
}

// AppendBody implements [Body].
func (b *DeleteCircularArea) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return (&deleteByID{IDs: b.IDs}).append(dst)
}

// DeleteRectangularArea is message 0x8603, platform to terminal.
type DeleteRectangularArea struct{ IDs []uint32 }

// MsgID implements [Body].
func (*DeleteRectangularArea) MsgID() MsgID { return MsgDeleteRectangularArea }

// Destructive reports whether this deletes everything.
func (b *DeleteRectangularArea) Destructive() bool { return len(b.IDs) == 0 }

// DecodeBody implements [Body].
func (b *DeleteRectangularArea) DecodeBody(c *Cursor, _ Options) error {
	d := deleteByID{}
	err := d.decode(c)
	b.IDs = d.IDs
	return err
}

// AppendBody implements [Body].
func (b *DeleteRectangularArea) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return (&deleteByID{IDs: b.IDs}).append(dst)
}

// DeletePolygonArea is message 0x8605, platform to terminal.
type DeletePolygonArea struct{ IDs []uint32 }

// MsgID implements [Body].
func (*DeletePolygonArea) MsgID() MsgID { return MsgDeletePolygonArea }

// Destructive reports whether this deletes everything.
func (b *DeletePolygonArea) Destructive() bool { return len(b.IDs) == 0 }

// DecodeBody implements [Body].
func (b *DeletePolygonArea) DecodeBody(c *Cursor, _ Options) error {
	d := deleteByID{}
	err := d.decode(c)
	b.IDs = d.IDs
	return err
}

// AppendBody implements [Body].
func (b *DeletePolygonArea) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return (&deleteByID{IDs: b.IDs}).append(dst)
}

// DeleteRoute is message 0x8607, platform to terminal.
type DeleteRoute struct{ IDs []uint32 }

// MsgID implements [Body].
func (*DeleteRoute) MsgID() MsgID { return MsgDeleteRoute }

// Destructive reports whether this deletes everything.
func (b *DeleteRoute) Destructive() bool { return len(b.IDs) == 0 }

// DecodeBody implements [Body].
func (b *DeleteRoute) DecodeBody(c *Cursor, _ Options) error {
	d := deleteByID{}
	err := d.decode(c)
	b.IDs = d.IDs
	return err
}

// AppendBody implements [Body].
func (b *DeleteRoute) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return (&deleteByID{IDs: b.IDs}).append(dst)
}
