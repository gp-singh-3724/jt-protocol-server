package attach_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/ingest/attach"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtsatl"
)

const device = jtid.CanonicalID("861234567890123")

var alarmTime = time.Date(2026, 8, 27, 14, 30, 0, 0, time.UTC)

func identifier() jtsatl.AlarmIdentifier {
	return jtsatl.AlarmIdentifier{
		TerminalID: "SN00123", Time: alarmTime, Sequence: 1, Attachments: 1,
	}
}

type harness struct {
	srv   *attach.Server
	store *blob.Memory
	addr  string
}

func newHarness(t *testing.T, cfg attach.Config) *harness {
	t.Helper()
	store := blob.NewMemory(nil)
	cfg.Addr = "127.0.0.1:0"

	srv, err := attach.New(cfg, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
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

// upload pushes a file as a sequence of chunks, the way a terminal does.
func upload(t *testing.T, addr, name string, data []byte, chunk int) {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	for off := 0; off < len(data); off += chunk {
		end := min(off+chunk, len(data))
		pkt := &jtsatl.FilePacket{Name: name, Offset: uint32(off), Data: data[off:end]}
		wire, err := jtsatl.AppendFilePacket(nil, pkt)
		if err != nil {
			t.Fatalf("AppendFilePacket() error = %v", err)
		}
		if _, err := conn.Write(wire); err != nil {
			t.Fatalf("write chunk: %v", err)
		}
	}
	// Give the server a moment to drain before the connection closes.
	time.Sleep(50 * time.Millisecond)
}

// TestAnnouncedAttachmentIsStored is the whole evidence path: the platform
// registers what a 0x1210 promised, the terminal uploads it, and the file lands
// under a key that identifies the alarm it evidences.
func TestAnnouncedAttachmentIsStored(t *testing.T) {
	h := newHarness(t, attach.DefaultConfig())

	payload := make([]byte, 4096)
	for i := range payload {
		payload[i] = byte(i % 251)
	}

	if err := h.srv.Announce(attach.Manifest{
		Device: device, Identifier: identifier(), AlarmNumber: "ALM-0001",
		Files: []jtsatl.FileInfo{{Name: "00_65_0_1.jpg", Size: uint32(len(payload))}},
	}); err != nil {
		t.Fatalf("Announce() error = %v", err)
	}

	upload(t, h.addr, "00_65_0_1.jpg", payload, 1024)

	objects, err := h.store.List(context.Background(), "attachments/", 0)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(objects) != 1 {
		t.Fatalf("store holds %d attachments, want 1", len(objects))
	}
	if objects[0].Size != int64(len(payload)) {
		t.Errorf("Size = %d, want %d", objects[0].Size, len(payload))
	}

	// The alarm identifier belongs in the key, so an investigator can list
	// every file for one event with a prefix scan.
	if !strings.Contains(objects[0].Key, identifier().String()) {
		t.Errorf("Key = %q does not carry the alarm identifier", objects[0].Key)
	}

	rc, _, err := h.store.Get(context.Background(), objects[0].Key)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, _ := io.ReadAll(rc)
	if string(got) != string(payload) {
		t.Error("stored bytes do not match what was uploaded")
	}

	if h.srv.Pending() != 0 {
		t.Errorf("Pending() = %d after every announced file arrived, want 0", h.srv.Pending())
	}
	if h.srv.Held() != 0 {
		t.Errorf("Held() = %d after completion, want 0", h.srv.Held())
	}
}

// TestUnannouncedFileIsRefused is what stops this port being a way to write
// into object storage, and is also the only honest answer: an orphan file has
// nothing to attach it to.
func TestUnannouncedFileIsRefused(t *testing.T) {
	h := newHarness(t, attach.DefaultConfig())

	upload(t, h.addr, "nobody-announced-this.jpg", make([]byte, 1024), 512)

	if h.store.Len() != 0 {
		t.Errorf("store holds %d objects for an unannounced alarm", h.store.Len())
	}
	if h.srv.Stats().Orphaned == 0 {
		t.Error("an orphan file was not counted")
	}
}

// TestChunkBeyondAnnouncedSizeIsRefused covers a terminal contradicting its own
// manifest. The manifest is the platform's only statement of how large a file
// should be, so a packet that disagrees must not be allowed to grow it.
func TestChunkBeyondAnnouncedSizeIsRefused(t *testing.T) {
	h := newHarness(t, attach.DefaultConfig())

	if err := h.srv.Announce(attach.Manifest{
		Device: device, Identifier: identifier(),
		Files: []jtsatl.FileInfo{{Name: "small.jpg", Size: 100}},
	}); err != nil {
		t.Fatalf("Announce() error = %v", err)
	}

	// Announce 100 bytes, then send 4096.
	upload(t, h.addr, "small.jpg", make([]byte, 4096), 4096)

	if h.store.Len() != 0 {
		t.Errorf("store holds %d objects; a file exceeding its manifest was kept", h.store.Len())
	}
	if h.srv.Stats().FilesRejected == 0 {
		t.Error("an oversized chunk was not counted as rejected")
	}
}

func TestManifestBudgetsAreEnforced(t *testing.T) {
	cfg := attach.DefaultConfig()
	cfg.MaxFilesPerAlarm = 2
	cfg.MaxFileBytes = 1000
	cfg.MaxBytesGlobal = 1500
	h := newHarness(t, cfg)

	t.Run("too many files", func(t *testing.T) {
		err := h.srv.Announce(attach.Manifest{
			Device: device, Identifier: identifier(),
			Files: []jtsatl.FileInfo{{Name: "a"}, {Name: "b"}, {Name: "c"}},
		})
		if !errors.Is(err, attach.ErrBudget) {
			t.Errorf("error = %v, want ErrBudget", err)
		}
	})

	t.Run("file too large", func(t *testing.T) {
		err := h.srv.Announce(attach.Manifest{
			Device: device, Identifier: identifier(),
			Files: []jtsatl.FileInfo{{Name: "big", Size: 5000}},
		})
		if !errors.Is(err, attach.ErrBudget) {
			t.Errorf("error = %v, want ErrBudget", err)
		}
	})

	t.Run("manifest total beyond the global budget", func(t *testing.T) {
		err := h.srv.Announce(attach.Manifest{
			Device: device, Identifier: identifier(),
			Files: []jtsatl.FileInfo{{Name: "a", Size: 900}, {Name: "b", Size: 900}},
		})
		if !errors.Is(err, attach.ErrBudget) {
			t.Errorf("error = %v, want ErrBudget", err)
		}
	})
}

// TestExpiryReclaimsAbandonedUploads covers a device that loses signal
// mid-upload. Not every terminal sends 0x1212, and one that vanishes sends
// nothing at all, so expiry is the only reliable reclaim path.
func TestExpiryReclaimsAbandonedUploads(t *testing.T) {
	cfg := attach.DefaultConfig()
	cfg.SessionTTL = time.Second
	h := newHarness(t, cfg)

	if err := h.srv.Announce(attach.Manifest{
		Device: device, Identifier: identifier(),
		Files: []jtsatl.FileInfo{{Name: "partial.jpg", Size: 8192}},
	}); err != nil {
		t.Fatalf("Announce() error = %v", err)
	}

	// Send only the first chunk, then stop.
	upload(t, h.addr, "partial.jpg", make([]byte, 1024), 1024)

	if h.srv.Held() == 0 {
		t.Fatal("nothing held after a partial upload")
	}

	h.srv.Expire(time.Now().Add(2 * time.Second))

	if h.srv.Held() != 0 {
		t.Errorf("Held() = %d after expiry, want 0", h.srv.Held())
	}
	if h.srv.Stats().Expired == 0 {
		t.Error("an expired upload was not counted")
	}
	if h.store.Len() != 0 {
		t.Errorf("store holds %d objects; an incomplete file was kept", h.store.Len())
	}
}

func TestTraversalInAttachmentNameIsNeutralised(t *testing.T) {
	h := newHarness(t, attach.DefaultConfig())

	payload := make([]byte, 512)
	if err := h.srv.Announce(attach.Manifest{
		Device: device, Identifier: identifier(),
		Files: []jtsatl.FileInfo{{Name: "evil.jpg", Size: uint32(len(payload))}},
	}); err != nil {
		t.Fatalf("Announce() error = %v", err)
	}

	upload(t, h.addr, "../../../evil.jpg", payload, 512)

	objects, err := h.store.List(context.Background(), "", 0)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(objects) != 1 {
		t.Fatalf("store holds %d objects, want 1", len(objects))
	}
	if strings.Contains(objects[0].Key, "..") {
		t.Errorf("Key = %q retains traversal segments", objects[0].Key)
	}
	if !strings.HasPrefix(objects[0].Key, "attachments/") {
		t.Errorf("Key = %q escaped the attachments prefix", objects[0].Key)
	}
}
