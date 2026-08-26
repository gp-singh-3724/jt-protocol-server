package media_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/media"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt1078"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const (
	testSIM    = jtid.SIM1078("567890123456")
	testDevice = jtid.CanonicalID("861234567890123")
)

func newRelay(t *testing.T, cfg media.Config) *media.Relay {
	t.Helper()

	registry, err := jtid.NewRegistry(map[jtid.SIM1078]jtid.CanonicalID{testSIM: testDevice})
	if err != nil {
		t.Fatalf("NewRegistry() error = %v", err)
	}
	cfg.Addr = "127.0.0.1:0"
	r, err := media.New(cfg, registry, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	if err := r.Listen(ctx); err != nil {
		cancel()
		t.Fatalf("Listen() error = %v", err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Serve(ctx) }()

	t.Cleanup(func() {
		cancel()
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		_ = r.Close(closeCtx)
		<-done
	})
	return r
}

// pushStream dials the relay and sends a sequence of packets, emulating a
// terminal that has been told where to connect by a 0x9101.
func pushStream(t *testing.T, addr string, packets []*jt1078.Packet) net.Conn {
	t.Helper()
	conn, err := dial(t, addr)
	if err != nil {
		t.Fatalf("dial relay: %v", err)
	}
	var wire []byte
	for _, p := range packets {
		w, err := jt1078.Append(nil, p)
		if err != nil {
			t.Fatalf("Append() error = %v", err)
		}
		wire = append(wire, w...)
	}
	if _, err := conn.Write(wire); err != nil {
		t.Fatalf("write stream: %v", err)
	}
	return conn
}

func videoPacket(sim jtid.SIM1078, ch uint8, dt jt1078.DataType, frag jt1078.Fragment, payload []byte) *jt1078.Packet {
	return &jt1078.Packet{
		PayloadType: jt1078.PayloadH264, SIM: sim, Channel: ch,
		DataType: dt, Fragment: frag, Timestamp: 1756300000000, Payload: payload,
	}
}

// TestStreamReachesSubscriber is the whole media path: a terminal connects,
// pushes fragmented H.264, and an attached viewer receives assembled frames
// addressed by the canonical device identity rather than the wire identifier.
func TestStreamReachesSubscriber(t *testing.T) {
	r := newRelay(t, media.DefaultConfig())

	addr, sub := r.Allocate(media.LiveViewRequest{
		Device: testDevice, Channel: 1, SubStream: true,
	})
	defer sub.Close()

	conn := pushStream(t, addr, []*jt1078.Packet{
		videoPacket(testSIM, 1, jt1078.DataVideoI, jt1078.FragmentFirst, []byte("key-")),
		videoPacket(testSIM, 1, jt1078.DataVideoI, jt1078.FragmentLast, []byte("frame")),
		videoPacket(testSIM, 1, jt1078.DataVideoP, jt1078.FragmentWhole, []byte("delta")),
	})
	defer func() { _ = conn.Close() }()

	first := receive(t, sub, 2*time.Second)
	if string(first.Data) != "key-frame" {
		t.Errorf("first frame = %q, want %q", first.Data, "key-frame")
	}
	if !first.Keyframe() {
		t.Error("first frame did not report as a keyframe; a viewer could not start decoding")
	}
	if first.Packets != 2 {
		t.Errorf("Packets = %d, want 2", first.Packets)
	}

	second := receive(t, sub, 2*time.Second)
	if string(second.Data) != "delta" {
		t.Errorf("second frame = %q, want %q", second.Data, "delta")
	}

	// The session must be keyed by the canonical identity, not the twelve-digit
	// wire identifier — that mapping is the whole point of the registry.
	s, ok := r.Session(media.StreamKey{Device: testDevice, Channel: 1})
	if !ok {
		t.Fatal("no session recorded for the canonical device identity")
	}
	if s.SIM != testSIM {
		t.Errorf("SIM = %q, want %q", s.SIM, testSIM)
	}
	if got := s.Stats().Keyframes; got != 1 {
		t.Errorf("Keyframes = %d, want 1", got)
	}
}

// TestUnprovisionedStreamIsRefused is the misrouting guard. A media identifier
// that resolves to nothing must be rejected, never guessed at: guessing is how
// one vehicle's video reaches a viewer who asked for another.
func TestUnprovisionedStreamIsRefused(t *testing.T) {
	r := newRelay(t, media.DefaultConfig())
	addr := r.Addr().String()

	conn := pushStream(t, addr, []*jt1078.Packet{
		videoPacket("999999999999", 1, jt1078.DataVideoI, jt1078.FragmentWhole, []byte("stolen")),
	})
	defer func() { _ = conn.Close() }()

	waitFor(t, 2*time.Second, func() bool { return r.Rejected() > 0 })
	if r.Live() != 0 {
		t.Errorf("Live() = %d, want 0 for an unprovisioned stream", r.Live())
	}
	if len(r.Sessions()) != 0 {
		t.Errorf("relay recorded %d sessions for an unprovisioned identity", len(r.Sessions()))
	}
}

// TestH265IsRefusedForLive pins ADR-0013 at the relay boundary. Accepting it
// would mean either transcoding, which this system cannot afford at scale, or
// delivering something the browser renders as a black rectangle.
func TestH265IsRefusedForLive(t *testing.T) {
	r := newRelay(t, media.DefaultConfig())

	p := videoPacket(testSIM, 1, jt1078.DataVideoI, jt1078.FragmentWhole, []byte("h265"))
	p.PayloadType = jt1078.PayloadH265

	conn := pushStream(t, r.Addr().String(), []*jt1078.Packet{p})
	defer func() { _ = conn.Close() }()

	waitFor(t, 2*time.Second, func() bool { return r.Rejected() > 0 })
	if r.Live() != 0 {
		t.Errorf("Live() = %d, want 0 for an undeliverable codec", r.Live())
	}
}

// TestH265AcceptedWhenPolicyRelaxed shows the refusal is policy rather than an
// inability to parse: recorded H.265 pulled off an SD card is legitimate.
func TestH265AcceptedWhenPolicyRelaxed(t *testing.T) {
	cfg := media.DefaultConfig()
	cfg.RequireBrowserPlayable = false
	r := newRelay(t, cfg)

	addr, sub := r.Allocate(media.LiveViewRequest{Device: testDevice, Channel: 1})
	defer sub.Close()

	p := videoPacket(testSIM, 1, jt1078.DataVideoI, jt1078.FragmentWhole, []byte("h265-frame"))
	p.PayloadType = jt1078.PayloadH265

	conn := pushStream(t, addr, []*jt1078.Packet{p})
	defer func() { _ = conn.Close() }()

	frame := receive(t, sub, 2*time.Second)
	if string(frame.Data) != "h265-frame" {
		t.Errorf("Data = %q", frame.Data)
	}
}

// TestSlowSubscriberIsDroppedNotBuffered pins the realtime policy. Buffering a
// viewer that cannot keep up grows the delay without ever recovering, and would
// let one stalled viewer slow the stream for everyone.
func TestSlowSubscriberIsDroppedNotBuffered(t *testing.T) {
	cfg := media.DefaultConfig()
	cfg.SubscriberQueue = 2
	r := newRelay(t, cfg)

	addr, sub := r.Allocate(media.LiveViewRequest{Device: testDevice, Channel: 1})
	defer sub.Close()

	// Push far more frames than the viewer's queue can hold, and never read.
	var packets []*jt1078.Packet
	for range 30 {
		packets = append(packets, videoPacket(testSIM, 1, jt1078.DataVideoP, jt1078.FragmentWhole, []byte("frame")))
	}
	conn := pushStream(t, addr, packets)
	defer func() { _ = conn.Close() }()

	waitFor(t, 2*time.Second, func() bool { return sub.Dropped() > 0 })

	s, ok := r.Session(media.StreamKey{Device: testDevice, Channel: 1})
	if !ok {
		t.Fatal("session absent")
	}
	// The stream itself must have kept flowing despite the stalled viewer.
	if got := s.Stats().Frames; got < 10 {
		t.Errorf("stream delivered %d frames; a slow viewer stalled it", got)
	}
	t.Logf("delivered %d frames, viewer dropped %d", s.Stats().Frames, sub.Dropped())
}

func TestChannelsAreSeparateStreams(t *testing.T) {
	r := newRelay(t, media.DefaultConfig())

	addr, front := r.Allocate(media.LiveViewRequest{Device: testDevice, Channel: 1})
	defer front.Close()
	_, cabin := r.Allocate(media.LiveViewRequest{Device: testDevice, Channel: 2})
	defer cabin.Close()

	c1 := pushStream(t, addr, []*jt1078.Packet{
		videoPacket(testSIM, 1, jt1078.DataVideoI, jt1078.FragmentWhole, []byte("front-view")),
	})
	defer func() { _ = c1.Close() }()
	c2 := pushStream(t, addr, []*jt1078.Packet{
		videoPacket(testSIM, 2, jt1078.DataVideoI, jt1078.FragmentWhole, []byte("cabin-view")),
	})
	defer func() { _ = c2.Close() }()

	if got := receive(t, front, 2*time.Second); string(got.Data) != "front-view" {
		t.Errorf("channel 1 received %q", got.Data)
	}
	if got := receive(t, cabin, 2*time.Second); string(got.Data) != "cabin-view" {
		t.Errorf("channel 2 received %q", got.Data)
	}
}

func TestCapacityRefusesNewStreams(t *testing.T) {
	cfg := media.DefaultConfig()
	cfg.MaxSessions = 1
	r := newRelay(t, cfg)
	addr := r.Addr().String()

	c1 := pushStream(t, addr, []*jt1078.Packet{
		videoPacket(testSIM, 1, jt1078.DataVideoI, jt1078.FragmentWhole, []byte("first")),
	})
	defer func() { _ = c1.Close() }()
	waitFor(t, 2*time.Second, func() bool { return r.Live() == 1 })

	c2 := pushStream(t, addr, []*jt1078.Packet{
		videoPacket(testSIM, 2, jt1078.DataVideoI, jt1078.FragmentWhole, []byte("second")),
	})
	defer func() { _ = c2.Close() }()

	waitFor(t, 2*time.Second, func() bool { return r.Rejected() > 0 || r.Refused() > 0 })
	if r.Live() > 1 {
		t.Errorf("Live() = %d, beyond the configured maximum of 1", r.Live())
	}
}

// TestGarbageBeforeStreamRecovers covers a mid-stream resync, which is the only
// recovery this transport offers.
func TestGarbageBeforeStreamRecovers(t *testing.T) {
	r := newRelay(t, media.DefaultConfig())

	addr, sub := r.Allocate(media.LiveViewRequest{Device: testDevice, Channel: 1})
	defer sub.Close()

	conn, err := dial(t, addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.Write([]byte("this is not a media packet")); err != nil {
		t.Fatalf("write garbage: %v", err)
	}
	good, err := jt1078.Append(nil, videoPacket(testSIM, 1, jt1078.DataVideoI, jt1078.FragmentWhole, []byte("recovered")))
	if err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	if _, err := conn.Write(good); err != nil {
		t.Fatalf("write packet: %v", err)
	}

	frame := receive(t, sub, 2*time.Second)
	if string(frame.Data) != "recovered" {
		t.Errorf("Data = %q, want %q", frame.Data, "recovered")
	}
}

func dial(t *testing.T, addr string) (net.Conn, error) {
	t.Helper()
	return (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
}

func receive(t *testing.T, sub *media.Subscriber, limit time.Duration) *jt1078.Frame {
	t.Helper()
	select {
	case frame, ok := <-sub.Frames:
		if !ok {
			t.Fatal("subscription closed before a frame arrived")
		}
		return frame
	case <-time.After(limit):
		t.Fatalf("no frame within %s", limit)
		return nil
	}
}

func waitFor(t *testing.T, limit time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", limit)
}
