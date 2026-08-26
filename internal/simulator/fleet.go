package simulator

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// FleetConfig describes a run.
type FleetConfig struct {
	// Devices is how many terminals to emulate.
	Devices int
	// Seed makes the whole run reproducible.
	Seed int64
	// BaseIMEI is the first identity; subsequent devices increment it.
	BaseIMEI uint64
	// RampRate limits how fast devices connect, matching the gateway's own
	// admission limit. Connecting ten thousand sockets instantly measures the
	// accept path rather than the steady state.
	RampRate int

	HeartbeatInterval time.Duration
	LocationInterval  time.Duration
	AlarmRate         float64
	Version           jt808.Version

	// AdversarialFraction is the share of devices that misbehave.
	AdversarialFraction float64

	// Route is shared by every device, each starting at a different offset.
	Route []Position
}

// DefaultFleetConfig returns a small local run.
func DefaultFleetConfig() FleetConfig {
	return FleetConfig{
		Devices:           100,
		Seed:              20260826,
		BaseIMEI:          861234567890000,
		RampRate:          200,
		HeartbeatInterval: 30 * time.Second,
		LocationInterval:  10 * time.Second,
		AlarmRate:         0.01,
		Version:           jt808.Version2019,
		Route:             DelhiRing(),
	}
}

// Fleet runs many devices against one gateway.
type Fleet struct {
	cfg     FleetConfig
	stats   Stats
	devices []*Device
}

// NewFleet builds the devices without connecting them.
func NewFleet(cfg FleetConfig) *Fleet {
	f := &Fleet{cfg: cfg}
	f.devices = make([]*Device, 0, cfg.Devices)

	for i := range cfg.Devices {
		imei := jtid.IMEI(fmt.Sprintf("%015d", cfg.BaseIMEI+uint64(i)))
		dc := DeviceConfig{
			IMEI:              imei,
			TerminalID:        fmt.Sprintf("SN%08d", i),
			Plate:             fmt.Sprintf("DL01%s%04d", string(rune('A'+i%26)), i%10000),
			Version:           cfg.Version,
			HeartbeatInterval: cfg.HeartbeatInterval,
			LocationInterval:  cfg.LocationInterval,
			AlarmRate:         cfg.AlarmRate,
			Seed:              SeedFor(cfg.Seed, i),
			Route:             rotate(cfg.Route, i),
		}
		if cfg.AdversarialFraction > 0 && float64(i%100)/100 < cfg.AdversarialFraction {
			dc.Adversarial = Adversarial{SplitWrites: true, BadChecksumRate: 0.05}
		}
		f.devices = append(f.devices, NewDevice(dc, &f.stats))
	}
	return f
}

// Devices returns the constructed devices, so a caller can provision them.
func (f *Fleet) Devices() []*Device { return f.devices }

// IMEIs returns every device identity, for provisioning.
func (f *Fleet) IMEIs() []jtid.IMEI {
	out := make([]jtid.IMEI, 0, len(f.devices))
	for _, d := range f.devices {
		out = append(out, d.cfg.IMEI)
	}
	return out
}

// Stats returns the shared counters.
func (f *Fleet) Stats() *Stats { return &f.stats }

// Run connects every device and blocks until ctx is cancelled.
func (f *Fleet) Run(ctx context.Context, addr string) {
	rate := f.cfg.RampRate
	if rate <= 0 {
		rate = len(f.devices)
	}
	interval := time.Second / time.Duration(rate)

	var wg sync.WaitGroup
	for i, d := range f.devices {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		default:
		}

		if i > 0 && interval > 0 {
			timer := time.NewTimer(interval)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				wg.Wait()
				return
			}
		}

		wg.Add(1)
		go func(d *Device) {
			defer wg.Done()
			// A device that fails is counted, not fatal: a fleet run must
			// report how many succeeded rather than abort on the first
			// refused connection.
			_ = d.Run(ctx, addr)
		}(d)
	}
	wg.Wait()
}

// Summary is the machine-readable result of a run.
//
// Pass and fail are evaluated by a program against these numbers. A load run
// whose outcome depends on someone reading a graph is a load run without a
// result.
type Summary struct {
	Devices        int    `json:"devices"`
	Connected      uint64 `json:"connected"`
	Registered     uint64 `json:"registered"`
	Authenticated  uint64 `json:"authenticated"`
	LocationsSent  uint64 `json:"locations_sent"`
	HeartbeatsSent uint64 `json:"heartbeats_sent"`
	AlarmsSent     uint64 `json:"alarms_sent"`
	FramesReceived uint64 `json:"frames_received"`
	Errors         uint64 `json:"errors"`
	AcksUnmatched  uint64 `json:"acks_unmatched"`

	// AckLatency is the platform round trip and ConnectLatency is dial through
	// authentication. Durations are nanoseconds, so the report is arithmetic
	// rather than a string something else has to parse.
	AckLatency     Snapshot `json:"ack_latency"`
	ConnectLatency Snapshot `json:"connect_latency"`
}

// Summary snapshots the counters.
func (f *Fleet) Summary() Summary {
	return Summary{
		Devices:        len(f.devices),
		Connected:      f.stats.Connected.Load(),
		Registered:     f.stats.Registered.Load(),
		Authenticated:  f.stats.Authenticated.Load(),
		LocationsSent:  f.stats.LocationsSent.Load(),
		HeartbeatsSent: f.stats.HeartbeatsSent.Load(),
		AlarmsSent:     f.stats.AlarmsSent.Load(),
		FramesReceived: f.stats.FramesReceived.Load(),
		Errors:         f.stats.Errors.Load(),
		AcksUnmatched:  f.stats.AcksUnmatched.Load(),
		AckLatency:     f.stats.AckLatency.Snapshot(),
		ConnectLatency: f.stats.ConnectLatency.Snapshot(),
	}
}

// DelhiRing is a short closed route through Delhi, so that a local run shows
// vehicles that actually move rather than a random walk.
func DelhiRing() []Position {
	pts := []struct{ lat, lon float64 }{
		{28.6139, 77.2090},
		{28.6280, 77.2185},
		{28.6350, 77.2250},
		{28.6420, 77.2190},
		{28.6390, 77.2080},
		{28.6300, 77.1990},
		{28.6210, 77.1950},
		{28.6150, 77.2010},
	}
	out := make([]Position, 0, len(pts))
	for i, p := range pts {
		out = append(out, Position{
			Lat: p.lat, Lon: p.lon, Altitude: 216,
			SpeedKPH: 30 + float64(i%4)*8,
			Heading:  uint16((i * 45) % 360),
		})
	}
	return out
}

func rotate(route []Position, by int) []Position {
	if len(route) == 0 {
		return nil
	}
	out := make([]Position, len(route))
	for i := range route {
		out[i] = route[(i+by)%len(route)]
	}
	return out
}
