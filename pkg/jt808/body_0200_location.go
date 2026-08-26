package jt808

import "time"

// Alarm flag bits carried in [LocationReport].Alarm.
const (
	AlarmEmergency        uint32 = 1 << 0
	AlarmOverspeed        uint32 = 1 << 1
	AlarmFatigue          uint32 = 1 << 2
	AlarmDangerousDriving uint32 = 1 << 3
	AlarmGNSSFault        uint32 = 1 << 4
	AlarmGNSSAntennaCut   uint32 = 1 << 5
	AlarmGNSSAntennaShort uint32 = 1 << 6
	AlarmPowerUndervolt   uint32 = 1 << 7
	AlarmPowerCut         uint32 = 1 << 8
	AlarmDisplayFault     uint32 = 1 << 9
	AlarmTTSFault         uint32 = 1 << 10
	AlarmCameraFault      uint32 = 1 << 11
	AlarmDrivingTimeout   uint32 = 1 << 18
	AlarmParkingTimeout   uint32 = 1 << 19
	AlarmAreaCrossing     uint32 = 1 << 20
	AlarmRouteCrossing    uint32 = 1 << 21
	AlarmRouteTimeAbnorm  uint32 = 1 << 22
	AlarmRouteDeviation   uint32 = 1 << 23
	AlarmVSSFault         uint32 = 1 << 24
	AlarmFuelAbnormal     uint32 = 1 << 25
	AlarmVehicleStolen    uint32 = 1 << 26
	AlarmIllegalIgnition  uint32 = 1 << 27
	AlarmIllegalMovement  uint32 = 1 << 28
	AlarmCollision        uint32 = 1 << 29
	AlarmRollover         uint32 = 1 << 30
	AlarmIllegalDoorOpen  uint32 = 1 << 31
)

// Status flag bits carried in [LocationReport].Status.
//
// StatusSouth and StatusWest are load-bearing: coordinates travel unsigned and
// the hemisphere lives here, which is the least intuitive part of this message.
const (
	StatusACCOn      uint32 = 1 << 0
	StatusPositioned uint32 = 1 << 1
	StatusSouth      uint32 = 1 << 2
	StatusWest       uint32 = 1 << 3
	StatusStopped    uint32 = 1 << 4
	// StatusCoordEncrypted marks coordinates as offset-encrypted. In practice
	// Chinese firmware sets this for GCJ-02 output, which must be converted to
	// WGS-84 before use outside China.
	StatusCoordEncrypted uint32 = 1 << 5
	StatusOilCut         uint32 = 1 << 10
	StatusCircuitCut     uint32 = 1 << 11
	StatusDoorLocked     uint32 = 1 << 12
)

// Extension tags in the additional-information TLV list.
const (
	ExtraMileage        uint8 = 0x01
	ExtraFuel           uint8 = 0x02
	ExtraRecorderSpeed  uint8 = 0x03
	ExtraAlarmEventID   uint8 = 0x04
	ExtraTirePressure   uint8 = 0x05
	ExtraCarriageTemp   uint8 = 0x06
	ExtraOverspeedInfo  uint8 = 0x11
	ExtraAreaAlarmInfo  uint8 = 0x12
	ExtraRouteAlarmInfo uint8 = 0x13
	ExtraSignalStatus   uint8 = 0x25
	ExtraIOStatus       uint8 = 0x2a
	ExtraAnalog         uint8 = 0x2b
	ExtraSignalStrength uint8 = 0x30
	ExtraSatellites     uint8 = 0x31
	// Active-safety extensions defined by T/JSATL12 rather than JT/T 808.
	ExtraADASAlarm uint8 = 0x64
	ExtraDSMAlarm  uint8 = 0x65
	ExtraTPMSAlarm uint8 = 0x66
	ExtraBSDAlarm  uint8 = 0x67
)

// CoordScale is the fixed-point scale for latitude and longitude: the wire
// carries degrees multiplied by one million.
const CoordScale = 1e6

// Extra is one entry in the additional-information TLV list.
//
// Unknown tags are preserved rather than dropped so that a vendor extension can
// be recovered from a stored event once its meaning is known, without needing
// the original capture.
type Extra struct {
	// ID is the tag byte.
	ID uint8
	// Value is a copy of the tag's payload.
	Value []byte
}

// LocationReport is message 0x0200, terminal to platform.
//
//	off  len  field
//	  0    4  alarm flags (bitfield, see Alarm* constants)
//	  4    4  status flags (bitfield, see Status* constants)
//	  8    4  latitude,  degrees x 1e6, unsigned; hemisphere in StatusSouth
//	 12    4  longitude, degrees x 1e6, unsigned; hemisphere in StatusWest
//	 16    2  altitude, metres
//	 18    2  speed, 0.1 km/h
//	 20    2  heading, 0-359 degrees
//	 22    6  time, BCD YYMMDDhhmmss in UTC+8
//	 28    n  additional information, TLV list
//
// See docs/02-protocol/jt808/ for the field tables transcribed from the
// standard.
type LocationReport struct {
	// Alarm is the alarm bitfield.
	Alarm uint32
	// Status is the status bitfield, which carries the coordinate hemispheres.
	Status uint32
	// LatRaw is latitude in degrees x 1e6, unsigned as it appears on the wire.
	LatRaw uint32
	// LonRaw is longitude in degrees x 1e6, unsigned as it appears on the wire.
	LonRaw uint32
	// Altitude is metres above sea level.
	Altitude uint16
	// SpeedDeci is speed in units of 0.1 km/h.
	SpeedDeci uint16
	// Heading is degrees clockwise from north, 0-359.
	Heading uint16
	// Time is the terminal's clock reading, normalised to UTC. It is data, not
	// truth — device clocks lie, so ordering uses server receive time.
	Time time.Time
	// Extras holds the additional-information TLV list in wire order,
	// including tags this package does not interpret.
	Extras []Extra
}

// MsgID implements [Body].
func (*LocationReport) MsgID() MsgID { return MsgLocationReport }

// Latitude returns signed degrees, applying the hemisphere from the status
// bitfield. This is the only correct way to read the coordinate.
func (l *LocationReport) Latitude() float64 {
	d := float64(l.LatRaw) / CoordScale
	if l.Status&StatusSouth != 0 {
		return -d
	}
	return d
}

// Longitude returns signed degrees, applying the hemisphere from the status
// bitfield.
func (l *LocationReport) Longitude() float64 {
	d := float64(l.LonRaw) / CoordScale
	if l.Status&StatusWest != 0 {
		return -d
	}
	return d
}

// SpeedKPH returns speed in km/h.
func (l *LocationReport) SpeedKPH() float64 { return float64(l.SpeedDeci) / 10 }

// Positioned reports whether the terminal had a GNSS fix. Coordinates from an
// unpositioned report are stale or zero and must not be stored as a fix.
func (l *LocationReport) Positioned() bool { return l.Status&StatusPositioned != 0 }

// CoordinatesEncrypted reports whether the coordinates are offset-encrypted,
// which for this fleet means GCJ-02 and requires conversion before use.
func (l *LocationReport) CoordinatesEncrypted() bool {
	return l.Status&StatusCoordEncrypted != 0
}

// Extra returns the first entry with the given tag.
func (l *LocationReport) Extra(id uint8) ([]byte, bool) {
	for _, e := range l.Extras {
		if e.ID == id {
			return e.Value, true
		}
	}
	return nil, false
}

// Mileage returns the odometer reading in kilometres, if present.
func (l *LocationReport) Mileage() (float64, bool) {
	v, ok := l.Extra(ExtraMileage)
	if !ok || len(v) != 4 {
		return 0, false
	}
	return float64(be32(v)) / 10, true
}

// Satellites returns the GNSS satellite count, if present.
func (l *LocationReport) Satellites() (uint8, bool) {
	v, ok := l.Extra(ExtraSatellites)
	if !ok || len(v) != 1 {
		return 0, false
	}
	return v[0], true
}

// SignalStrength returns the cellular signal strength, if present.
func (l *LocationReport) SignalStrength() (uint8, bool) {
	v, ok := l.Extra(ExtraSignalStrength)
	if !ok || len(v) != 1 {
		return 0, false
	}
	return v[0], true
}

// DecodeBody implements [Body].
func (l *LocationReport) DecodeBody(c *Cursor, _ Options) error {
	l.Alarm = c.U32()
	l.Status = c.U32()
	l.LatRaw = c.U32()
	l.LonRaw = c.U32()
	l.Altitude = c.U16()
	l.SpeedDeci = c.U16()
	l.Heading = c.U16()

	digits := c.BCD(6)
	if err := c.Err(); err != nil {
		return err
	}
	t, err := DecodeBCDTime(digits)
	if err != nil {
		return err
	}
	l.Time = t

	l.Extras = decodeExtras(c)
	return c.Err()
}

// decodeExtras reads the TLV list. A tag whose declared length runs past the
// end of the body sets the cursor error rather than being silently clamped —
// that pattern is how a malformed frame smuggles adjacent memory into a field.
func decodeExtras(c *Cursor) []Extra {
	var out []Extra
	for c.Remaining() >= 2 {
		id := c.U8()
		n := int(c.U8())
		v := c.Bytes(n)
		if c.Err() != nil {
			return out
		}
		out = append(out, Extra{ID: id, Value: v})
	}
	if c.Remaining() != 0 {
		c.Failf("extras", c.Remaining(), "trailing bytes after the TLV list")
	}
	return out
}

// AppendBody implements [Body].
func (l *LocationReport) AppendBody(dst []byte, _ Options) ([]byte, error) {
	dst = AppendU32(dst, l.Alarm)
	dst = AppendU32(dst, l.Status)
	dst = AppendU32(dst, l.LatRaw)
	dst = AppendU32(dst, l.LonRaw)
	dst = AppendU16(dst, l.Altitude)
	dst = AppendU16(dst, l.SpeedDeci)
	dst = AppendU16(dst, l.Heading)
	dst = AppendBCDTime(dst, l.Time)

	for _, e := range l.Extras {
		if len(e.Value) > 255 {
			return dst, &FieldError{
				Field:  "extra",
				Value:  e.ID,
				Reason: "value exceeds the 255-byte TLV length field",
			}
		}
		//nolint:gosec // G115: len(e.Value) bounds-checked against 255 immediately above
		dst = append(dst, e.ID, byte(len(e.Value)))
		dst = append(dst, e.Value...)
	}
	return dst, nil
}

func be32(p []byte) uint32 {
	return uint32(p[0])<<24 | uint32(p[1])<<16 | uint32(p[2])<<8 | uint32(p[3])
}
