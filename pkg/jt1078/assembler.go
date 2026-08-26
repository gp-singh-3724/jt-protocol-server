package jt1078

import (
	"bytes"
	"errors"
	"fmt"
)

// Reader splits a byte stream into media packets.
//
// It resynchronises on the frame marker, which is the only recovery available
// on this transport: unlike JT/T 808 there are no delimiters, so a stream that
// loses alignment can only be recovered by scanning for the next marker.
//
// A Reader is not safe for concurrent use; one read goroutine owns each.
type Reader struct {
	// MaxBuffered bounds bytes held for a partial packet. Zero uses a default
	// sized for the largest legal packet.
	MaxBuffered int

	buf   []byte
	stats ReaderStats
}

// ReaderStats counts what a Reader has seen.
type ReaderStats struct {
	// Packets counts packets successfully decoded.
	Packets uint64
	// Discarded counts bytes skipped while resynchronising.
	Discarded uint64
	// Resyncs counts how often alignment was lost.
	Resyncs uint64
}

// DefaultMaxBuffered is a packet's worst case: the largest header plus the
// largest payload, with room to spare.
const DefaultMaxBuffered = HeaderLenVideo + MaxBodyLen + 64

// NewReader returns a Reader.
func NewReader(maxBuffered int) *Reader {
	if maxBuffered <= 0 {
		maxBuffered = DefaultMaxBuffered
	}
	return &Reader{MaxBuffered: maxBuffered}
}

// Stats returns a snapshot.
func (r *Reader) Stats() ReaderStats { return r.stats }

// Buffered reports the bytes held for a partial packet.
func (r *Reader) Buffered() int { return len(r.buf) }

// Feed consumes b and returns the packets it completed.
func (r *Reader) Feed(b []byte) ([]*Packet, error) {
	r.buf = append(r.buf, b...)

	var out []*Packet
	for {
		// Align on the marker, discarding anything before it.
		idx := bytes.Index(r.buf, Magic[:])
		if idx < 0 {
			// Keep only enough to recognise a marker split across reads.
			if len(r.buf) > len(Magic)-1 {
				drop := len(r.buf) - (len(Magic) - 1)
				//nolint:gosec // G115: drop is a slice length, never negative
				r.stats.Discarded += uint64(drop)
				r.buf = append(r.buf[:0], r.buf[drop:]...)
			}
			return out, nil
		}
		if idx > 0 {
			r.stats.Discarded += uint64(idx)
			r.stats.Resyncs++
			r.buf = append(r.buf[:0], r.buf[idx:]...)
		}

		pkt, n, err := Decode(r.buf)
		if err != nil {
			if errors.Is(err, ErrShortPacket) {
				// Wait for more bytes, unless the buffer has grown past what
				// any legal packet needs — that means the length field lied.
				if len(r.buf) > r.MaxBuffered {
					r.stats.Discarded += uint64(len(r.buf))
					r.stats.Resyncs++
					r.buf = r.buf[:0]
					return out, fmt.Errorf("jt1078: buffered %d bytes without a complete packet", r.MaxBuffered)
				}
				return out, nil
			}
			// A corrupt packet: skip its marker and look for the next one.
			r.stats.Discarded += uint64(len(Magic))
			r.stats.Resyncs++
			r.buf = append(r.buf[:0], r.buf[len(Magic):]...)
			return out, err
		}

		r.buf = append(r.buf[:0], r.buf[n:]...)
		r.stats.Packets++
		out = append(out, pkt)
	}
}

// Reset discards buffered bytes.
func (r *Reader) Reset() { r.buf = r.buf[:0] }

// Frame is a complete media frame reassembled from one or more packets.
type Frame struct {
	// SIM identifies the terminal.
	SIM string
	// Channel is the logical camera channel.
	Channel uint8
	// DataType classifies the frame.
	DataType DataType
	// PayloadType identifies the codec.
	PayloadType PayloadType
	// Timestamp is the terminal's millisecond clock reading.
	Timestamp uint64
	// Data is the assembled payload.
	Data []byte
	// Packets counts how many packets made up this frame.
	Packets int
}

// Keyframe reports whether decoding may begin at this frame.
func (f *Frame) Keyframe() bool { return f.DataType == DataVideoI }

// AssemblerLimits bounds an [Assembler].
type AssemblerLimits struct {
	// MaxFrameBytes caps one reassembled frame. A 1080p key frame is large but
	// bounded; anything beyond this is a stream that has lost its way.
	MaxFrameBytes int
	// MaxPendingFrames caps partial frames held across channels.
	MaxPendingFrames int
}

// DefaultAssemblerLimits sizes for 1080p H.264.
var DefaultAssemblerLimits = AssemblerLimits{
	MaxFrameBytes:    2 << 20,
	MaxPendingFrames: 64,
}

// AssemblerStats counts what an Assembler did.
type AssemblerStats struct {
	Frames    uint64
	Dropped   uint64
	Oversized uint64
	// OutOfOrder counts fragments that did not continue the frame in progress.
	OutOfOrder uint64
}

// Assembler joins fragmented packets into frames.
//
// Fragments arrive in order on a TCP stream, so this does not reorder. What it
// does do is bound the damage from a lost or malformed fragment: a frame in
// progress is abandoned rather than being silently concatenated with an
// unrelated one, which would hand a decoder a corrupt frame instead of no
// frame.
type Assembler struct {
	limits  AssemblerLimits
	pending map[assemblyKey]*partialFrame
	stats   AssemblerStats
}

type assemblyKey struct {
	sim     string
	channel uint8
}

type partialFrame struct {
	dataType    DataType
	payloadType PayloadType
	timestamp   uint64
	data        []byte
	packets     int
}

// NewAssembler returns an Assembler.
func NewAssembler(limits AssemblerLimits) *Assembler {
	if limits.MaxFrameBytes <= 0 {
		limits.MaxFrameBytes = DefaultAssemblerLimits.MaxFrameBytes
	}
	if limits.MaxPendingFrames <= 0 {
		limits.MaxPendingFrames = DefaultAssemblerLimits.MaxPendingFrames
	}
	return &Assembler{limits: limits, pending: make(map[assemblyKey]*partialFrame)}
}

// Stats returns a snapshot.
func (a *Assembler) Stats() AssemblerStats { return a.stats }

// Pending reports how many partial frames are held.
func (a *Assembler) Pending() int { return len(a.pending) }

// Bytes reports the total held across partial frames.
func (a *Assembler) Bytes() int {
	var n int
	for _, p := range a.pending {
		n += len(p.data)
	}
	return n
}

// Accept adds a packet. It returns a frame when the packet completes one.
func (a *Assembler) Accept(p *Packet) (*Frame, bool) {
	key := assemblyKey{sim: string(p.SIM), channel: p.Channel}

	if p.Fragment == FragmentWhole {
		delete(a.pending, key)
		a.stats.Frames++
		return &Frame{
			SIM: string(p.SIM), Channel: p.Channel,
			DataType: p.DataType, PayloadType: p.PayloadType,
			Timestamp: p.Timestamp, Data: p.Payload, Packets: 1,
		}, true
	}

	cur, exists := a.pending[key]

	if p.Fragment == FragmentFirst {
		if exists {
			// A new frame started before the previous one ended: the tail was
			// lost. Dropping it is right — concatenating would produce a frame
			// that decodes to garbage rather than failing cleanly.
			a.stats.Dropped++
		}
		if len(a.pending) >= a.limits.MaxPendingFrames && !exists {
			a.stats.Dropped++
			return nil, false
		}
		a.pending[key] = &partialFrame{
			dataType:    p.DataType,
			payloadType: p.PayloadType,
			timestamp:   p.Timestamp,
			data:        append([]byte(nil), p.Payload...),
			packets:     1,
		}
		return nil, false
	}

	if !exists {
		// A continuation with no beginning, which happens after a resync.
		a.stats.OutOfOrder++
		return nil, false
	}

	if len(cur.data)+len(p.Payload) > a.limits.MaxFrameBytes {
		delete(a.pending, key)
		a.stats.Oversized++
		return nil, false
	}
	cur.data = append(cur.data, p.Payload...)
	cur.packets++

	if p.Fragment != FragmentLast {
		return nil, false
	}

	delete(a.pending, key)
	a.stats.Frames++
	return &Frame{
		SIM: key.sim, Channel: key.channel,
		DataType: cur.dataType, PayloadType: cur.payloadType,
		Timestamp: cur.timestamp, Data: cur.data, Packets: cur.packets,
	}, true
}

// Reset drops partial frames for a terminal, called when its stream ends.
func (a *Assembler) Reset(sim string) {
	for k := range a.pending {
		if k.sim == sim {
			delete(a.pending, k)
		}
	}
}
