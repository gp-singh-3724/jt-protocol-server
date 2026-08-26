// Package wirelog records raw frames so that firmware behaviour can be studied
// after the fact.
//
// This is the highest-value operational tooling in the system and it is cheap.
// A quirk that was not recorded cannot be reproduced, and a truck in another
// state cannot be asked to send the frame again. Captures promoted into
// testdata/capture/ become both regression fixtures and fuzz seeds, so every
// recording compounds.
package wirelog

import (
	"encoding/hex"
	"encoding/json"
	"hash/maphash"
	"io"
	"sync"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Entry is one recorded frame.
type Entry struct {
	At      time.Time `json:"at"`
	Device  string    `json:"device"`
	Inbound bool      `json:"inbound"`
	Hex     string    `json:"hex"`
}

// Config parameterises a Logger.
type Config struct {
	// SampleRate is the fraction of devices recorded, from 0 to 1. Sampling is
	// per device rather than per frame so that a sampled device yields a whole
	// coherent conversation rather than scattered frames.
	SampleRate float64
	// MaxFrameBytes truncates long payloads. A snapshot upload is not worth
	// storing in full to learn how its header is shaped.
	MaxFrameBytes int
	// Devices, when non-empty, records exactly these devices regardless of the
	// sample rate. This is what the console's per-device wire tap sets.
	Devices map[jtid.DeviceID808]bool
}

// DefaultConfig samples one device in a hundred.
func DefaultConfig() Config {
	return Config{SampleRate: 0.01, MaxFrameBytes: 512}
}

// Logger writes sampled frames as JSON lines.
//
// Writes are serialised through a mutex. At the sampled volume this is nowhere
// near a bottleneck, and it keeps the type usable from every connection
// goroutine without further coordination.
type Logger struct {
	cfg  Config
	seed maphash.Seed

	mu  sync.Mutex
	w   io.Writer
	enc *json.Encoder

	recorded uint64
	skipped  uint64
	// tapped holds explicitly requested devices, which expire so that a
	// forgotten tap cannot quietly record forever.
	tapped map[jtid.DeviceID808]time.Time
}

// New returns a Logger writing to w.
func New(w io.Writer, cfg Config) *Logger {
	if cfg.MaxFrameBytes <= 0 {
		cfg.MaxFrameBytes = DefaultConfig().MaxFrameBytes
	}
	return &Logger{
		cfg:    cfg,
		seed:   maphash.MakeSeed(),
		w:      w,
		enc:    json.NewEncoder(w),
		tapped: make(map[jtid.DeviceID808]time.Time),
	}
}

// Tap records one device in full until the deadline, regardless of sampling.
//
// The console uses this for its live wire view. Taps are bounded and expiring
// by construction: an unbounded tap across the fleet would be a way to melt the
// gateway from its own admin interface.
func (l *Logger) Tap(device jtid.DeviceID808, until time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tapped[device] = until
}

// Untap stops recording a device early.
func (l *Logger) Untap(device jtid.DeviceID808) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.tapped, device)
}

// Record implements [gateway.WireLogger].
func (l *Logger) Record(device jtid.DeviceID808, inbound bool, frame []byte, at time.Time) {
	if !l.shouldRecord(device, at) {
		l.mu.Lock()
		l.skipped++
		l.mu.Unlock()
		return
	}

	if len(frame) > l.cfg.MaxFrameBytes {
		frame = frame[:l.cfg.MaxFrameBytes]
	}
	entry := Entry{
		At:      at.UTC(),
		Device:  string(device),
		Inbound: inbound,
		Hex:     hex.EncodeToString(frame),
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.enc.Encode(entry); err != nil {
		return
	}
	l.recorded++
}

func (l *Logger) shouldRecord(device jtid.DeviceID808, now time.Time) bool {
	l.mu.Lock()
	until, tapped := l.tapped[device]
	if tapped && now.After(until) {
		delete(l.tapped, device)
		tapped = false
	}
	l.mu.Unlock()

	if tapped {
		return true
	}
	if l.cfg.Devices[device] {
		return true
	}
	if l.cfg.SampleRate <= 0 {
		return false
	}
	if l.cfg.SampleRate >= 1 {
		return true
	}
	// Hashing the identity rather than rolling a die per frame keeps a device
	// either wholly in or wholly out of the sample, which is what makes a
	// recording a usable conversation.
	h := maphash.String(l.seed, string(device))
	return float64(h%1_000_000)/1_000_000 < l.cfg.SampleRate
}

// Stats reports how many frames were recorded and skipped.
func (l *Logger) Stats() (recorded, skipped uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.recorded, l.skipped
}
