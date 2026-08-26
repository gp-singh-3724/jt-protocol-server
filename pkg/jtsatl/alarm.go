package jtsatl

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Errors returned by this package.
var (
	// ErrTruncated means the input ended before the layout did.
	ErrTruncated = errors.New("jtsatl: alarm body truncated")
	// ErrInvalidBCD means a timestamp nibble was not a decimal digit.
	ErrInvalidBCD = errors.New("jtsatl: invalid BCD")

	// ErrMalformedIdentifier means a string is not an alarm identifier in the
	// form [AlarmIdentifier.String] produces.
	ErrMalformedIdentifier = errors.New("jtsatl: malformed alarm identifier")
)

// TLV tags carried inside a 0x0200 location report's extension list.
const (
	TagADAS = 0x64
	TagDSM  = 0x65
	TagTPMS = 0x66
	TagBSD  = 0x67
)

// ADAS event types. These are the forward-facing warnings.
const (
	ADASForwardCollision   uint8 = 0x01
	ADASLaneDeparture      uint8 = 0x02
	ADASCloseDistance      uint8 = 0x03
	ADASPedestrianAhead    uint8 = 0x04
	ADASFrequentLaneChange uint8 = 0x05
	ADASRoadSignOverrun    uint8 = 0x06
	ADASObstacle           uint8 = 0x07
	ADASRoadSignEvent      uint8 = 0x10
	ADASActiveCapture      uint8 = 0x11
)

// DSM event types. These are the driver-facing warnings, and are what the
// front-plus-cabin variant exists to produce.
const (
	DSMFatigue        uint8 = 0x01
	DSMPhoneCall      uint8 = 0x02
	DSMSmoking        uint8 = 0x03
	DSMDistracted     uint8 = 0x04
	DSMDriverAbnormal uint8 = 0x05
	DSMAutoCapture    uint8 = 0x10
	DSMDriverChange   uint8 = 0x11
)

// Alarm status values.
const (
	// StatusUnavailable means the device does not report start and end.
	StatusUnavailable uint8 = 0
	// StatusStart marks the beginning of a sustained condition.
	StatusStart uint8 = 1
	// StatusEnd marks its end.
	StatusEnd uint8 = 2
)

// ADASEventName renders an ADAS event type for a log line or a metric label.
// The label set is fixed and small, so it is safe as a dimension.
func ADASEventName(t uint8) string {
	switch t {
	case ADASForwardCollision:
		return "forward-collision"
	case ADASLaneDeparture:
		return "lane-departure"
	case ADASCloseDistance:
		return "close-distance"
	case ADASPedestrianAhead:
		return "pedestrian-ahead"
	case ADASFrequentLaneChange:
		return "frequent-lane-change"
	case ADASRoadSignOverrun:
		return "road-sign-overrun"
	case ADASObstacle:
		return "obstacle"
	case ADASRoadSignEvent:
		return "road-sign"
	case ADASActiveCapture:
		return "active-capture"
	default:
		return "unknown"
	}
}

// DSMEventName renders a driver-monitoring event type.
func DSMEventName(t uint8) string {
	switch t {
	case DSMFatigue:
		return "fatigue"
	case DSMPhoneCall:
		return "phone-call"
	case DSMSmoking:
		return "smoking"
	case DSMDistracted:
		return "distracted"
	case DSMDriverAbnormal:
		return "driver-abnormal"
	case DSMAutoCapture:
		return "auto-capture"
	case DSMDriverChange:
		return "driver-change"
	default:
		return "unknown"
	}
}

// AlarmIdentifier is the sixteen-byte token that links an alarm to the files
// uploaded as its evidence.
//
// It is the single most important field in this extension. An attachment whose
// identifier does not match a known alarm is an orphan: there is no other way
// to work out which event a JPEG belongs to.
//
//	off  len  field
//	  0    7  terminal id, ASCII
//	  7    6  time, BCD YYMMDDhhmmss
//	 13    1  sequence number within that second
//	 14    1  attachment count
//	 15    1  reserved
type AlarmIdentifier struct {
	TerminalID  string
	Time        time.Time
	Sequence    uint8
	Attachments uint8
	Reserved    uint8
}

// alarmIdentifierLen is the encoded width.
const alarmIdentifierLen = 16

// String renders the identifier in the form used for correlation keys and
// object prefixes.
func (a AlarmIdentifier) String() string {
	return fmt.Sprintf("%s-%s-%d",
		strings.TrimSpace(a.TerminalID), a.Time.UTC().Format("20060102150405"), a.Sequence)
}

// ParseAlarmIdentifier is the inverse of [AlarmIdentifier.String].
//
// It exists because the identifier crosses a process boundary as a string: the
// gateway that receives an alarm announcement and the attachment server that
// receives its files are different processes, and the manifest between them is
// stored keyed by this form.
//
// Only the fields String writes are recovered. The attachment count and the
// reserved byte are not in the string form and come back zero, which is
// correct for what the string is used for — correlation and object prefixes —
// and would be wrong for anything that re-encoded it onto the wire.
func ParseAlarmIdentifier(s string) (AlarmIdentifier, error) {
	// The terminal identifier can itself contain a dash, so the split is from
	// the right: the last two fields are fixed-shape and the rest is the name.
	lastDash := strings.LastIndex(s, "-")
	if lastDash < 0 {
		return AlarmIdentifier{}, fmt.Errorf("%w: %q has no sequence", ErrMalformedIdentifier, s)
	}
	seq, err := strconv.ParseUint(s[lastDash+1:], 10, 8)
	if err != nil {
		return AlarmIdentifier{}, fmt.Errorf("%w: %q has no sequence", ErrMalformedIdentifier, s)
	}

	rest := s[:lastDash]
	timeDash := strings.LastIndex(rest, "-")
	if timeDash < 0 {
		return AlarmIdentifier{}, fmt.Errorf("%w: %q has no timestamp", ErrMalformedIdentifier, s)
	}
	t, err := time.Parse("20060102150405", rest[timeDash+1:])
	if err != nil {
		return AlarmIdentifier{}, fmt.Errorf("%w: %q has no timestamp", ErrMalformedIdentifier, s)
	}

	return AlarmIdentifier{
		TerminalID: rest[:timeDash],
		Time:       t.UTC(),
		Sequence:   uint8(seq),
	}, nil
}

// Zero reports whether the identifier is unset, which some firmware emits on a
// self-triggered capture that has no originating alarm.
func (a AlarmIdentifier) Zero() bool {
	return a.TerminalID == "" && a.Time.IsZero() && a.Sequence == 0
}

func decodeAlarmIdentifier(b []byte) (AlarmIdentifier, error) {
	if len(b) < alarmIdentifierLen {
		return AlarmIdentifier{}, ErrTruncated
	}
	id := AlarmIdentifier{
		TerminalID:  strings.TrimRight(string(b[0:7]), "\x00 "),
		Sequence:    b[13],
		Attachments: b[14],
		Reserved:    b[15],
	}
	t, err := decodeBCDTime(b[7:13])
	if err != nil {
		return AlarmIdentifier{}, err
	}
	id.Time = t
	return id, nil
}

func appendAlarmIdentifier(dst []byte, id AlarmIdentifier) []byte {
	var buf [alarmIdentifierLen]byte
	copy(buf[0:7], id.TerminalID)
	copy(buf[7:13], appendBCDTime(nil, id.Time))
	buf[13] = id.Sequence
	buf[14] = id.Attachments
	buf[15] = id.Reserved
	return append(dst, buf[:]...)
}

// Position is the location an alarm was raised at.
//
// Coordinates are unsigned degrees scaled by a million, exactly as in JT/T 808,
// but this extension carries no status bitfield — so unlike a 0x0200 report
// there is nothing here to indicate a southern or western hemisphere. For a
// fleet operating in India that is harmless; anywhere it is not, the sign must
// come from the enclosing location report.
type Position struct {
	SpeedKPH      uint8
	Altitude      uint16
	LatRaw        uint32
	LonRaw        uint32
	Time          time.Time
	VehicleStatus uint16
}

// Latitude returns degrees, unsigned. See the type comment.
func (p Position) Latitude() float64 { return float64(p.LatRaw) / 1e6 }

// Longitude returns degrees, unsigned. See the type comment.
func (p Position) Longitude() float64 { return float64(p.LonRaw) / 1e6 }

// ADASAlarm is a forward-facing warning, TLV tag 0x64.
//
//	off  len  field
//	  0    4  alarm id
//	  4    1  status (see Status* constants)
//	  5    1  event type (see ADAS* constants)
//	  6    1  level
//	  7    1  speed of the vehicle ahead, km/h
//	  8    1  distance to the vehicle ahead, 100 ms units
//	  9    1  deviation type (1 left, 2 right)
//	 10    1  road sign type
//	 11    1  road sign value
//	 12    1  own speed, km/h
//	 13    2  altitude, metres
//	 15    4  latitude
//	 19    4  longitude
//	 23    6  time, BCD
//	 29    2  vehicle status
//	 31   16  alarm identifier
type ADASAlarm struct {
	AlarmID       uint32
	Status        uint8
	EventType     uint8
	Level         uint8
	AheadSpeed    uint8
	AheadDistance uint8
	DeviationType uint8
	RoadSignType  uint8
	RoadSignValue uint8
	Position      Position
	Identifier    AlarmIdentifier
}

// ADASAlarmLen is the encoded width of an ADAS alarm body.
const ADASAlarmLen = 47

// EventName renders this alarm's event type.
func (a *ADASAlarm) EventName() string { return ADASEventName(a.EventType) }

// DecodeADAS parses the value of TLV tag 0x64.
func DecodeADAS(b []byte) (*ADASAlarm, error) {
	if len(b) < ADASAlarmLen {
		return nil, fmt.Errorf("%w: %d bytes, want %d", ErrTruncated, len(b), ADASAlarmLen)
	}
	a := &ADASAlarm{
		AlarmID:       binary.BigEndian.Uint32(b[0:4]),
		Status:        b[4],
		EventType:     b[5],
		Level:         b[6],
		AheadSpeed:    b[7],
		AheadDistance: b[8],
		DeviationType: b[9],
		RoadSignType:  b[10],
		RoadSignValue: b[11],
	}
	pos, err := decodePosition(b[12:31])
	if err != nil {
		return nil, err
	}
	a.Position = pos

	id, err := decodeAlarmIdentifier(b[31:47])
	if err != nil {
		return nil, err
	}
	a.Identifier = id
	return a, nil
}

// AppendADAS encodes an ADAS alarm.
func AppendADAS(dst []byte, a *ADASAlarm) []byte {
	dst = binary.BigEndian.AppendUint32(dst, a.AlarmID)
	dst = append(dst, a.Status, a.EventType, a.Level, a.AheadSpeed, a.AheadDistance,
		a.DeviationType, a.RoadSignType, a.RoadSignValue)
	dst = appendPosition(dst, a.Position)
	return appendAlarmIdentifier(dst, a.Identifier)
}

// DSMAlarm is a driver-monitoring warning, TLV tag 0x65.
//
//	off  len  field
//	  0    4  alarm id
//	  4    1  status
//	  5    1  event type (see DSM* constants)
//	  6    1  level
//	  7    1  fatigue degree, 1-10
//	  8    4  reserved
//	 12    1  speed, km/h
//	 13    2  altitude, metres
//	 15    4  latitude
//	 19    4  longitude
//	 23    6  time, BCD
//	 29    2  vehicle status
//	 31   16  alarm identifier
type DSMAlarm struct {
	AlarmID       uint32
	Status        uint8
	EventType     uint8
	Level         uint8
	FatigueDegree uint8
	Reserved      [4]byte
	Position      Position
	Identifier    AlarmIdentifier
}

// DSMAlarmLen is the encoded width of a driver-monitoring alarm body.
const DSMAlarmLen = 47

// EventName renders this alarm's event type.
func (a *DSMAlarm) EventName() string { return DSMEventName(a.EventType) }

// DecodeDSM parses the value of TLV tag 0x65.
func DecodeDSM(b []byte) (*DSMAlarm, error) {
	if len(b) < DSMAlarmLen {
		return nil, fmt.Errorf("%w: %d bytes, want %d", ErrTruncated, len(b), DSMAlarmLen)
	}
	a := &DSMAlarm{
		AlarmID:       binary.BigEndian.Uint32(b[0:4]),
		Status:        b[4],
		EventType:     b[5],
		Level:         b[6],
		FatigueDegree: b[7],
	}
	copy(a.Reserved[:], b[8:12])

	pos, err := decodePosition(b[12:31])
	if err != nil {
		return nil, err
	}
	a.Position = pos

	id, err := decodeAlarmIdentifier(b[31:47])
	if err != nil {
		return nil, err
	}
	a.Identifier = id
	return a, nil
}

// AppendDSM encodes a driver-monitoring alarm.
func AppendDSM(dst []byte, a *DSMAlarm) []byte {
	dst = binary.BigEndian.AppendUint32(dst, a.AlarmID)
	dst = append(dst, a.Status, a.EventType, a.Level, a.FatigueDegree)
	dst = append(dst, a.Reserved[:]...)
	dst = appendPosition(dst, a.Position)
	return appendAlarmIdentifier(dst, a.Identifier)
}

// positionLen is the encoded width of the shared position block.
const positionLen = 19

func decodePosition(b []byte) (Position, error) {
	if len(b) < positionLen {
		return Position{}, ErrTruncated
	}
	p := Position{
		SpeedKPH:      b[0],
		Altitude:      binary.BigEndian.Uint16(b[1:3]),
		LatRaw:        binary.BigEndian.Uint32(b[3:7]),
		LonRaw:        binary.BigEndian.Uint32(b[7:11]),
		VehicleStatus: binary.BigEndian.Uint16(b[17:19]),
	}
	t, err := decodeBCDTime(b[11:17])
	if err != nil {
		return Position{}, err
	}
	p.Time = t
	return p, nil
}

func appendPosition(dst []byte, p Position) []byte {
	dst = append(dst, p.SpeedKPH)
	dst = binary.BigEndian.AppendUint16(dst, p.Altitude)
	dst = binary.BigEndian.AppendUint32(dst, p.LatRaw)
	dst = binary.BigEndian.AppendUint32(dst, p.LonRaw)
	dst = appendBCDTime(dst, p.Time)
	return binary.BigEndian.AppendUint16(dst, p.VehicleStatus)
}

// beijing is the offset these timestamps are specified in, matching JT/T 808.
var beijing = time.FixedZone("UTC+8", 8*60*60)

func decodeBCDTime(b []byte) (time.Time, error) {
	if len(b) != 6 {
		return time.Time{}, ErrTruncated
	}
	var v [6]int
	allZero := true
	for i, x := range b {
		hi, lo := x>>4, x&0x0f
		if hi > 9 || lo > 9 {
			return time.Time{}, ErrInvalidBCD
		}
		v[i] = int(hi)*10 + int(lo)
		if x != 0 {
			allZero = false
		}
	}
	if allZero {
		return time.Time{}, nil
	}
	t := time.Date(2000+v[0], time.Month(v[1]), v[2], v[3], v[4], v[5], 0, beijing)
	if int(t.Month()) != v[1] || t.Day() != v[2] {
		return time.Time{}, fmt.Errorf("jtsatl: timestamp %02d-%02d-%02d does not exist", v[0], v[1], v[2])
	}
	return t.UTC(), nil
}

func appendBCDTime(dst []byte, t time.Time) []byte {
	if t.IsZero() {
		return append(dst, 0, 0, 0, 0, 0, 0)
	}
	t = t.In(beijing)
	bcd := func(v int) byte {
		//nolint:gosec // G115: calendar components, all under 100
		return byte((v/10)<<4 | v%10)
	}
	return append(dst,
		bcd(t.Year()%100), bcd(int(t.Month())), bcd(t.Day()),
		bcd(t.Hour()), bcd(t.Minute()), bcd(t.Second()))
}
