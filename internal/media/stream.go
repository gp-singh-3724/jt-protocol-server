package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt1078"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// handle serves one media connection.
//
// The terminal identifies itself in the first packet rather than through a
// handshake, so the connection is anonymous until then and is admitted only
// once the identity resolves.
func (r *Relay) handle(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()

	reader := jt1078.NewReader(0)
	assembler := jt1078.NewAssembler(r.cfg.AssemblerLimits)
	buf := make([]byte, r.cfg.ReadBufferSize)

	var (
		session  *Session
		key      StreamKey
		admitted bool
	)
	defer func() {
		if admitted {
			r.endSession(key, conn.RemoteAddr().String())
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-r.stop:
			return
		default:
		}

		if r.cfg.IdleTimeout > 0 {
			_ = conn.SetReadDeadline(time.Now().Add(r.cfg.IdleTimeout))
		}
		n, err := conn.Read(buf)
		if n > 0 {
			packets, ferr := reader.Feed(buf[:n])
			if ferr != nil {
				// A desynchronised stream recovers at the next frame marker,
				// so this is counted rather than fatal.
				r.log.Debug("media framing error", "err", ferr)
			}

			for _, pkt := range packets {
				if !admitted {
					s, k, err := r.admit(pkt, conn.RemoteAddr().String())
					if err != nil {
						r.rejected.Add(1)
						r.log.Warn("media stream refused",
							"reason", err, "remote", conn.RemoteAddr().String())
						return
					}
					session, key, admitted = s, k, true
				}
				if frame, done := assembler.Accept(pkt); done {
					r.deliver(session, frame)
				}
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				r.log.Debug("media read ended", "err", err)
			}
			return
		}
	}
}

// admit resolves a stream's identity and registers it.
func (r *Relay) admit(pkt *jt1078.Packet, remote string) (*Session, StreamKey, error) {
	device, ok := r.registry.Lookup(pkt.SIM)
	if !ok {
		return nil, StreamKey{}, ErrUnknownDevice
	}

	// A codec the browser cannot decode would have to be transcoded, which this
	// relay does not do. Refusing loudly beats streaming something that will
	// render as a black rectangle.
	if r.cfg.RequireBrowserPlayable && !pkt.PayloadType.BrowserPlayable() {
		return nil, StreamKey{}, fmt.Errorf("%w: %s", ErrUnsupportedCodec, pkt.PayloadType)
	}

	key := StreamKey{Device: device, Channel: pkt.Channel}

	r.mu.Lock()
	defer r.mu.Unlock()

	if int64(len(r.sessions)) >= int64(r.cfg.MaxSessions) {
		if _, exists := r.sessions[key]; !exists {
			return nil, StreamKey{}, ErrAtCapacity
		}
	}

	s, exists := r.sessions[key]
	if !exists {
		s = &Session{Key: key, subscribers: make(map[*Subscriber]struct{})}
		r.sessions[key] = s
	}

	s.mu.Lock()
	// A second stream for the same channel replaces the first. That happens
	// when a terminal reconnects before the relay noticed the old socket was
	// gone, and last-writer-wins is the only resolution that converges.
	s.SIM = pkt.SIM
	s.PayloadType = pkt.PayloadType
	s.StartedAt = r.now()
	s.RemoteAddr = remote
	s.mu.Unlock()

	r.live.Add(1)
	r.log.Info("media stream started",
		"channel", key.Channel, "codec", pkt.PayloadType.String(), "remote", remote)
	return s, key, nil
}

// deliver fans a frame out to the stream's subscribers.
func (r *Relay) deliver(s *Session, frame *jt1078.Frame) {
	s.mu.Lock()
	s.frames++
	s.bytes += uint64(len(frame.Data))
	s.lastFrame = r.now()
	if frame.Keyframe() {
		s.keyframes++
	}
	subs := make([]*Subscriber, 0, len(s.subscribers))
	for sub := range s.subscribers {
		subs = append(subs, sub)
	}
	s.mu.Unlock()

	for _, sub := range subs {
		select {
		case sub.ch <- frame:
		case <-sub.done:
			// The viewer detached between the snapshot and this send.
		default:
			// The viewer is not keeping up. Dropping is right for live video:
			// buffering would grow the delay without ever recovering, and a
			// stalled viewer must not slow the stream for everyone else.
			sub.dropped.Add(1)
		}
	}
}

func (r *Relay) endSession(key StreamKey, remote string) {
	r.live.Add(-1)

	r.mu.Lock()
	s, ok := r.sessions[key]
	if !ok {
		r.mu.Unlock()
		return
	}
	s.mu.Lock()
	stats := Stats{Frames: s.frames, Bytes: s.bytes, Keyframes: s.keyframes}
	hasSubscribers := len(s.subscribers) > 0
	// The session is kept while viewers remain attached, so that a terminal
	// reconnecting finds their subscriptions still in place.
	s.StartedAt = time.Time{}
	s.mu.Unlock()
	if !hasSubscribers {
		delete(r.sessions, key)
	}
	r.mu.Unlock()

	r.log.Info("media stream ended",
		"channel", key.Channel, "frames", stats.Frames,
		"bytes", stats.Bytes, "keyframes", stats.Keyframes, "remote", remote)
}

// LiveViewRequest describes what the platform should tell a terminal.
type LiveViewRequest struct {
	// Device is the vehicle to stream.
	Device jtid.CanonicalID
	// Channel is the camera.
	Channel uint8
	// SubStream selects the low-bitrate stream.
	//
	// True by default at every call site that matters: sub-stream is roughly a
	// quarter of main-stream bandwidth, and egress is the dominant cost in the
	// system. Main stream is an explicit, quota'd choice.
	SubStream bool
}

// Allocate returns the address a terminal should be told to connect to, and
// subscribes the caller to the resulting stream.
//
// Returning the subscription here rather than making the caller subscribe
// separately closes a race: a terminal can connect and deliver its first
// keyframe before a caller that subscribed afterwards would have been attached.
func (r *Relay) Allocate(req LiveViewRequest) (addr string, sub *Subscriber) {
	key := StreamKey{Device: req.Device, Channel: req.Channel}
	sub = r.Subscribe(key)
	if r.listener != nil {
		addr = r.listener.Addr().String()
	} else {
		addr = r.cfg.Addr
	}
	return addr, sub
}
