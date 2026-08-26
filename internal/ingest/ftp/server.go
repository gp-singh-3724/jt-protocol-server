// Package ftp receives recordings that terminals push in response to a
// JT/T 1078 0x9206 instruction.
//
// This is a deliberately small FTP server: only the commands a terminal
// actually issues to upload a file, and nothing else. It is not a general file
// server and must never be exposed as one — there is no RETR, no LIST, no DELE,
// and no way to read anything back. A terminal can write into its own prefix
// and do nothing more.
//
// Credentials are per device and short-lived, because 0x9206 transmits them in
// clear over a link with no transport security.
package ftp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Credential is one device's upload login.
type Credential struct {
	Device    jtid.CanonicalID
	Username  string
	Password  string
	ExpiresAt time.Time
}

// Authenticator issues and verifies upload credentials.
type Authenticator interface {
	// Verify checks a login and returns the device it belongs to.
	Verify(username, password string, now time.Time) (jtid.CanonicalID, bool)
}

// Config parameterises a Server.
type Config struct {
	// Addr is the control-connection listen address.
	Addr string
	// PassiveHost is the address advertised in a PASV reply. It must be an
	// address the terminal can reach, which is not always the address the
	// server is bound to.
	PassiveHost string
	// PassivePortLow and PassivePortHigh bound the data-connection port range.
	// Zero picks an ephemeral port, which is fine locally and unhelpful behind
	// a firewall.
	PassivePortLow  int
	PassivePortHigh int
	// MaxFileBytes caps a single upload.
	MaxFileBytes int64
	// MaxSessions caps concurrent control connections.
	MaxSessions int
	// IdleTimeout closes a session that has gone quiet.
	IdleTimeout time.Duration
}

// DefaultConfig returns a usable configuration.
func DefaultConfig() Config {
	return Config{
		Addr:         ":2121",
		PassiveHost:  "127.0.0.1",
		MaxFileBytes: 512 << 20,
		MaxSessions:  200,
		IdleTimeout:  5 * time.Minute,
	}
}

// Server receives uploads.
type Server struct {
	cfg   Config
	store blob.Store
	auth  Authenticator
	log   *slog.Logger
	now   func() time.Time

	listener net.Listener

	live     atomic.Int64
	uploads  atomic.Uint64
	rejected atomic.Uint64
	bytes    atomic.Uint64

	wg       sync.WaitGroup
	stopOnce sync.Once
	stop     chan struct{}
}

// New constructs a Server.
func New(cfg Config, store blob.Store, auth Authenticator, log *slog.Logger) (*Server, error) {
	if store == nil {
		return nil, errors.New("ftp: a blob store is required")
	}
	if auth == nil {
		return nil, errors.New("ftp: an authenticator is required")
	}
	if cfg.MaxFileBytes <= 0 {
		cfg.MaxFileBytes = DefaultConfig().MaxFileBytes
	}
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = DefaultConfig().MaxSessions
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = DefaultConfig().IdleTimeout
	}
	if cfg.PassiveHost == "" {
		cfg.PassiveHost = DefaultConfig().PassiveHost
	}
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		cfg: cfg, store: store, auth: auth, log: log,
		now: time.Now, stop: make(chan struct{}),
	}, nil
}

// Addr returns the bound address, valid after Listen.
func (s *Server) Addr() net.Addr {
	if s.listener == nil {
		return nil
	}
	return s.listener.Addr()
}

// Stats reports what the server has received.
func (s *Server) Stats() (uploads, rejected, bytes uint64) {
	return s.uploads.Load(), s.rejected.Load(), s.bytes.Load()
}

// Listen binds the control address.
func (s *Server) Listen(ctx context.Context) error {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("ftp listen %s: %w", s.cfg.Addr, err)
	}
	s.listener = ln
	return nil
}

// Serve accepts control connections until ctx is cancelled.
func (s *Server) Serve(ctx context.Context) error {
	if s.listener == nil {
		if err := s.Listen(ctx); err != nil {
			return err
		}
	}
	s.log.Info("ftp ingest listening", "addr", s.listener.Addr().String())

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
			s.log.Warn("ftp accept failed", "err", err)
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
			s.serveSession(ctx, conn)
		}()
	}
}

// Close stops accepting and waits for sessions to finish.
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
		return fmt.Errorf("ftp: %d sessions still active at deadline", s.live.Load())
	}
}

// session is one control connection.
type session struct {
	srv  *Server
	conn net.Conn
	rw   *bufio.ReadWriter

	user     string
	device   jtid.CanonicalID
	loggedIn bool
	// cwd is a virtual path. It never touches a filesystem: it only forms part
	// of the object key, and is sanitised before use.
	cwd string
	// dataListener holds the passive listener between PASV and the transfer.
	dataListener net.Listener
}

func (s *Server) serveSession(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()

	sess := &session{
		srv:  s,
		conn: conn,
		rw: bufio.NewReadWriter(
			bufio.NewReader(conn),
			bufio.NewWriter(conn),
		),
		cwd: "/",
	}
	defer sess.closeData()

	sess.reply(220, "jt-protocol-server upload service")

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			sess.reply(421, "server shutting down")
			return
		default:
		}

		_ = conn.SetReadDeadline(s.now().Add(s.cfg.IdleTimeout))
		line, err := sess.rw.ReadString('\n')
		if err != nil {
			return
		}

		cmd, arg := splitCommand(line)
		if !sess.dispatch(ctx, cmd, arg) {
			return
		}
	}
}

// dispatch handles one command and reports whether the session continues.
func (s *session) dispatch(ctx context.Context, cmd, arg string) bool {
	switch cmd {
	case "USER":
		s.user = arg
		s.reply(331, "password required")

	case "PASS":
		device, ok := s.srv.auth.Verify(s.user, arg, s.srv.now())
		if !ok {
			s.srv.rejected.Add(1)
			s.srv.log.Warn("ftp login refused", "user", s.user, "remote", s.conn.RemoteAddr().String())
			s.reply(530, "login incorrect")
			// The connection is dropped rather than allowed to retry: these
			// credentials are machine-issued, so a wrong one means a
			// misconfigured device or an intruder, and neither benefits from
			// another attempt.
			return false
		}
		s.device = device
		s.loggedIn = true
		s.reply(230, "login successful")

	case "SYST":
		s.reply(215, "UNIX Type: L8")

	case "FEAT":
		s.replyMulti(211, "features", []string{"PASV", "EPSV", "SIZE", "UTF8"}, "end")

	case "TYPE":
		// Only binary is meaningful for video, and terminals only ever ask for
		// it. Accepting the request without acting on it is what every FTP
		// server does here.
		s.reply(200, "type set to I")

	case "PWD", "XPWD":
		s.reply(257, fmt.Sprintf("%q is the current directory", s.cwd))

	case "CWD", "XCWD":
		if !s.requireLogin() {
			return true
		}
		s.cwd = virtualPath(s.cwd, arg)
		s.reply(250, "directory changed to "+s.cwd)

	case "MKD", "XMKD":
		if !s.requireLogin() {
			return true
		}
		// Object storage has no directories, so this succeeds without doing
		// anything. Terminals create a directory before uploading and abort if
		// it fails.
		s.reply(257, fmt.Sprintf("%q created", virtualPath(s.cwd, arg)))

	case "PASV":
		if !s.requireLogin() {
			return true
		}
		s.handlePassive(ctx, false)

	case "EPSV":
		if !s.requireLogin() {
			return true
		}
		s.handlePassive(ctx, true)

	case "STOR":
		if !s.requireLogin() {
			return true
		}
		s.handleStore(ctx, arg)

	case "NOOP":
		s.reply(200, "ok")

	case "QUIT":
		s.reply(221, "goodbye")
		return false

	default:
		// Everything else is refused rather than partially supported. This
		// service exists to receive one file per session; a terminal that
		// wants anything more is not doing what 0x9206 asked of it.
		s.reply(502, "command not implemented")
	}
	return true
}

func (s *session) requireLogin() bool {
	if s.loggedIn {
		return true
	}
	s.reply(530, "not logged in")
	return false
}

func (s *session) reply(code int, msg string) {
	_, _ = fmt.Fprintf(s.rw, "%d %s\r\n", code, msg)
	_ = s.rw.Flush()
}

func (s *session) replyMulti(code int, first string, lines []string, last string) {
	_, _ = fmt.Fprintf(s.rw, "%d-%s\r\n", code, first)
	for _, l := range lines {
		_, _ = fmt.Fprintf(s.rw, " %s\r\n", l)
	}
	_, _ = fmt.Fprintf(s.rw, "%d %s\r\n", code, last)
	_ = s.rw.Flush()
}

func (s *session) closeData() {
	if s.dataListener != nil {
		_ = s.dataListener.Close()
		s.dataListener = nil
	}
}

// splitCommand parses a control line into a verb and its argument.
func splitCommand(line string) (cmd, arg string) {
	line = strings.TrimRight(line, "\r\n")
	cmd, arg, _ = strings.Cut(line, " ")
	return strings.ToUpper(strings.TrimSpace(cmd)), strings.TrimSpace(arg)
}

// virtualPath resolves an argument against the current directory.
//
// The result never reaches a filesystem — it only forms part of an object key —
// but it is still cleaned, because a terminal supplying "../.." is exactly the
// input this must not pass through unexamined.
func virtualPath(cwd, arg string) string {
	if arg == "" {
		return cwd
	}
	if strings.HasPrefix(arg, "/") {
		return path.Clean(arg)
	}
	return path.Clean(path.Join(cwd, arg))
}

// limitedReader reads at most n bytes and reports when the limit is hit, so an
// oversized upload is refused rather than silently truncated.
type limitedReader struct {
	r         io.Reader
	remaining int64
	exceeded  bool
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.remaining <= 0 {
		l.exceeded = true
		return 0, io.EOF
	}
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
	}
	n, err := l.r.Read(p)
	l.remaining -= int64(n)
	return n, err
}
