package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway/session"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Config parameterises a Server.
type Config struct {
	// Addr is the listen address.
	Addr string
	// GatewayID identifies this instance. It is generated at startup rather
	// than assigned by an orchestrator, which is what keeps the gateway
	// deployable on ECS, Kubernetes, or a bare VM without code changes.
	GatewayID string
	// MaxConns caps concurrent connections. Reaching it sheds new connections
	// rather than degrading the ones already established.
	MaxConns int
	// AcceptRate caps new connections per second. This is the defence against
	// a reconnect storm: when an instance dies, its whole share of the fleet
	// tries to reconnect at once.
	AcceptRate int
	// MaxFrameSize bounds a single frame's escaped bytes.
	MaxFrameSize int
	// WriteTimeout bounds a single socket write.
	WriteTimeout time.Duration
	// DrainGrace is how long a draining session may finish in-flight work.
	DrainGrace time.Duration
	// ShutdownTimeout bounds the whole shutdown sequence. It must be under the
	// platform's termination grace period.
	ShutdownTimeout time.Duration
	// KeepAlive is the TCP keep-alive interval on accepted sockets.
	KeepAlive time.Duration
	// CloseJitter spreads forced closes during drain. Closing 12,500 sockets in
	// the same instant guarantees the reconnect storm it is trying to avoid.
	CloseJitter time.Duration
	// Session configures the state machine.
	Session session.Config
	// Codec configures decoding.
	Codec jt808.Options
	// ReassemblyLimits bounds sub-package buffering.
	ReassemblyLimits jt808.Limits
}

// DefaultConfig is sized for roughly 12,500 connections per instance.
func DefaultConfig() Config {
	return Config{
		Addr:             ":7611",
		MaxConns:         12500,
		AcceptRate:       500,
		MaxFrameSize:     jt808.DefaultMaxFrameSize,
		WriteTimeout:     10 * time.Second,
		KeepAlive:        60 * time.Second,
		DrainGrace:       30 * time.Second,
		ShutdownTimeout:  25 * time.Second,
		CloseJitter:      5 * time.Second,
		Session:          session.DefaultConfig,
		Codec:            jt808.Options{Version: jt808.VersionAuto},
		ReassemblyLimits: jt808.DefaultLimits,
	}
}

// Server accepts terminal connections.
type Server struct {
	cfg     Config
	id      string
	log     *slog.Logger
	metrics *Metrics

	provisioner Provisioner
	registry    Registry
	publisher   Publisher
	commands    CommandSink
	wirelog     WireLogger
	announcer   AttachmentAnnouncer

	// nowFn is indirected only so tests can pin ingest timestamps. Production
	// code uses time.Now; there is deliberately no Clock interface, because
	// testing/synctest handles the timer cases without one.
	nowFn func() time.Time

	listener net.Listener
	admit    chan struct{}

	mu    sync.RWMutex
	conns map[jtid.CanonicalID]*Conn
	// live counts every accepted connection, including ones that have not yet
	// authenticated and so have no canonical identity.
	live atomic.Int64

	drainOnce sync.Once
	draining  chan struct{}
	wg        sync.WaitGroup
}

// Options bundles a Server's dependencies.
type Options struct {
	Provisioner Provisioner
	Registry    Registry
	Publisher   Publisher
	Commands    CommandSink
	WireLog     WireLogger
	// Announcer registers attachment manifests. Without one, an
	// active-safety alarm is still published and its files have nowhere to go.
	Announcer AttachmentAnnouncer
	Logger    *slog.Logger
	Metrics   *Metrics
	Now       func() time.Time
}

// NewServer constructs a Server. Provisioner, Registry and Publisher are
// required: a gateway without provisioning would accept unknown devices, one
// without a registry could not be addressed, and one without a publisher would
// silently discard everything it decoded.
func NewServer(cfg Config, opts Options) (*Server, error) {
	switch {
	case opts.Provisioner == nil:
		return nil, errors.New("gateway: Provisioner is required")
	case opts.Registry == nil:
		return nil, errors.New("gateway: Registry is required")
	case opts.Publisher == nil:
		return nil, errors.New("gateway: Publisher is required")
	}

	if cfg.MaxConns <= 0 {
		cfg.MaxConns = DefaultConfig().MaxConns
	}
	if cfg.AcceptRate <= 0 {
		cfg.AcceptRate = DefaultConfig().AcceptRate
	}
	if cfg.ShutdownTimeout <= 0 {
		cfg.ShutdownTimeout = DefaultConfig().ShutdownTimeout
	}

	id := cfg.GatewayID
	if id == "" {
		id = generateID()
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	metrics := opts.Metrics
	if metrics == nil {
		metrics = NewMetrics()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}

	return &Server{
		cfg:         cfg,
		id:          id,
		log:         log.With("gateway", id),
		metrics:     metrics,
		provisioner: opts.Provisioner,
		registry:    opts.Registry,
		publisher:   opts.Publisher,
		commands:    opts.Commands,
		wirelog:     opts.WireLog,
		announcer:   opts.Announcer,
		nowFn:       now,
		admit:       make(chan struct{}, cfg.MaxConns),
		conns:       make(map[jtid.CanonicalID]*Conn),
		draining:    make(chan struct{}),
	}, nil
}

// ID returns this instance's self-assigned identifier. Commands are routed to
// it by looking up a device in the registry and addressing this identifier.
func (s *Server) ID() string { return s.id }

func (s *Server) now() time.Time { return s.nowFn() }

// Live reports the number of accepted connections, authenticated or not.
func (s *Server) Live() int64 { return s.live.Load() }

// Addr returns the bound address, valid after Listen.
func (s *Server) Addr() net.Addr {
	if s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

// Listen binds the configured address without accepting yet, so that a caller
// can learn the port before traffic starts.
//
// Keep-alive is enabled on accepted sockets. Without it a connection whose
// far end vanished — a tunnel dropping, a truck entering a dead zone — stays
// open indefinitely from our side, holding a slot and a session entry while
// the terminal has long since gone. The idle timer is the other half of that
// defence; this is the half the kernel can enforce.
func (s *Server) Listen(ctx context.Context) error {
	lc := net.ListenConfig{KeepAlive: s.cfg.KeepAlive}
	ln, err := lc.Listen(ctx, "tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("gateway listen %s: %w", s.cfg.Addr, err)
	}
	s.listener = ln
	return nil
}

// Serve accepts connections until the context is cancelled or Drain is called.
func (s *Server) Serve(ctx context.Context) error {
	if s.listener == nil {
		if err := s.Listen(ctx); err != nil {
			return err
		}
	}
	s.log.Info("gateway listening", "addr", s.listener.Addr().String())

	// Admission is rate-limited rather than unbounded. When a sibling instance
	// dies its entire share of the fleet reconnects at once, and accepting all
	// of it instantly is how one failure becomes two.
	ticker := time.NewTicker(time.Second / time.Duration(s.cfg.AcceptRate))
	defer ticker.Stop()

	for {
		nc, err := s.listener.Accept()
		if err != nil {
			select {
			case <-s.draining:
				return nil
			case <-ctx.Done():
				return nil
			default:
			}
			if isClosed(err) {
				return nil
			}
			s.log.Warn("accept failed", "err", err)
			continue
		}

		select {
		case <-ticker.C:
		case <-ctx.Done():
			_ = nc.Close()
			return nil
		}

		if s.live.Load() >= int64(s.cfg.MaxConns) {
			s.metrics.admissionRefused()
			_ = nc.Close()
			continue
		}

		c, err := newConn(s, nc)
		if err != nil {
			s.log.Error("connection setup failed", "err", err)
			_ = nc.Close()
			continue
		}

		s.live.Add(1)
		s.metrics.connAccepted()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.live.Add(-1)
			defer s.forget(c)
			c.serve(ctx)
		}()
	}
}

// Track records an authenticated connection so commands can reach it.
func (s *Server) track(device jtid.CanonicalID, c *Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns[device] = c
}

func (s *Server) forget(c *Conn) {
	device := c.machine.Device()
	if device == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns[device] == c {
		delete(s.conns, device)
	}
}

// Lookup returns the live connection for a device on this instance.
func (s *Server) Lookup(device jtid.CanonicalID) (*Conn, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.conns[device]
	return c, ok
}

// Drain stops accepting, sheds connections in jittered waves, and waits for
// them to finish.
//
// The ordering matters and is the reason this is not a pile of deferred calls:
// the listener closes first so no new work arrives, existing sessions then get
// their grace window, and only then are stragglers forced. Closing every socket
// at once would produce exactly the reconnect storm the accept limiter exists
// to survive.
func (s *Server) Drain(ctx context.Context) error {
	s.drainOnce.Do(func() { close(s.draining) })

	if s.listener != nil {
		_ = s.listener.Close()
	}

	s.mu.RLock()
	conns := make([]*Conn, 0, len(s.conns))
	for _, c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.RUnlock()

	s.log.Info("draining", "connections", len(conns), "grace", s.cfg.DrainGrace)

	for _, c := range conns {
		delay := time.Duration(0)
		if s.cfg.CloseJitter > 0 {
			//nolint:gosec // G404: spreading closes needs unpredictability to nobody, only spread
			delay = time.Duration(rand.Int64N(int64(s.cfg.CloseJitter)))
		}
		time.AfterFunc(delay, func() {
			c.emit(session.DrainRequested{Grace: s.cfg.DrainGrace})
		})
	}

	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()

	select {
	case <-done:
		s.log.Info("drain complete")
		return nil
	case <-ctx.Done():
		remaining := s.live.Load()
		s.log.Warn("drain deadline reached; forcing close", "remaining", remaining)
		s.mu.RLock()
		for _, c := range s.conns {
			c.shutdown("drain-forced")
		}
		s.mu.RUnlock()
		return fmt.Errorf("gateway: drain incomplete, %d connections forced", remaining)
	}
}

// generateID produces a self-assigned instance identifier.
//
// Self-assignment rather than an orchestrator-supplied ordinal is what makes
// the same binary run unchanged on ECS, Kubernetes, or a bare VM.
func generateID() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 8)
	for i := range b {
		//nolint:gosec // G404: an instance label is not a secret; collisions merely confuse a dashboard
		b[i] = alphabet[rand.IntN(len(alphabet))]
	}
	return "gw-" + string(b)
}

// Snapshot returns the current metric counters.
func (s *Server) Snapshot() Snapshot { return s.metrics.Snapshot() }

// Deliver hands a command to a device connected to this instance. It reports
// false when the device is not here, which is the caller's cue to route it.
//
// This satisfies the Deliverer interface the command dispatcher declares.
func (s *Server) Deliver(device jtid.CanonicalID, commandID string, body jt808.Body) bool {
	conn, ok := s.Lookup(device)
	if !ok {
		return false
	}
	return conn.Deliver(commandID, body)
}
