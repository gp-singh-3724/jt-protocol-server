// Package simulator emulates JT/T 808 terminals.
//
// It is built as a library first and wrapped by a command second, so that
// end-to-end tests can run a thousand devices in-process against an in-process
// gateway — no subprocesses, no ports to coordinate, and the whole thing inside
// `go test`. Building only the binary would push those tests into shell scripts,
// which rot.
//
// Every device is seeded deterministically from the scenario seed and its own
// index. A failure at ten thousand devices is therefore reproducible by
// rerunning one device with the same seed, which is the difference between a
// load-test failure that can be fixed and one that cannot.
package simulator

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Position is one point on a simulated route.
type Position struct {
	Lat, Lon float64
	Altitude uint16
	SpeedKPH float64
	Heading  uint16
}

// DeviceConfig describes one simulated terminal.
type DeviceConfig struct {
	IMEI         jtid.IMEI
	Manufacturer string
	Model        string
	TerminalID   string
	Plate        string
	Version      jt808.Version

	HeartbeatInterval time.Duration
	LocationInterval  time.Duration

	// Route is replayed in a loop. An empty route produces a stationary
	// device, which is realistic for a parked vehicle reporting with the
	// ignition off.
	Route []Position

	// AlarmRate is the per-report probability of raising an alarm.
	AlarmRate float64

	// Seed makes this device's behaviour reproducible.
	Seed int64

	// Adversarial makes the device misbehave. This is a first-class feature
	// rather than a test afterthought: the gateway's tolerance of malformed
	// input is only credible if something regularly produces it.
	Adversarial Adversarial
}

// Adversarial selects deliberate misbehaviour.
type Adversarial struct {
	// BadChecksumRate corrupts a fraction of outbound frames.
	BadChecksumRate float64
	// SplitWrites writes each frame in small pieces, reproducing the TCP
	// segmentation that breaks naive framers.
	SplitWrites bool
	// SkipAuth reports position without authenticating, as some firmware does
	// after reconnecting.
	SkipAuth bool
	// WrongVersionBit sets the 2019 version bit on a 2013-shaped header.
	WrongVersionBit bool
}

// Stats counts what a device did.
type Stats struct {
	Connected      atomic.Uint64
	Registered     atomic.Uint64
	Authenticated  atomic.Uint64
	LocationsSent  atomic.Uint64
	HeartbeatsSent atomic.Uint64
	AlarmsSent     atomic.Uint64
	FramesReceived atomic.Uint64
	Errors         atomic.Uint64
	// AcksUnmatched counts acknowledgements whose send time had already been
	// overwritten. A large number means the platform is answering so far
	// behind that the round trip is no longer measurable, which is itself the
	// finding.
	AcksUnmatched atomic.Uint64

	// AckLatency is the round trip from a report leaving a terminal to the
	// platform's general response arriving. ConnectLatency covers dial through
	// registration and authentication, which is what a mass reconnection after
	// a deploy actually costs.
	AckLatency     Histogram
	ConnectLatency Histogram
}

// Device is one simulated terminal.
type Device struct {
	cfg   DeviceConfig
	rng   *rand.Rand
	stats *Stats

	mu       sync.Mutex
	conn     net.Conn
	serial   uint16
	authCode string
	routeIdx int
	// firmwareVersion changes when the platform completes an upgrade, so a
	// rollout is observable across a simulated fleet rather than being a
	// message that goes nowhere.
	firmwareVersion string
	// pending holds the send time of recent messages, indexed by the low bits
	// of their serial, so that an acknowledgement can be timed.
	//
	// A fixed ring rather than a map: serials are sequential and a terminal
	// has at most a handful outstanding, so overwriting a slot means the
	// message 256 serials ago was never acknowledged and its timing is worth
	// nothing anyway. Nothing to evict, nothing to bound, nothing to leak.
	pending [pendingSlots]pendingSend
}

const pendingSlots = 256

type pendingSend struct {
	serial uint16
	at     time.Time
	// valid distinguishes an empty slot from serial zero, which is the first
	// message every device sends.
	valid bool
}

// NewDevice constructs a device. Defaults fill anything left unset.
func NewDevice(cfg DeviceConfig, stats *Stats) *Device {
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = 30 * time.Second
	}
	if cfg.LocationInterval <= 0 {
		cfg.LocationInterval = 10 * time.Second
	}
	if cfg.Version == jt808.VersionAuto {
		cfg.Version = jt808.Version2019
	}
	if cfg.Manufacturer == "" {
		cfg.Manufacturer = "IKIO"
	}
	if cfg.Model == "" {
		cfg.Model = "DC-FR-2026"
	}
	if stats == nil {
		stats = &Stats{}
	}
	//nolint:gosec // G404: simulated device behaviour must be reproducible, which is exactly what a seeded PRNG gives
	rng := rand.New(rand.NewPCG(uint64(cfg.Seed), uint64(cfg.Seed)>>32))
	return &Device{cfg: cfg, rng: rng, stats: stats}
}

// SeedFor derives a device's seed from the scenario seed and its index, so that
// one device can be replayed in isolation.
func SeedFor(scenario int64, index int) int64 {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%d/%d", scenario, index)
	//nolint:gosec // G115: a seed is an opaque bit pattern; wrapping is harmless
	return int64(h.Sum64())
}

// Run connects to addr and drives the device until ctx is cancelled.
func (d *Device) Run(ctx context.Context, addr string) error {
	// Timed from the dial rather than from the handshake, because what matters
	// operationally is how long a terminal takes to become useful after a
	// deploy or a network blip, and the queue in front of accept() is part of
	// that whether or not the gateway can see it.
	dialedAt := time.Now()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		d.stats.Errors.Add(1)
		return fmt.Errorf("simulator dial: %w", err)
	}
	d.mu.Lock()
	d.conn = conn
	d.mu.Unlock()
	d.stats.Connected.Add(1)

	defer func() { _ = conn.Close() }()

	// The reader answers platform messages and captures the auth code. It runs
	// separately so a platform command never blocks the reporting schedule.
	readErr := make(chan error, 1)
	go func() { readErr <- d.readLoop(conn) }()

	if err := d.handshake(ctx); err != nil {
		return err
	}
	d.stats.ConnectLatency.Record(time.Since(dialedAt))

	heartbeat := time.NewTicker(d.cfg.HeartbeatInterval)
	defer heartbeat.Stop()
	location := time.NewTicker(d.cfg.LocationInterval)
	defer location.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-readErr:
			return err
		case <-heartbeat.C:
			if err := d.send(&jt808.Heartbeat{}); err != nil {
				return err
			}
			d.stats.HeartbeatsSent.Add(1)
		case <-location.C:
			if err := d.sendLocation(); err != nil {
				return err
			}
		}
	}
}

func (d *Device) handshake(ctx context.Context) error {
	if err := d.send(&jt808.TerminalRegister{
		Manufacturer: d.cfg.Manufacturer,
		Model:        d.cfg.Model,
		TerminalID:   d.cfg.TerminalID,
		PlateColour:  2,
		Plate:        d.cfg.Plate,
	}); err != nil {
		return err
	}
	d.stats.Registered.Add(1)

	if d.cfg.Adversarial.SkipAuth {
		return nil
	}

	// Wait for the platform to issue a credential. A real terminal retries; a
	// simulated one fails fast so a broken handshake surfaces as a test failure
	// rather than a hang.
	deadline := time.After(5 * time.Second)
	for {
		d.mu.Lock()
		code := d.authCode
		d.mu.Unlock()
		if code != "" {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return errors.New("simulator: no auth code issued")
		case <-time.After(2 * time.Millisecond):
		}
	}

	d.mu.Lock()
	code := d.authCode
	d.mu.Unlock()

	if err := d.send(&jt808.TerminalAuth{
		AuthCode:        code,
		IMEI:            string(d.cfg.IMEI),
		SoftwareVersion: "2.3.11",
	}); err != nil {
		return err
	}
	d.stats.Authenticated.Add(1)
	return nil
}

func (d *Device) sendLocation() error {
	pos := d.nextPosition()
	loc := &jt808.LocationReport{
		Status:    jt808.StatusACCOn | jt808.StatusPositioned,
		LatRaw:    uint32(pos.Lat * jt808.CoordScale),
		LonRaw:    uint32(pos.Lon * jt808.CoordScale),
		Altitude:  pos.Altitude,
		SpeedDeci: uint16(pos.SpeedKPH * 10),
		Heading:   pos.Heading,
		Time:      time.Now(),
		Extras: []jt808.Extra{
			//nolint:gosec // G115: literal ranges, both well under 255
			{ID: jt808.ExtraSatellites, Value: []byte{byte(8 + d.rng.IntN(5))}},
			//nolint:gosec // G115: literal ranges, both well under 255
			{ID: jt808.ExtraSignalStrength, Value: []byte{byte(18 + d.rng.IntN(12))}},
		},
	}
	if d.cfg.AlarmRate > 0 && d.rng.Float64() < d.cfg.AlarmRate {
		loc.Alarm = jt808.AlarmCollision
		d.stats.AlarmsSent.Add(1)
	}
	if err := d.send(loc); err != nil {
		return err
	}
	d.stats.LocationsSent.Add(1)
	return nil
}

// nextPosition advances along the route, wrapping at the end. A device with no
// route reports a fixed point, which is what a parked vehicle does.
func (d *Device) nextPosition() Position {
	if len(d.cfg.Route) == 0 {
		return Position{Lat: 28.6139, Lon: 77.2090, Altitude: 216}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	p := d.cfg.Route[d.routeIdx%len(d.cfg.Route)]
	d.routeIdx++
	return p
}

func (d *Device) readLoop(conn net.Conn) error {
	framer := jt808.NewFramer(0)
	buf := make([]byte, 4096)

	for {
		n, err := conn.Read(buf)
		if n > 0 {
			frames, _ := framer.Feed(buf[:n])
			for _, raw := range frames {
				payload, err := jt808.DecodeFrame(nil, raw)
				if err != nil {
					d.stats.Errors.Add(1)
					continue
				}
				msg, err := jt808.Decode(payload, jt808.Options{Version: d.cfg.Version})
				if err != nil {
					d.stats.Errors.Add(1)
					continue
				}
				d.stats.FramesReceived.Add(1)
				d.handle(msg)
			}
		}
		if err != nil {
			// A read error means the connection ended, which for a simulated
			// terminal is an ordinary outcome rather than a failure: the run
			// was cancelled, or the gateway drained us.
			return nil //nolint:nilerr // end of connection is not an error here
		}
	}
}

func (d *Device) handle(msg jt808.Message) {
	switch body := msg.Body.(type) {
	case *jt808.TerminalRegisterResp:
		if body.Result == jt808.RegisterOK {
			d.mu.Lock()
			d.authCode = body.AuthCode
			d.mu.Unlock()
		}
	case *jt808.PlatformGeneralResp:
		// The platform is acknowledging us, which is the one round trip a
		// terminal makes on every report and therefore the honest measure of
		// how loaded the gateway is.
		d.mu.Lock()
		slot := d.pending[body.AckSerial%pendingSlots]
		if slot.valid && slot.serial == body.AckSerial {
			d.pending[body.AckSerial%pendingSlots].valid = false
		} else {
			slot.valid = false
		}
		d.mu.Unlock()
		if slot.valid {
			d.stats.AckLatency.Record(time.Since(slot.at))
		} else {
			d.stats.AcksUnmatched.Add(1)
		}
	case *jt808.UpgradePackage:
		// A real terminal writes flash and reboots, which takes minutes. The
		// simulator acknowledges, records the version, and reports the outcome
		// separately — which is the sequence the platform has to cope with,
		// including the part where the result arrives with no serial to
		// correlate on.
		d.mu.Lock()
		d.firmwareVersion = body.Version
		d.mu.Unlock()
		_ = d.send(&jt808.TerminalGeneralResp{
			AckSerial: msg.Header.Serial, AckMsgID: msg.Header.MsgID, Result: jt808.ResultOK,
		})
		_ = d.send(&jt808.UpgradeResult{
			Type: jt808.UpgradeTerminal, Result: jt808.UpgradeSuccess,
		})

	default:
		// Every other platform message is acknowledged, which is what a
		// conforming terminal does and what makes command correlation testable.
		if !msg.Decoded() {
			return
		}
		_ = d.send(&jt808.TerminalGeneralResp{
			AckSerial: msg.Header.Serial,
			AckMsgID:  msg.Header.MsgID,
			Result:    jt808.ResultOK,
		})
		// A query gets its answer as well as its acknowledgement. Without this
		// the platform's whole read path — correlation, response payloads, the
		// storage behind them — is untestable without hardware.
		if reply := d.answer(msg, time.Now()); reply != nil {
			_ = d.send(reply)
		}
	}
}

func (d *Device) send(body jt808.Body) error {
	now := time.Now()

	d.mu.Lock()
	serial := d.serial
	d.serial++
	conn := d.conn
	d.pending[serial%pendingSlots] = pendingSend{serial: serial, at: now, valid: true}
	d.mu.Unlock()

	if conn == nil {
		return net.ErrClosed
	}

	h := jt808.Header{
		Version:  d.cfg.Version,
		DeviceID: jtid.DeviceID808(d.cfg.IMEI),
		Serial:   serial,
	}
	frame, err := jt808.EncodeFrame(nil, h, body, jt808.Options{Version: d.cfg.Version})
	if err != nil {
		d.stats.Errors.Add(1)
		return err
	}

	frame = d.corrupt(frame)
	return d.write(conn, frame)
}

// corrupt applies the configured misbehaviour to an outbound frame.
func (d *Device) corrupt(frame []byte) []byte {
	a := d.cfg.Adversarial
	if a.BadChecksumRate > 0 && d.rng.Float64() < a.BadChecksumRate && len(frame) > 3 {
		out := append([]byte(nil), frame...)
		out[len(out)-2] ^= 0xff
		return out
	}
	if a.WrongVersionBit && len(frame) > 3 {
		out := append([]byte(nil), frame...)
		out[3] |= 0x40
		return out
	}
	return frame
}

// write sends a frame, optionally in pieces so that the receiver's framer is
// exercised against boundaries falling inside escape sequences.
func (d *Device) write(conn net.Conn, frame []byte) error {
	if !d.cfg.Adversarial.SplitWrites {
		_, err := conn.Write(frame)
		return err
	}
	for len(frame) > 0 {
		n := 1 + d.rng.IntN(3)
		if n > len(frame) {
			n = len(frame)
		}
		if _, err := conn.Write(frame[:n]); err != nil {
			return err
		}
		frame = frame[n:]
	}
	return nil
}
