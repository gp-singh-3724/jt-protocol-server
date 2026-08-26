package ftp

import (
	"context"
	"fmt"
	"net"
	"path"
	"strings"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// handlePassive opens a data listener and tells the terminal where to connect.
//
// Only passive mode is supported. Active mode would have the server dial back
// to the terminal, which never works: these devices sit behind carrier-grade
// NAT on a mobile network.
func (s *session) handlePassive(ctx context.Context, extended bool) {
	s.closeData()

	ln, err := s.listenPassive(ctx)
	if err != nil {
		s.srv.log.Error("ftp passive listen failed", "err", err)
		s.reply(425, "cannot open data connection")
		return
	}
	s.dataListener = ln

	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		s.closeData()
		s.reply(425, "cannot open data connection")
		return
	}

	if extended {
		s.reply(229, fmt.Sprintf("entering extended passive mode (|||%d|)", addr.Port))
		return
	}

	host := s.srv.cfg.PassiveHost
	ip := net.ParseIP(host).To4()
	if ip == nil {
		// PASV can only express IPv4. A terminal on IPv6 must use EPSV, which
		// is why both exist.
		s.closeData()
		s.reply(522, "use EPSV; PASV cannot express this address")
		return
	}
	p1, p2 := addr.Port>>8, addr.Port&0xff
	s.reply(227, fmt.Sprintf("entering passive mode (%d,%d,%d,%d,%d,%d)",
		ip[0], ip[1], ip[2], ip[3], p1, p2))
}

// listenPassive binds a data port, honouring the configured range so the
// service can sit behind a firewall with a predictable set of holes.
func (s *session) listenPassive(ctx context.Context) (net.Listener, error) {
	lc := net.ListenConfig{}
	low, high := s.srv.cfg.PassivePortLow, s.srv.cfg.PassivePortHigh

	if low <= 0 || high < low {
		return lc.Listen(ctx, "tcp4", ":0")
	}
	for port := low; port <= high; port++ {
		ln, err := lc.Listen(ctx, "tcp4", fmt.Sprintf(":%d", port))
		if err == nil {
			return ln, nil
		}
	}
	return nil, fmt.Errorf("ftp: no free port in %d-%d", low, high)
}

// handleStore receives one file onto the data connection and stores it.
func (s *session) handleStore(ctx context.Context, arg string) {
	if s.dataListener == nil {
		s.reply(425, "use PASV before STOR")
		return
	}
	defer s.closeData()

	name := path.Base(virtualPath(s.cwd, arg))
	if name == "." || name == "/" || name == "" {
		s.reply(553, "invalid file name")
		return
	}

	s.reply(150, "opening binary mode data connection")

	if l, ok := s.dataListener.(*net.TCPListener); ok {
		_ = l.SetDeadline(s.srv.now().Add(30 * time.Second))
	}
	data, err := s.dataListener.Accept()
	if err != nil {
		s.reply(425, "data connection not established")
		return
	}
	defer func() { _ = data.Close() }()

	_ = data.SetReadDeadline(s.srv.now().Add(s.srv.cfg.IdleTimeout))

	limited := &limitedReader{r: data, remaining: s.srv.cfg.MaxFileBytes}
	key := blob.Key(blob.KindRecording, s.device, s.srv.now(), sanitiseName(name))

	obj, err := s.srv.store.Put(ctx, key, limited, map[string]string{
		"device": string(s.device),
		"source": "ftp",
	})
	if err != nil {
		s.srv.log.Error("ftp store failed", "key", key, "err", err)
		s.reply(451, "storage error")
		return
	}

	if limited.exceeded {
		// The upload was truncated at the ceiling, so what was stored is not
		// the file the terminal meant to send. Deleting it is better than
		// keeping evidence that is quietly incomplete.
		_ = s.srv.store.Delete(ctx, key)
		s.srv.rejected.Add(1)
		s.reply(552, fmt.Sprintf("file exceeds the %d byte limit", s.srv.cfg.MaxFileBytes))
		return
	}

	s.srv.uploads.Add(1)
	//nolint:gosec // G115: an object size is never negative
	s.srv.bytes.Add(uint64(obj.Size))
	s.srv.log.Info("ftp upload stored", "key", key, "bytes", obj.Size)
	s.reply(226, "transfer complete")
}

// sanitiseName reduces a device-supplied filename to something safe to embed in
// an object key: no separators, no traversal, bounded length.
func sanitiseName(name string) string {
	name = strings.ReplaceAll(name, "\\", "_")
	name = path.Base(name)
	name = strings.TrimLeft(name, ".")
	if name == "" {
		name = "upload.bin"
	}

	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '.' || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	const maxName = 128
	if len(out) > maxName {
		out = out[:maxName]
	}
	return out
}

// StaticAuth is a fixed credential table for the local stack and tests.
//
// Production issues a credential per 0x9206 instruction and expires it shortly
// afterwards, because that message transmits the password in clear.
type StaticAuth struct {
	creds map[string]Credential
}

// NewStaticAuth returns an empty table.
func NewStaticAuth() *StaticAuth {
	return &StaticAuth{creds: make(map[string]Credential)}
}

// Add registers a credential.
func (a *StaticAuth) Add(c Credential) { a.creds[c.Username] = c }

// Verify implements [Authenticator].
func (a *StaticAuth) Verify(username, password string, now time.Time) (jtid.CanonicalID, bool) {
	c, found := a.creds[username]
	if !found {
		return "", false
	}
	if !c.ExpiresAt.IsZero() && now.After(c.ExpiresAt) {
		return "", false
	}
	// Constant-time comparison is not warranted here: these are single-use
	// machine credentials on a plaintext protocol, and the password is already
	// visible to anyone on the path.
	if c.Password != password {
		return "", false
	}
	return c.Device, true
}
