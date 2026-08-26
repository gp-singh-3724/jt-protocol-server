// Package attach receives the evidence files a terminal uploads for an
// active-safety alarm.
//
// This is a third listener, separate from both the JT/T 808 gateway and the
// JT/T 1078 media relay. It must not share a port with the media relay: both
// use the same four-byte frame marker, so a packet from one would
// resynchronise a reader for the other.
//
// ⚠ The framing this server implements is transcribed from T/JSATL12 and has
// not been validated against hardware. See pkg/jtsatl for what still needs
// confirming.
package attach

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtsatl"
)

// Errors returned by this package.
var (
	// ErrUnknownAlarm means no manifest has been registered for the identifier
	// a file claims to belong to.
	ErrUnknownAlarm = errors.New("attach: file references an unannounced alarm")
	// ErrBudget means accepting the data would exceed a configured limit.
	ErrBudget = errors.New("attach: budget exceeded")
)

// Config parameterises a Server.
type Config struct {
	// Addr is the listen address handed to terminals in 0x9208.
	Addr string
	// MaxSessions caps concurrent uploading terminals.
	MaxSessions int
	// MaxFileBytes caps one attachment.
	MaxFileBytes int
	// MaxFilesPerAlarm caps a manifest.
	MaxFilesPerAlarm int
	// MaxChunkBytes caps a single transfer packet.
	MaxChunkBytes int
	// MaxBytesGlobal caps partially-received files held across every session.
	// This is the limit that matters: per-session limits multiplied by a large
	// fleet still add up.
	MaxBytesGlobal int64
	// SessionTTL discards a partial upload that has gone quiet. Not every
	// terminal sends 0x1212, so expiry is the only reliable reclaim path.
	SessionTTL time.Duration
	// ReadBufferSize sizes the per-connection read buffer.
	ReadBufferSize int
}

// DefaultConfig returns a usable configuration.
func DefaultConfig() Config {
	return Config{
		Addr:             ":7900",
		MaxSessions:      200,
		MaxFileBytes:     16 << 20,
		MaxFilesPerAlarm: 16,
		MaxChunkBytes:    64 << 10,
		MaxBytesGlobal:   512 << 20,
		SessionTTL:       2 * time.Minute,
		ReadBufferSize:   16 << 10,
	}
}

// ManifestSource supplies manifests announced elsewhere.
//
// The gateway that received the announcement and the attachment server that
// receives the files are different processes, so at fleet scale most manifests
// were registered by neither this process nor this machine. Without a source,
// only manifests announced directly into this server are known — which is the
// single-process case and the tests.
type ManifestSource interface {
	// LookupByFile finds the manifest that declared a filename. The attachment
	// connection carries nothing else to match on.
	LookupByFile(ctx context.Context, name string) (gateway.AttachmentManifest, error)
}

// Manifest is what a terminal announced it would upload, registered from a
// 0x1210 arriving on the JT/T 808 connection before the files themselves.
type Manifest struct {
	Device      jtid.CanonicalID
	Identifier  jtsatl.AlarmIdentifier
	AlarmNumber string
	Files       []jtsatl.FileInfo
	// ExpiresAt bounds how long the platform will wait for the files.
	ExpiresAt time.Time
}

// Stats counts what the server received.
type Stats struct {
	FilesStored   uint64
	BytesStored   uint64
	FilesRejected uint64
	Orphaned      uint64
	Expired       uint64
}

// Server receives attachment uploads.
type Server struct {
	cfg    Config
	store  blob.Store
	source ManifestSource
	log    *slog.Logger
	now    func() time.Time

	listener net.Listener

	mu sync.Mutex
	// manifests are keyed by the alarm identifier's string form, which is what
	// a file packet's name is matched against.
	manifests map[string]*Manifest
	// partial holds files being assembled, keyed by manifest and file name.
	partial map[partialKey]*partialFile
	held    int64

	live  atomic.Int64
	stats statsCounters

	wg       sync.WaitGroup
	stopOnce sync.Once
	stop     chan struct{}
}

type statsCounters struct {
	filesStored   atomic.Uint64
	bytesStored   atomic.Uint64
	filesRejected atomic.Uint64
	orphaned      atomic.Uint64
	expired       atomic.Uint64
}

type partialKey struct {
	alarm string
	name  string
}

type partialFile struct {
	device   jtid.CanonicalID
	declared uint32
	buf      []byte
	deadline time.Time
}

// SetManifestSource attaches a source of manifests announced by other
// processes. Call it during wiring, before Serve.
func (s *Server) SetManifestSource(src ManifestSource) { s.source = src }

// New constructs a Server.
func New(cfg Config, store blob.Store, log *slog.Logger) (*Server, error) {
	if store == nil {
		return nil, errors.New("attach: a blob store is required")
	}
	d := DefaultConfig()
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = d.MaxSessions
	}
	if cfg.MaxFileBytes <= 0 {
		cfg.MaxFileBytes = d.MaxFileBytes
	}
	if cfg.MaxFilesPerAlarm <= 0 {
		cfg.MaxFilesPerAlarm = d.MaxFilesPerAlarm
	}
	if cfg.MaxChunkBytes <= 0 {
		cfg.MaxChunkBytes = d.MaxChunkBytes
	}
	if cfg.MaxBytesGlobal <= 0 {
		cfg.MaxBytesGlobal = d.MaxBytesGlobal
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = d.SessionTTL
	}
	if cfg.ReadBufferSize <= 0 {
		cfg.ReadBufferSize = d.ReadBufferSize
	}
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		cfg: cfg, store: store, log: log, now: time.Now,
		manifests: make(map[string]*Manifest),
		partial:   make(map[partialKey]*partialFile),
		stop:      make(chan struct{}),
	}, nil
}

// Addr returns the bound address, valid after Listen.
func (s *Server) Addr() net.Addr {
	if s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

// Stats returns a snapshot.
func (s *Server) Stats() Stats {
	return Stats{
		FilesStored:   s.stats.filesStored.Load(),
		BytesStored:   s.stats.bytesStored.Load(),
		FilesRejected: s.stats.filesRejected.Load(),
		Orphaned:      s.stats.orphaned.Load(),
		Expired:       s.stats.expired.Load(),
	}
}

// Held reports bytes retained for partially-received files.
func (s *Server) Held() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held
}

// Announce registers a manifest, which a 0x1210 supplies on the JT/T 808
// connection before the files arrive here.
//
// A file whose alarm has not been announced is refused. Accepting it would mean
// storing evidence with nothing to attach it to, and would let anyone who can
// reach this port write into object storage.
func (s *Server) Announce(m Manifest) error {
	if len(m.Files) > s.cfg.MaxFilesPerAlarm {
		return fmt.Errorf("%w: %d files announced, limit %d",
			ErrBudget, len(m.Files), s.cfg.MaxFilesPerAlarm)
	}
	var total int64
	for _, f := range m.Files {
		if int(f.Size) > s.cfg.MaxFileBytes {
			return fmt.Errorf("%w: %s is %d bytes, limit %d",
				ErrBudget, f.Name, f.Size, s.cfg.MaxFileBytes)
		}
		total += int64(f.Size)
	}
	// The whole manifest is checked against the global budget up front, so a
	// terminal announcing more than the platform can hold is turned away before
	// any of it arrives rather than partway through.
	if total > s.cfg.MaxBytesGlobal {
		return fmt.Errorf("%w: manifest totals %d bytes, global limit %d",
			ErrBudget, total, s.cfg.MaxBytesGlobal)
	}

	if m.ExpiresAt.IsZero() {
		m.ExpiresAt = s.now().Add(s.cfg.SessionTTL)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.manifests[m.Identifier.String()] = &m
	return nil
}

// Pending reports how many announced alarms are awaiting their files.
func (s *Server) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.manifests)
}

// Listen binds the configured address.
func (s *Server) Listen(ctx context.Context) error {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("attach listen %s: %w", s.cfg.Addr, err)
	}
	s.listener = ln
	return nil
}

// Serve accepts attachment connections until ctx is cancelled.
func (s *Server) Serve(ctx context.Context) error {
	if s.listener == nil {
		if err := s.Listen(ctx); err != nil {
			return err
		}
	}
	s.log.Info("attachment ingest listening", "addr", s.listener.Addr().String())

	for {
		conn, err := s.listener.Accept()
		if err != nil {
			select {
			case <-s.stop:
				return nil
			case <-ctx.Done():
				return nil
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			s.log.Warn("attach accept failed", "err", err)
			continue
		}

		if s.live.Load() >= int64(s.cfg.MaxSessions) {
			_ = conn.Close()
			continue
		}

		s.live.Add(1)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.live.Add(-1)
			s.handle(ctx, conn)
		}()
	}
}

// Close stops accepting and waits for uploads to finish.
func (s *Server) Close(ctx context.Context) error {
	s.stopOnce.Do(func() { close(s.stop) })
	if s.listener != nil {
		_ = s.listener.Close()
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("attach: %d uploads still active at deadline", s.live.Load())
	}
}

// handle reads file packets from one terminal connection.
func (s *Server) handle(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()

	var buf []byte
	read := make([]byte, s.cfg.ReadBufferSize)

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		default:
		}

		_ = conn.SetReadDeadline(s.now().Add(s.cfg.SessionTTL))
		n, err := conn.Read(read)
		if n > 0 {
			buf = append(buf, read[:n]...)
			var consumed int
			consumed, err2 := s.drain(ctx, buf)
			if err2 != nil {
				s.log.Debug("attach packet rejected", "err", err2)
			}
			buf = append(buf[:0], buf[consumed:]...)

			// A buffer that grows past the largest legal packet means the
			// stream has desynchronised; resynchronise at the next marker.
			maxPacket := jtsatl.FilePacketHeaderLen + s.cfg.MaxChunkBytes
			if len(buf) > maxPacket {
				if idx := bytes.Index(buf[1:], jtsatl.FileMarker[:]); idx >= 0 {
					buf = append(buf[:0], buf[idx+1:]...)
				} else {
					buf = buf[:0]
				}
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				s.log.Debug("attach read ended", "err", err)
			}
			return
		}
	}
}

// drain decodes as many complete packets as buf holds and reports how many
// bytes were consumed.
func (s *Server) drain(ctx context.Context, buf []byte) (int, error) {
	var consumed int
	for {
		pkt, n, err := jtsatl.DecodeFilePacket(buf[consumed:], s.cfg.MaxChunkBytes)
		if err != nil {
			if errors.Is(err, jtsatl.ErrTruncated) {
				return consumed, nil
			}
			return consumed, err
		}
		consumed += n
		if err := s.accept(ctx, pkt); err != nil {
			return consumed, err
		}
	}
}
