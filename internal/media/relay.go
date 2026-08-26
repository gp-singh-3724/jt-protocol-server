// Package media terminates JT/T 1078 media connections and fans frames out to
// viewers.
//
// The relay transmuxes and never transcodes. That is what keeps its capacity
// bounded by network interface rather than by CPU, and it is why H.265 is
// refused for live sessions: re-encoding thousands of concurrent streams would
// need a GPU fleet costing far more than the bandwidth it saved. See ADR-0013.
//
// It shares no database with the control plane and is addressed only by the
// address handed to a terminal in 0x9101, which is what makes it relocatable —
// including onto entirely different infrastructure when egress economics demand
// it. See docs/03-capacity/egress-economics.md.
package media

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt1078"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Relay errors.
var (
	// ErrUnknownDevice means the media identifier is not provisioned.
	//
	// Refusing is deliberate: guessing which vehicle a stream belongs to is how
	// one vehicle's video reaches a viewer who asked for another.
	ErrUnknownDevice = errors.New("media: stream from an unprovisioned identifier")
	// ErrUnsupportedCodec means the terminal offered a codec no browser can
	// decode without transcoding.
	ErrUnsupportedCodec = errors.New("media: codec cannot be delivered without transcoding")
	// ErrAtCapacity means the relay is already carrying its configured maximum.
	ErrAtCapacity = errors.New("media: relay at capacity")
)

// Config parameterises a Relay.
type Config struct {
	// Addr is the listen address terminals are pointed at.
	Addr string
	// MaxSessions caps concurrent streams. Reaching it refuses new streams
	// rather than degrading the ones already flowing.
	MaxSessions int
	// IdleTimeout closes a stream that has gone quiet.
	IdleTimeout time.Duration
	// ReadBufferSize sizes the per-connection read buffer.
	ReadBufferSize int
	// SubscriberQueue bounds frames buffered per viewer. A viewer that cannot
	// keep up is dropped from rather than allowed to stall the stream: video
	// is realtime, and a backlog is worse than a gap.
	SubscriberQueue int
	// AssemblerLimits bounds frame reassembly.
	AssemblerLimits jt1078.AssemblerLimits
	// RequireBrowserPlayable refuses codecs that would need transcoding.
	RequireBrowserPlayable bool
}

// DefaultConfig returns a relay sized for one node.
func DefaultConfig() Config {
	return Config{
		Addr:                   ":7800",
		MaxSessions:            500,
		IdleTimeout:            30 * time.Second,
		ReadBufferSize:         16 << 10,
		SubscriberQueue:        64,
		AssemblerLimits:        jt1078.DefaultAssemblerLimits,
		RequireBrowserPlayable: true,
	}
}

// StreamKey identifies one channel of one device.
type StreamKey struct {
	Device  jtid.CanonicalID
	Channel uint8
}

func (k StreamKey) String() string { return fmt.Sprintf("%s/ch%d", k.Device, k.Channel) }

// Subscriber receives assembled frames.
//
// Frames are delivered on a bounded channel. A subscriber that stops draining
// loses frames rather than accumulating them: this is live video, and a viewer
// falling behind should see a gap, not a growing delay.
//
// The frame channel is deliberately never closed. Closing it would race with a
// concurrent delivery — the relay snapshots subscribers under lock and sends
// outside it, so a send can always be in flight when a viewer detaches, and
// sending on a closed channel panics. Termination is signalled by Done instead,
// which is safe to close because only Close writes to it.
type Subscriber struct {
	// Frames delivers assembled frames until the subscription ends.
	Frames <-chan *jt1078.Frame

	key     StreamKey
	ch      chan *jt1078.Frame
	done    chan struct{}
	relay   *Relay
	once    sync.Once
	dropped atomic.Uint64
}

// Done is closed when the subscription ends. Consumers select on it alongside
// Frames rather than relying on a channel close.
func (s *Subscriber) Done() <-chan struct{} { return s.done }

// Dropped reports how many frames this subscriber missed by falling behind.
func (s *Subscriber) Dropped() uint64 { return s.dropped.Load() }

// Close ends the subscription. It is safe to call more than once, and safe to
// call while a delivery is in flight.
func (s *Subscriber) Close() {
	s.once.Do(func() {
		s.relay.unsubscribe(s)
		close(s.done)
	})
}

// Session is one live media stream.
type Session struct {
	Key         StreamKey
	SIM         jtid.SIM1078
	PayloadType jt1078.PayloadType
	StartedAt   time.Time
	RemoteAddr  string

	mu          sync.RWMutex
	lastFrame   time.Time
	frames      uint64
	bytes       uint64
	keyframes   uint64
	subscribers map[*Subscriber]struct{}
}

// Stats snapshots a session's counters.
type Stats struct {
	Frames      uint64
	Bytes       uint64
	Keyframes   uint64
	Subscribers int
	LastFrame   time.Time
}

// Stats returns a snapshot.
func (s *Session) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return Stats{
		Frames: s.frames, Bytes: s.bytes, Keyframes: s.keyframes,
		Subscribers: len(s.subscribers), LastFrame: s.lastFrame,
	}
}

// Relay accepts media connections and fans frames out.
type Relay struct {
	cfg      Config
	registry *jtid.Registry
	log      *slog.Logger
	now      func() time.Time

	listener net.Listener

	mu       sync.RWMutex
	sessions map[StreamKey]*Session

	live     atomic.Int64
	refused  atomic.Uint64
	rejected atomic.Uint64

	wg       sync.WaitGroup
	stopOnce sync.Once
	stop     chan struct{}
}

// New constructs a Relay.
//
// The registry is required. A media identifier is twelve digits and cannot be
// derived from a fifteen-digit IMEI, so resolving one is a provisioning lookup;
// without it the relay would have to guess, and guessing misroutes video.
func New(cfg Config, registry *jtid.Registry, log *slog.Logger) (*Relay, error) {
	if registry == nil {
		return nil, errors.New("media: an identity registry is required")
	}
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = DefaultConfig().MaxSessions
	}
	if cfg.ReadBufferSize <= 0 {
		cfg.ReadBufferSize = DefaultConfig().ReadBufferSize
	}
	if cfg.SubscriberQueue <= 0 {
		cfg.SubscriberQueue = DefaultConfig().SubscriberQueue
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = DefaultConfig().IdleTimeout
	}
	if log == nil {
		log = slog.Default()
	}
	return &Relay{
		cfg: cfg, registry: registry, log: log, now: time.Now,
		sessions: make(map[StreamKey]*Session),
		stop:     make(chan struct{}),
	}, nil
}

// Addr returns the bound address, valid after Listen.
func (r *Relay) Addr() net.Addr {
	if r.listener == nil {
		return nil
	}
	return r.listener.Addr()
}

// Live reports the number of active streams.
func (r *Relay) Live() int64 { return r.live.Load() }

// Refused reports streams turned away at capacity.
func (r *Relay) Refused() uint64 { return r.refused.Load() }

// Rejected reports streams closed for an unprovisioned identity or an
// undeliverable codec.
func (r *Relay) Rejected() uint64 { return r.rejected.Load() }

// Sessions returns the active streams.
func (r *Relay) Sessions() []*Session {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		out = append(out, s)
	}
	return out
}

// Session returns one active stream.
func (r *Relay) Session(key StreamKey) (*Session, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.sessions[key]
	return s, ok
}

// Listen binds the configured address.
func (r *Relay) Listen(ctx context.Context) error {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", r.cfg.Addr)
	if err != nil {
		return fmt.Errorf("media listen %s: %w", r.cfg.Addr, err)
	}
	r.listener = ln
	return nil
}

// Serve accepts media connections until ctx is cancelled.
func (r *Relay) Serve(ctx context.Context) error {
	if r.listener == nil {
		if err := r.Listen(ctx); err != nil {
			return err
		}
	}
	r.log.Info("media relay listening", "addr", r.listener.Addr().String())

	for {
		conn, err := r.listener.Accept()
		if err != nil {
			select {
			case <-r.stop:
				return nil
			case <-ctx.Done():
				return nil
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			r.log.Warn("media accept failed", "err", err)
			continue
		}

		if r.live.Load() >= int64(r.cfg.MaxSessions) {
			r.refused.Add(1)
			_ = conn.Close()
			continue
		}

		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			r.handle(ctx, conn)
		}()
	}
}

// Close stops accepting and waits for active streams to finish.
func (r *Relay) Close(ctx context.Context) error {
	r.stopOnce.Do(func() { close(r.stop) })
	if r.listener != nil {
		_ = r.listener.Close()
	}

	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("media: %d streams still active at deadline", r.live.Load())
	}
}

// Subscribe attaches a viewer to a stream.
//
// The stream need not exist yet: subscribing before the terminal connects is
// the normal order, since the platform tells the device where to connect only
// after a viewer has asked for it.
func (r *Relay) Subscribe(key StreamKey) *Subscriber {
	ch := make(chan *jt1078.Frame, r.cfg.SubscriberQueue)
	sub := &Subscriber{
		Frames: ch, key: key, ch: ch,
		done:  make(chan struct{}),
		relay: r,
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[key]
	if !ok {
		s = &Session{Key: key, subscribers: make(map[*Subscriber]struct{})}
		r.sessions[key] = s
	}
	s.mu.Lock()
	s.subscribers[sub] = struct{}{}
	s.mu.Unlock()
	return sub
}

func (r *Relay) unsubscribe(sub *Subscriber) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[sub.key]
	if !ok {
		return
	}
	s.mu.Lock()
	delete(s.subscribers, sub)
	empty := len(s.subscribers) == 0 && s.StartedAt.IsZero()
	s.mu.Unlock()

	// A placeholder session created by a subscription that never received a
	// stream is removed, so an abandoned viewer does not leave an entry behind.
	if empty {
		delete(r.sessions, sub.key)
	}
}
