package ftp_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/ingest/ftp"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const (
	device   = jtid.CanonicalID("861234567890123")
	username = "dev-861234567890123"
	password = "single-use-credential"
)

type harness struct {
	srv   *ftp.Server
	store *blob.Memory
	addr  string
}

func newHarness(t *testing.T, cfg ftp.Config) *harness {
	t.Helper()

	store := blob.NewMemory(nil)
	auth := ftp.NewStaticAuth()
	auth.Add(ftp.Credential{Device: device, Username: username, Password: password})

	cfg.Addr = "127.0.0.1:0"
	cfg.PassiveHost = "127.0.0.1"
	srv, err := ftp.New(cfg, store, auth, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	if err := srv.Listen(ctx); err != nil {
		cancel()
		t.Fatalf("Listen() error = %v", err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(ctx) }()

	t.Cleanup(func() {
		cancel()
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		_ = srv.Close(closeCtx)
		<-done
	})
	return &harness{srv: srv, store: store, addr: srv.Addr().String()}
}

// client is a minimal FTP client: exactly the exchange a terminal performs to
// upload one file, written out so the test exercises the real protocol rather
// than an internal shortcut.
type client struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

func dial(t *testing.T, addr string) *client {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	c := &client{t: t, conn: conn, r: bufio.NewReader(conn)}
	c.expect(220)
	return c
}

// readReply consumes one reply, skipping the continuation lines of a multi-line
// response.
func (c *client) readReply() (int, string) {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			c.t.Fatalf("read reply: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if len(line) < 4 {
			continue
		}
		// A hyphen at position 3 marks a continuation; a space marks the end.
		if line[3] == '-' || !isDigits(line[:3]) {
			continue
		}
		code, err := strconv.Atoi(line[:3])
		if err != nil {
			continue
		}
		return code, line[4:]
	}
}

func (c *client) cmd(format string, args ...any) (int, string) {
	c.t.Helper()
	if _, err := fmt.Fprintf(c.conn, format+"\r\n", args...); err != nil {
		c.t.Fatalf("write command: %v", err)
	}
	return c.readReply()
}

func (c *client) expect(want int) string {
	c.t.Helper()
	code, msg := c.readReply()
	if code != want {
		c.t.Fatalf("reply = %d %s, want %d", code, msg, want)
	}
	return msg
}

func (c *client) mustCmd(want int, format string, args ...any) string {
	c.t.Helper()
	code, msg := c.cmd(format, args...)
	if code != want {
		c.t.Fatalf("%s: reply = %d %s, want %d", fmt.Sprintf(format, args...), code, msg, want)
	}
	return msg
}

func (c *client) login() {
	c.t.Helper()
	c.mustCmd(331, "USER %s", username)
	c.mustCmd(230, "PASS %s", password)
	c.mustCmd(200, "TYPE I")
}

// passive parses a PASV reply into a dialable address.
func (c *client) passive() string {
	c.t.Helper()
	msg := c.mustCmd(227, "PASV")
	open := strings.Index(msg, "(")
	closeIdx := strings.Index(msg, ")")
	if open < 0 || closeIdx < 0 {
		c.t.Fatalf("cannot parse passive reply %q", msg)
	}
	parts := strings.Split(msg[open+1:closeIdx], ",")
	if len(parts) != 6 {
		c.t.Fatalf("passive reply has %d parts, want 6", len(parts))
	}
	hi, _ := strconv.Atoi(strings.TrimSpace(parts[4]))
	lo, _ := strconv.Atoi(strings.TrimSpace(parts[5]))
	host := strings.Join([]string{parts[0], parts[1], parts[2], parts[3]}, ".")
	return net.JoinHostPort(host, strconv.Itoa(hi<<8|lo))
}

// store performs a full upload and returns the final reply code.
func (c *client) store(name string, data []byte) int {
	c.t.Helper()
	dataAddr := c.passive()

	if _, err := fmt.Fprintf(c.conn, "STOR %s\r\n", name); err != nil {
		c.t.Fatalf("write STOR: %v", err)
	}
	c.expect(150)

	conn, err := (&net.Dialer{}).DialContext(c.t.Context(), "tcp", dataAddr)
	if err != nil {
		c.t.Fatalf("dial data connection: %v", err)
	}
	if _, err := conn.Write(data); err != nil {
		c.t.Fatalf("write data: %v", err)
	}
	_ = conn.Close()

	code, _ := c.readReply()
	return code
}

func isDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// TestUploadStoresFile is the whole path a terminal takes after a 0x9206.
func TestUploadStoresFile(t *testing.T) {
	h := newHarness(t, ftp.DefaultConfig())
	c := dial(t, h.addr)
	c.login()

	payload := bytes.Repeat([]byte{0x41}, 4096)
	if code := c.store("20260827-120000-ch1.mp4", payload); code != 226 {
		t.Fatalf("STOR reply = %d, want 226", code)
	}

	objects, err := h.store.List(context.Background(), "recordings/", 0)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(objects) != 1 {
		t.Fatalf("store holds %d objects, want 1", len(objects))
	}
	if objects[0].Size != int64(len(payload)) {
		t.Errorf("Size = %d, want %d", objects[0].Size, len(payload))
	}
	if !strings.Contains(objects[0].Key, string(device)) {
		t.Errorf("Key = %q, does not identify the uploading device", objects[0].Key)
	}

	uploads, _, bytesStored := h.srv.Stats()
	if uploads != 1 || bytesStored != uint64(len(payload)) {
		t.Errorf("Stats() = %d uploads, %d bytes; want 1 and %d", uploads, bytesStored, len(payload))
	}
}

// TestUnauthenticatedUploadIsRefused covers the case that matters most: this
// service writes into object storage, so an unauthenticated writer would be
// able to fill it.
func TestUnauthenticatedUploadIsRefused(t *testing.T) {
	h := newHarness(t, ftp.DefaultConfig())
	c := dial(t, h.addr)

	if code, _ := c.cmd("PASV"); code != 530 {
		t.Errorf("PASV before login: reply = %d, want 530", code)
	}
	if code, _ := c.cmd("STOR evil.mp4"); code != 530 {
		t.Errorf("STOR before login: reply = %d, want 530", code)
	}
	if h.store.Len() != 0 {
		t.Errorf("store holds %d objects after unauthenticated attempts", h.store.Len())
	}
}

func TestWrongPasswordDropsTheConnection(t *testing.T) {
	h := newHarness(t, ftp.DefaultConfig())
	c := dial(t, h.addr)

	c.mustCmd(331, "USER %s", username)
	if code, _ := c.cmd("PASS wrong"); code != 530 {
		t.Errorf("reply = %d, want 530", code)
	}
	// The connection is dropped rather than allowed to retry: these are
	// machine-issued credentials, so a wrong one means a misconfigured device
	// or an intruder, and neither benefits from another attempt.
	_ = c.conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := c.r.ReadString('\n'); err == nil {
		t.Error("connection stayed open after a failed login")
	}

	_, rejected, _ := h.srv.Stats()
	if rejected == 0 {
		t.Error("a failed login was not counted")
	}
}

func TestExpiredCredentialIsRefused(t *testing.T) {
	store := blob.NewMemory(nil)
	auth := ftp.NewStaticAuth()
	auth.Add(ftp.Credential{
		Device: device, Username: username, Password: password,
		ExpiresAt: time.Now().Add(-time.Hour),
	})

	cfg := ftp.DefaultConfig()
	cfg.Addr = "127.0.0.1:0"
	srv, err := ftp.New(cfg, store, auth, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := srv.Listen(ctx); err != nil {
		t.Fatalf("Listen() error = %v", err)
	}
	go func() { _ = srv.Serve(ctx) }()
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		_ = srv.Close(closeCtx)
	})

	c := dial(t, srv.Addr().String())
	c.mustCmd(331, "USER %s", username)
	if code, _ := c.cmd("PASS %s", password); code != 530 {
		t.Errorf("expired credential: reply = %d, want 530", code)
	}
}

// TestOversizedUploadIsRefusedNotTruncated covers the difference between a
// bounded server and a broken one: storing a truncated file would leave
// evidence that is quietly incomplete.
func TestOversizedUploadIsRefusedNotTruncated(t *testing.T) {
	cfg := ftp.DefaultConfig()
	cfg.MaxFileBytes = 1024
	h := newHarness(t, cfg)

	c := dial(t, h.addr)
	c.login()

	if code := c.store("big.mp4", bytes.Repeat([]byte{0x42}, 8192)); code != 552 {
		t.Errorf("STOR reply = %d, want 552", code)
	}
	if h.store.Len() != 0 {
		t.Errorf("store holds %d objects; a truncated file was kept", h.store.Len())
	}
}

// TestTraversalInFilenameIsNeutralised covers a device-supplied name trying to
// escape its prefix. The name reaches an object key, so it must be reduced to
// something inert.
func TestTraversalInFilenameIsNeutralised(t *testing.T) {
	h := newHarness(t, ftp.DefaultConfig())
	c := dial(t, h.addr)
	c.login()

	if code := c.store("../../../etc/passwd", []byte("payload")); code != 226 {
		t.Fatalf("STOR reply = %d, want 226", code)
	}

	objects, err := h.store.List(context.Background(), "", 0)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(objects) != 1 {
		t.Fatalf("store holds %d objects, want 1", len(objects))
	}
	key := objects[0].Key
	if strings.Contains(key, "..") {
		t.Errorf("Key = %q retains traversal segments", key)
	}
	if !strings.HasPrefix(key, "recordings/") {
		t.Errorf("Key = %q escaped the recordings prefix", key)
	}
}

// TestReadCommandsAreNotImplemented pins the scope. This service exists to
// receive files; being able to read them back would make a leaked device
// credential far more valuable than it is.
func TestReadCommandsAreNotImplemented(t *testing.T) {
	h := newHarness(t, ftp.DefaultConfig())
	c := dial(t, h.addr)
	c.login()

	for _, cmd := range []string{"RETR file.mp4", "LIST", "NLST", "DELE file.mp4", "RMD /"} {
		if code, _ := c.cmd("%s", cmd); code != 502 {
			t.Errorf("%s: reply = %d, want 502 not implemented", cmd, code)
		}
	}
}

func TestDirectoryCommandsSucceedWithoutFilesystem(t *testing.T) {
	h := newHarness(t, ftp.DefaultConfig())
	c := dial(t, h.addr)
	c.login()

	// Terminals create a directory before uploading and abort if it fails.
	// Object storage has no directories, so these succeed without doing
	// anything.
	c.mustCmd(257, "MKD /uploads")
	c.mustCmd(250, "CWD /uploads")
	if msg := c.mustCmd(257, "PWD"); !strings.Contains(msg, "/uploads") {
		t.Errorf("PWD = %q, want it to reflect the changed directory", msg)
	}
}
