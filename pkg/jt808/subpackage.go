package jt808

import (
	"errors"
	"fmt"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Reassembly errors. Callers branch on these to classify a decode failure, so
// they are part of the API.
var (
	// ErrFragmentBudget means accepting a fragment would exceed a configured
	// limit. It is the expected outcome for a hostile or broken terminal, not
	// an exceptional one.
	ErrFragmentBudget = errors.New("jt808: sub-package budget exceeded")
	// ErrFragmentConflict means a fragment disagrees with the message already
	// in progress — a different part count, or different content for a part
	// already held.
	ErrFragmentConflict = errors.New("jt808: sub-package conflicts with one already received")
	// ErrNotSubpackage means Accept was given a frame with no sub-package flag.
	ErrNotSubpackage = errors.New("jt808: frame is not a sub-package")
)

// Limits bounds a [Reassembler]. Every field must be set; a zero value is
// rejected by [NewReassembler] rather than silently defaulted, because a
// forgotten limit here is a memory-exhaustion vector across the whole fleet.
type Limits struct {
	// MaxPartsPerMessage caps the declared part count. The wire field is 16
	// bits, so a terminal may legally claim 65,535 parts; a real message needs
	// a small fraction of that.
	MaxPartsPerMessage int
	// MaxBytesPerMessage caps one reassembled message.
	MaxBytesPerMessage int
	// MaxPendingPerSession caps concurrent incomplete messages for one device.
	MaxPendingPerSession int
	// MaxBytesGlobal caps bytes held across every session.
	//
	// This is the limit that actually matters. Per-session limits multiplied by
	// a hundred thousand sessions still add up to hundreds of gigabytes.
	MaxBytesGlobal int64
	// TTL is how long an incomplete message is held. Terminals that send part
	// one and vanish are common, and 0x8003 retransmission requests are not
	// universally honoured, so expiry is the only reliable reclaim path.
	TTL time.Duration
}

// DefaultLimits is a starting point sized for this fleet. Tune against
// docs/03-capacity/ once real traffic is observed.
var DefaultLimits = Limits{
	MaxPartsPerMessage:   256,
	MaxBytesPerMessage:   1 << 20,
	MaxPendingPerSession: 4,
	MaxBytesGlobal:       256 << 20,
	TTL:                  30 * time.Second,
}

func (l Limits) validate() error {
	switch {
	case l.MaxPartsPerMessage <= 0:
		return errors.New("jt808: Limits.MaxPartsPerMessage must be positive")
	case l.MaxBytesPerMessage <= 0:
		return errors.New("jt808: Limits.MaxBytesPerMessage must be positive")
	case l.MaxPendingPerSession <= 0:
		return errors.New("jt808: Limits.MaxPendingPerSession must be positive")
	case l.MaxBytesGlobal <= 0:
		return errors.New("jt808: Limits.MaxBytesGlobal must be positive")
	case l.TTL <= 0:
		return errors.New("jt808: Limits.TTL must be positive")
	}
	return nil
}

// key identifies one in-progress message. The serial is the sender's counter
// for the *first* part, which every part of a split message repeats.
type key struct {
	device jtid.DeviceID808
	serial uint16
}

type pending struct {
	total    uint16
	parts    [][]byte
	held     int
	bytes    int
	deadline time.Time
}

// ReassemblerStats counts what a [Reassembler] has done. These feed the
// jt_subpackage_* metric family.
type ReassemblerStats struct {
	// Completed counts messages reassembled in full.
	Completed uint64
	// Expired counts messages dropped at TTL.
	Expired uint64
	// Rejected counts fragments refused for exceeding a limit or conflicting.
	Rejected uint64
	// Duplicates counts fragments already held, with identical content.
	Duplicates uint64
}

// Reassembler joins sub-packaged messages.
//
// It holds no clock of its own: every method takes the current time. That keeps
// the type pure and lets tests advance time directly instead of sleeping.
//
// A Reassembler is not safe for concurrent use. In the gateway each read
// goroutine owns one, or a single owner serialises access.
type Reassembler struct {
	limits Limits
	byKey  map[key]*pending
	// perSession counts in-progress messages per device so that one talkative
	// terminal cannot occupy every slot.
	perSession map[jtid.DeviceID808]int
	bytes      int64
	stats      ReassemblerStats
}

// NewReassembler returns a Reassembler bounded by limits.
func NewReassembler(limits Limits) (*Reassembler, error) {
	if err := limits.validate(); err != nil {
		return nil, err
	}
	return &Reassembler{
		limits:     limits,
		byKey:      make(map[key]*pending),
		perSession: make(map[jtid.DeviceID808]int),
	}, nil
}

// Stats returns a snapshot of the counters.
func (r *Reassembler) Stats() ReassemblerStats { return r.stats }

// Bytes reports the total held across every session. It never exceeds
// Limits.MaxBytesGlobal, which is the invariant fuzzing asserts.
func (r *Reassembler) Bytes() int64 { return r.bytes }

// Pending reports the number of incomplete messages held.
func (r *Reassembler) Pending() int { return len(r.byKey) }

// Accept adds one fragment. When the fragment completes a message, Accept
// returns the joined body and true; otherwise it returns nil and false.
//
// The returned body is owned by the caller and does not alias the input.
func (r *Reassembler) Accept(h Header, body []byte, now time.Time) ([]byte, bool, error) {
	if !h.Subpackage {
		return nil, false, ErrNotSubpackage
	}
	r.Expire(now)

	if int(h.Total) > r.limits.MaxPartsPerMessage {
		r.stats.Rejected++
		return nil, false, fmt.Errorf("%w: %d parts declared, limit %d",
			ErrFragmentBudget, h.Total, r.limits.MaxPartsPerMessage)
	}

	k := key{device: h.DeviceID, serial: h.Serial}
	p, exists := r.byKey[k]
	if !exists {
		if r.perSession[h.DeviceID] >= r.limits.MaxPendingPerSession {
			r.stats.Rejected++
			return nil, false, fmt.Errorf("%w: %d messages already pending for %s",
				ErrFragmentBudget, r.perSession[h.DeviceID], h.DeviceID)
		}
		p = &pending{
			total:    h.Total,
			parts:    make([][]byte, h.Total),
			deadline: now.Add(r.limits.TTL),
		}
		r.byKey[k] = p
		r.perSession[h.DeviceID]++
	}

	if p.total != h.Total {
		r.drop(k, h.DeviceID)
		r.stats.Rejected++
		return nil, false, fmt.Errorf("%w: part count changed from %d to %d",
			ErrFragmentConflict, p.total, h.Total)
	}

	idx := int(h.Index) - 1
	if idx < 0 || idx >= len(p.parts) {
		r.stats.Rejected++
		return nil, false, fmt.Errorf("%w: index %d outside 1..%d",
			ErrFragmentConflict, h.Index, p.total)
	}

	if p.parts[idx] != nil {
		// A duplicate with identical content is ordinary retransmission. One
		// with different content is a terminal contradicting itself, which
		// must not be resolved by silently preferring either version.
		if !bytesEqual(p.parts[idx], body) {
			r.drop(k, h.DeviceID)
			r.stats.Rejected++
			return nil, false, fmt.Errorf("%w: part %d resent with different content",
				ErrFragmentConflict, h.Index)
		}
		r.stats.Duplicates++
		return nil, false, nil
	}

	if p.bytes+len(body) > r.limits.MaxBytesPerMessage {
		r.drop(k, h.DeviceID)
		r.stats.Rejected++
		return nil, false, fmt.Errorf("%w: message would reach %d bytes, limit %d",
			ErrFragmentBudget, p.bytes+len(body), r.limits.MaxBytesPerMessage)
	}
	if r.bytes+int64(len(body)) > r.limits.MaxBytesGlobal {
		r.stats.Rejected++
		return nil, false, fmt.Errorf("%w: global budget %d bytes would be exceeded",
			ErrFragmentBudget, r.limits.MaxBytesGlobal)
	}

	part := make([]byte, len(body))
	copy(part, body)
	p.parts[idx] = part
	p.held++
	p.bytes += len(part)
	r.bytes += int64(len(part))

	if p.held < int(p.total) {
		return nil, false, nil
	}

	out := make([]byte, 0, p.bytes)
	for _, part := range p.parts {
		out = append(out, part...)
	}
	r.drop(k, h.DeviceID)
	r.stats.Completed++
	return out, true, nil
}

// Missing reports the 1-based indices still outstanding for a message, which is
// what a 0x8003 retransmission request carries. It returns nil when nothing is
// pending under that key.
func (r *Reassembler) Missing(device jtid.DeviceID808, serial uint16) []uint16 {
	p, ok := r.byKey[key{device: device, serial: serial}]
	if !ok {
		return nil
	}
	var out []uint16
	for i, part := range p.parts {
		if part == nil {
			out = append(out, uint16(i+1))
		}
	}
	return out
}

// Expire drops messages past their deadline and returns how many went.
//
// This is a linear sweep, which is adequate while Pending stays small. If
// pending counts grow into the thousands, replace it with a heap keyed by
// deadline — an O(n) sweep per fragment across 100k sessions would not hold.
func (r *Reassembler) Expire(now time.Time) int {
	var n int
	for k, p := range r.byKey {
		if now.Before(p.deadline) {
			continue
		}
		r.drop(k, k.device)
		r.stats.Expired++
		n++
	}
	return n
}

// Reset drops everything held for a device. The gateway calls this when a
// connection closes, so that a disconnect reclaims immediately rather than
// waiting out the TTL.
func (r *Reassembler) Reset(device jtid.DeviceID808) {
	for k := range r.byKey {
		if k.device == device {
			r.drop(k, device)
		}
	}
}

func (r *Reassembler) drop(k key, device jtid.DeviceID808) {
	p, ok := r.byKey[k]
	if !ok {
		return
	}
	r.bytes -= int64(p.bytes)
	delete(r.byKey, k)
	if n := r.perSession[device] - 1; n > 0 {
		r.perSession[device] = n
	} else {
		delete(r.perSession, device)
	}
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
