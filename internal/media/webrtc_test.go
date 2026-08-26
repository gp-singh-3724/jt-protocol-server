package media_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	netHTTP "net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/gurpreetsingh/jt-protocol-server/internal/media"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt1078"
)

func newWebRTC(t *testing.T, cfg media.WebRTCConfig) (*media.Relay, *httptest.Server) {
	t.Helper()
	relay := newRelay(t, media.DefaultConfig())
	// No STUN in tests: both ends are on loopback, and reaching out to a public
	// STUN server would make the suite depend on the internet.
	cfg.ICEServers = nil
	srv, err := media.NewWebRTCServer(cfg, relay, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewWebRTCServer() error = %v", err)
	}
	http := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		http.Close()
	})
	return relay, http
}

// browserOffer builds an SDP offer the way a browser would: recvonly video,
// with candidates gathered before sending.
func browserOffer(t *testing.T) (*webrtc.PeerConnection, string) {
	t.Helper()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatalf("NewPeerConnection() error = %v", err)
	}
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatalf("AddTransceiver() error = %v", err)
	}

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatalf("CreateOffer() error = %v", err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatalf("SetLocalDescription() error = %v", err)
	}
	select {
	case <-gathered:
	case <-time.After(5 * time.Second):
		t.Fatal("ICE gathering timed out")
	}
	return pc, pc.LocalDescription().SDP
}

// whepResult is what a caller needs from a signalling exchange. Returning this
// rather than a live *http.Response keeps the body-closing in one place.
type whepResult struct {
	status   int
	location string
	body     string
}

func postOffer(t *testing.T, base, path, offer string) whepResult {
	t.Helper()
	req, err := netHTTP.NewRequestWithContext(t.Context(), netHTTP.MethodPost,
		base+path, bytes.NewReader([]byte(offer)))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/sdp")

	resp, err := netHTTP.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, _ := io.ReadAll(resp.Body)
	return whepResult{
		status: resp.StatusCode, location: resp.Header.Get("Location"), body: string(body),
	}
}

// TestWHEPNegotiatesAndDeliversVideo is the end of the whole media path: a
// terminal pushes H.264, a browser negotiates over WHEP, and frames arrive on
// a peer connection.
func TestWHEPNegotiatesAndDeliversVideo(t *testing.T) {
	cfg := media.DefaultWebRTCConfig()
	cfg.KeyframeWait = 5 * time.Second
	relay, http := newWebRTC(t, cfg)

	pc, offer := browserOffer(t)
	defer func() { _ = pc.Close() }()

	frames := make(chan int, 8)
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			pkt, _, err := track.ReadRTP()
			if err != nil {
				return
			}
			frames <- len(pkt.Payload)
		}
	})

	res := postOffer(t, http.URL, "/whep/"+string(testDevice)+"/1", offer)
	if res.status != netHTTP.StatusCreated {
		t.Fatalf("WHEP = %d, body = %q", res.status, res.body)
	}
	if res.location == "" {
		t.Error("no Location header; a viewer cannot tear the session down")
	}

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer, SDP: res.body,
	}); err != nil {
		t.Fatalf("SetRemoteDescription() error = %v", err)
	}

	// Push a key frame followed by predicted frames, the way a device does.
	// The publisher runs on one connection and reports nothing back to the
	// test: a goroutine must not call t.Fatalf, and the assertion below is
	// what decides whether this worked.
	stop := make(chan struct{})
	defer close(stop)
	go publishFrames(relay.Addr().String(), stop)

	select {
	case n := <-frames:
		if n == 0 {
			t.Error("received an empty RTP payload")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no video reached the browser")
	}
}

// TestViewerWaitsForAKeyframe pins the sync rule. A decoder cannot start
// mid-GOP, so predicted frames are withheld until a key frame arrives —
// sending them anyway produces a grey rectangle that looks like a broken relay
// rather than a waiting one.
func TestViewerWaitsForAKeyframe(t *testing.T) {
	cfg := media.DefaultWebRTCConfig()
	cfg.KeyframeWait = 2 * time.Second
	relay, http := newWebRTC(t, cfg)

	pc, offer := browserOffer(t)
	defer func() { _ = pc.Close() }()

	res := postOffer(t, http.URL, "/whep/"+string(testDevice)+"/1", offer)
	if res.status != netHTTP.StatusCreated {
		t.Fatalf("WHEP = %d", res.status)
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer, SDP: res.body,
	}); err != nil {
		t.Fatalf("SetRemoteDescription() error = %v", err)
	}

	// Only predicted frames — never a key frame.
	conn := pushStream(t, relay.Addr().String(), []*jt1078.Packet{
		videoPacket(testSIM, 1, jt1078.DataVideoP, jt1078.FragmentWhole, h264Delta()),
		videoPacket(testSIM, 1, jt1078.DataVideoP, jt1078.FragmentWhole, h264Delta()),
	})
	defer func() { _ = conn.Close() }()

	// Nothing may reach the browser: a decoder cannot start mid-GOP, so the
	// pump withholds predicted frames until a key frame arrives.
	frames := make(chan struct{}, 1)
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if _, _, err := track.ReadRTP(); err == nil {
			select {
			case frames <- struct{}{}:
			default:
			}
		}
	})

	select {
	case <-frames:
		t.Error("predicted frames reached the browser without a key frame; the picture would be grey")
	case <-time.After(1500 * time.Millisecond):
	}
}

func TestChannelMustBeValid(t *testing.T) {
	_, http := newWebRTC(t, media.DefaultWebRTCConfig())
	pc, offer := browserOffer(t)
	defer func() { _ = pc.Close() }()

	res := postOffer(t, http.URL, "/whep/"+string(testDevice)+"/not-a-number", offer)
	if res.status != netHTTP.StatusBadRequest {
		t.Errorf("invalid channel = %d, want 400", res.status)
	}
}

func TestViewerLimitIsEnforced(t *testing.T) {
	cfg := media.DefaultWebRTCConfig()
	cfg.MaxViewers = 1
	cfg.KeyframeWait = time.Second
	_, http := newWebRTC(t, cfg)

	pc1, offer1 := browserOffer(t)
	defer func() { _ = pc1.Close() }()
	if res := postOffer(t, http.URL, "/whep/"+string(testDevice)+"/1", offer1); res.status != netHTTP.StatusCreated {
		t.Fatalf("first viewer = %d", res.status)
	}

	pc2, offer2 := browserOffer(t)
	defer func() { _ = pc2.Close() }()
	res := postOffer(t, http.URL, "/whep/"+string(testDevice)+"/1", offer2)
	if res.status != netHTTP.StatusServiceUnavailable {
		t.Errorf("second viewer = %d, want 503 at the limit", res.status)
	}
}

func TestStreamsEndpointListsPublishers(t *testing.T) {
	relay, http := newWebRTC(t, media.DefaultWebRTCConfig())

	conn := pushStream(t, relay.Addr().String(), []*jt1078.Packet{
		videoPacket(testSIM, 1, jt1078.DataVideoI, jt1078.FragmentWhole, h264Keyframe()),
	})
	defer func() { _ = conn.Close() }()
	waitFor(t, 2*time.Second, func() bool { return relay.Live() == 1 })

	req, _ := http2Request(t, http.URL+"/streams")
	resp, err := httpDo(req)
	if err != nil {
		t.Fatalf("GET /streams: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if !bytes.Contains(body, []byte(testDevice)) {
		t.Errorf("/streams did not list the publishing device: %s", body)
	}
}

func http2Request(t *testing.T, url string) (*netHTTP.Request, error) {
	t.Helper()
	return netHTTP.NewRequestWithContext(t.Context(), netHTTP.MethodGet, url, nil)
}

func httpDo(req *netHTTP.Request) (*netHTTP.Response, error) { return netHTTP.DefaultClient.Do(req) }

// publishFrames pushes a key frame then predicted frames until stopped. Errors
// are ignored deliberately: this runs off the test goroutine, and the test's
// own assertion is what reports failure.
func publishFrames(addr string, stop <-chan struct{}) {
	time.Sleep(300 * time.Millisecond)

	send := func(pkt *jt1078.Packet) {
		wire, err := jt1078.Append(nil, pkt)
		if err != nil {
			return
		}
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(context.Background(), "tcp", addr)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = conn.Write(wire)
		// The relay reads until the peer closes, so a brief pause lets the
		// frame be consumed before the connection goes away.
		time.Sleep(30 * time.Millisecond)
	}

	send(videoPacket(testSIM, 1, jt1078.DataVideoI, jt1078.FragmentWhole, h264Keyframe()))
	for {
		select {
		case <-stop:
			return
		default:
		}
		send(videoPacket(testSIM, 1, jt1078.DataVideoP, jt1078.FragmentWhole, h264Delta()))
	}
}

// h264Keyframe returns a minimal IDR access unit. It is not decodable video —
// nothing here decodes it — but it exercises the packetiser with realistic NAL
// framing.
func h264Keyframe() []byte {
	sps := []byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0xe0, 0x1f, 0x96, 0x54, 0x0a, 0x0f, 0xd8, 0x08, 0x80}
	pps := []byte{0x00, 0x00, 0x00, 0x01, 0x68, 0xce, 0x3c, 0x80}
	idr := append([]byte{0x00, 0x00, 0x00, 0x01, 0x65}, bytes.Repeat([]byte{0x88}, 256)...)
	return append(append(sps, pps...), idr...)
}

func h264Delta() []byte {
	return append([]byte{0x00, 0x00, 0x00, 0x01, 0x41}, bytes.Repeat([]byte{0x9a}, 128)...)
}
