package simulator

import (
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// answer builds the reply a conforming terminal would send to a platform
// message, or nil when the general response is the whole answer.
//
// This exists so the platform can be exercised end to end without hardware.
// Every query the API can issue has a reply here, which means a fleet run
// exercises the correlation path, the response payload, and the storage that
// hangs off it — the parts that a general response alone would leave untested.
//
// These are simulated answers, not observed ones. They are shaped from the
// standard, so they prove the platform handles a conforming terminal and prove
// nothing at all about the terminals actually being bought. That distinction
// is the whole reason testdata/capture exists.
func (d *Device) answer(msg jt808.Message, now time.Time) jt808.Body {
	switch body := msg.Body.(type) {
	case *jt808.QueryAttributes:
		return d.attributes()

	case *jt808.QueryParams:
		return &jt808.QueryParamsResp{
			AckSerial: msg.Header.Serial,
			Params:    d.parameters(),
		}

	case *jt808.QuerySpecificParams:
		// Only what was asked for, which is the point of the message.
		wanted := make(map[uint32]bool, len(body.IDs))
		for _, id := range body.IDs {
			wanted[id] = true
		}
		var out []jt808.Param
		for _, p := range d.parameters() {
			if wanted[p.ID] {
				out = append(out, p)
			}
		}
		return &jt808.QueryParamsResp{AckSerial: msg.Header.Serial, Params: out}

	case *jt808.QueryDriverIdentity:
		return d.driver(now)

	case *jt808.CameraShot:
		// One identifier per image, derived from the device so that two
		// devices in a fleet never claim the same media.
		ids := make([]uint32, 0, max(int(body.Count), 1))
		for i := range max(int(body.Count), 1) {
			ids = append(ids, d.mediaID(uint32(i)))
		}
		return &jt808.CameraShotResp{
			AckSerial: msg.Header.Serial, Result: jt808.ShotOK, MediaIDs: ids,
		}

	case *jt808.StoredMediaQuery:
		return &jt808.StoredMediaQueryResp{
			AckSerial: msg.Header.Serial,
			Items: []jt808.StoredMediaItem{{
				MediaID: d.mediaID(0), Kind: body.Kind,
				Channel: 1, Event: jt808.MediaEventCollision,
				Location: d.fixedLocation(now),
			}},
		}

	case *jt808.QueryAreaOrRoute:
		// An empty readback: a simulated terminal holds no geofences until the
		// platform sets some, and it does not model that state. Answering with
		// the shape and a zero count is honest and still exercises the path.
		return &jt808.QueryAreaOrRouteResp{Shape: body.Shape, Count: 0}

	case *jt808.UpgradePackage:
		// Reported separately rather than returned, because a real terminal
		// takes minutes over this and reboots in the middle.
		return nil

	case *jt808.QueryAVAttributes:
		return d.avAttributes()

	default:
		return nil
	}
}

// attributes is what this device reports about itself.
func (d *Device) attributes() *jt808.QueryAttributesResp {
	return &jt808.QueryAttributesResp{
		Type:         0x0007,
		Manufacturer: d.cfg.Manufacturer,
		Model:        d.cfg.Model,
		TerminalID:   d.cfg.TerminalID,
		// A plausible Indian ICCID: 89 91 identifies the country and issuer.
		// Derived from the IMEI so it is stable per device and unique across a
		// fleet, which is what makes a collision visible if one appears.
		ICCID:           "8991" + padDigits(string(d.cfg.IMEI), 16),
		HardwareVersion: "HW-1.2",
		FirmwareVersion: d.firmware(),
		GNSS:            jt808.GNSSGPS | jt808.GNSSBeidou,
		Comm:            jt808.CommTDLTE,
	}
}

// firmware reports the installed version, which changes after an upgrade so a
// rollout is observable across a simulated fleet.
func (d *Device) firmware() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.firmwareVersion != "" {
		return d.firmwareVersion
	}
	return "2.3.11"
}

// parameters is the terminal's parameter table.
func (d *Device) parameters() []jt808.Param {
	//nolint:gosec // G115: intervals are seconds and fit comfortably
	heartbeat := uint32(d.cfg.HeartbeatInterval / time.Second)
	//nolint:gosec // G115: as above
	interval := uint32(d.cfg.LocationInterval / time.Second)
	return []jt808.Param{
		{ID: jt808.ParamHeartbeatInterval, Value: be32(heartbeat)},
		{ID: jt808.ParamDefaultInterval, Value: be32(interval)},
		{ID: jt808.ParamTCPTimeout, Value: be32(60)},
		{ID: jt808.ParamSpeedLimit, Value: be32(80)},
	}
}

// driver is the card this terminal reports as inserted.
func (d *Device) driver(now time.Time) *jt808.DriverIdentity {
	return &jt808.DriverIdentity{
		State: jt808.DriverCardInserted, At: now, Result: jt808.CardReadOK,
		Name:            "Driver " + lastDigits(string(d.cfg.IMEI), 4),
		CertificateCode: "DL" + lastDigits(string(d.cfg.IMEI), 13),
		Authority:       "Delhi RTO",
		ExpiresOn:       time.Date(2030, 6, 30, 0, 0, 0, 0, time.UTC),
		IDNumber:        "DL" + lastDigits(string(d.cfg.IMEI), 13),
	}
}

// avAttributes describes what this terminal can encode.
func (d *Device) avAttributes() *jt808.AVAttributes {
	return &jt808.AVAttributes{
		// G.711a audio and H.264 video, which is what the requirement
		// documents specify and what the relay will serve to a browser.
		AudioEncoding: 6, AudioChannels: 1, AudioSampleRate: 0, AudioSampleBits: 0,
		AudioFrameLength: 320, AudioOutput: true,
		VideoEncoding: 98, MaxAudioChannels: 1, MaxVideoChannels: 2,
	}
}

// fixedLocation is a position with no TLV extensions, which is what the
// messages that embed a location require.
func (d *Device) fixedLocation(now time.Time) jt808.LocationReport {
	pos := d.nextPosition()
	return jt808.LocationReport{
		Status:    jt808.StatusACCOn | jt808.StatusPositioned,
		LatRaw:    uint32(pos.Lat * 1e6),
		LonRaw:    uint32(pos.Lon * 1e6),
		Altitude:  pos.Altitude,
		SpeedDeci: uint16(pos.SpeedKPH * 10),
		Heading:   pos.Heading, Time: now,
	}
}

// mediaID derives a stable identifier from the device, so two terminals in a
// fleet never claim the same media.
func (d *Device) mediaID(n uint32) uint32 {
	var h uint32 = 2166136261
	for _, c := range []byte(d.cfg.IMEI) {
		h = (h ^ uint32(c)) * 16777619
	}
	return h + n
}

func be32(v uint32) []byte {
	//nolint:gosec // G115: each shift is masked to a byte by the conversion
	return []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v & 0xff)}
}

// lastDigits returns the final n characters, left-padded if there are fewer.
func lastDigits(s string, n int) string {
	if len(s) >= n {
		return s[len(s)-n:]
	}
	return padDigits(s, n)
}

// padDigits left-pads with zeros to exactly n characters, truncating from the
// left if s is longer.
func padDigits(s string, n int) string {
	for len(s) < n {
		s = "0" + s
	}
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}
