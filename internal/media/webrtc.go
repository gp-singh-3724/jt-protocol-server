package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
	pionmedia "github.com/pion/webrtc/v4/pkg/media"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// WebRTC errors.
var (
	// ErrNoStream means nothing is publishing for that device and channel.
	ErrNoStream = errors.New("media: no stream for that device and channel")
	// ErrTooManyViewers means the relay is at its viewer ceiling.
	ErrTooManyViewers = errors.New("media: viewer limit reached")
)

// WebRTCConfig parameterises the browser delivery path.
type WebRTCConfig struct {
	// Addr is the signalling listen address.
	Addr string
	// ICEServers are STUN or TURN servers. A viewer on the same network as the
	// relay needs none; anything else needs at least STUN.
	ICEServers []string
	// MaxViewers bounds concurrent peer connections across the relay.
	MaxViewers int
	// KeyframeWait bounds how long a new viewer waits for a key frame before
	// being told to try again.
	//
	// A decoder cannot start mid-GOP, so sending predicted frames to a viewer
	// that has not seen a key frame produces a grey rectangle rather than
	// video. Waiting is correct; waiting forever is not.
	KeyframeWait time.Duration
	// FrameDuration is the presentation interval handed to the sample writer.
	// The 1078 header carries a millisecond timestamp, but firmware clocks
	// vary enough that a nominal rate produces steadier playback.
	FrameDuration time.Duration
}

// DefaultWebRTCConfig returns a configuration for 30fps H.264.
func DefaultWebRTCConfig() WebRTCConfig {
	return WebRTCConfig{
		Addr:          ":8090",
		ICEServers:    []string{"stun:stun.l.google.com:19302"},
		MaxViewers:    500,
		KeyframeWait:  10 * time.Second,
		FrameDuration: 33 * time.Millisecond,
	}
}

// WebRTCServer converts assembled frames into browser-playable streams.
//
// It transmuxes only. H.264 access units are repackaged into RTP by Pion's
// sample writer and never re-encoded, which is what keeps a relay node bounded
// by its network interface rather than its CPU. It is also why H.265 is
// refused upstream: there is nothing here that could convert it.
type WebRTCServer struct {
	cfg   WebRTCConfig
	relay *Relay
	log   *slog.Logger
	api   *webrtc.API

	viewers atomic.Int64
	started atomic.Uint64
	failed  atomic.Uint64

	mu       sync.Mutex
	sessions map[string]*viewerSession

	srv *http.Server
}

type viewerSession struct {
	id     string
	key    StreamKey
	pc     *webrtc.PeerConnection
	sub    *Subscriber
	cancel context.CancelFunc
}

// NewWebRTCServer constructs the delivery path.
func NewWebRTCServer(cfg WebRTCConfig, relay *Relay, log *slog.Logger) (*WebRTCServer, error) {
	if relay == nil {
		return nil, errors.New("media: a relay is required")
	}
	d := DefaultWebRTCConfig()
	if cfg.Addr == "" {
		cfg.Addr = d.Addr
	}
	if cfg.MaxViewers <= 0 {
		cfg.MaxViewers = d.MaxViewers
	}
	if cfg.KeyframeWait <= 0 {
		cfg.KeyframeWait = d.KeyframeWait
	}
	if cfg.FrameDuration <= 0 {
		cfg.FrameDuration = d.FrameDuration
	}
	if len(cfg.ICEServers) == 0 {
		cfg.ICEServers = d.ICEServers
	}
	if log == nil {
		log = slog.Default()
	}

	// A media engine restricted to what the devices actually emit. Registering
	// codecs the relay cannot deliver would let a browser negotiate one and
	// then receive nothing.
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		},
		PayloadType: 102,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, fmt.Errorf("media: register H.264: %w", err)
	}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypePCMA, ClockRate: 8000, Channels: 1,
		},
		PayloadType: 8,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, fmt.Errorf("media: register G.711A: %w", err)
	}

	return &WebRTCServer{
		cfg: cfg, relay: relay, log: log,
		api:      webrtc.NewAPI(webrtc.WithMediaEngine(m)),
		sessions: make(map[string]*viewerSession),
	}, nil
}

// Viewers reports concurrent peer connections.
func (s *WebRTCServer) Viewers() int64 { return s.viewers.Load() }

// Stats reports session counters.
func (s *WebRTCServer) Stats() (started, failed uint64) {
	return s.started.Load(), s.failed.Load()
}

// Handler returns the signalling routes.
//
// WHEP: a browser POSTs an SDP offer and receives an answer. One request, no
// WebSocket, no signalling protocol of our own to maintain.
func (s *WebRTCServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /whep/{device}/{channel}", s.handleWHEP)
	mux.HandleFunc("DELETE /whep/{session}", s.handleTeardown)
	mux.HandleFunc("GET /streams", s.handleStreams)
	return mux
}

// ListenAndServe runs the signalling server.
func (s *WebRTCServer) ListenAndServe(ctx context.Context) error {
	s.srv = &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	s.log.Info("webrtc signalling listening", "addr", s.cfg.Addr)
	if err := s.srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown closes every viewer session and stops signalling.
func (s *WebRTCServer) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	sessions := make([]*viewerSession, 0, len(s.sessions))
	for _, sess := range s.sessions {
		sessions = append(sessions, sess)
	}
	s.mu.Unlock()

	for _, sess := range sessions {
		s.closeSession(sess.id)
	}
	if s.srv == nil {
		return nil
	}
	return s.srv.Shutdown(ctx)
}

func (s *WebRTCServer) handleWHEP(w http.ResponseWriter, r *http.Request) {
	if s.viewers.Load() >= int64(s.cfg.MaxViewers) {
		http.Error(w, ErrTooManyViewers.Error(), http.StatusServiceUnavailable)
		return
	}

	device := jtid.CanonicalID(r.PathValue("device"))
	channel, err := parseChannel(r.PathValue("channel"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	offer, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		http.Error(w, "cannot read offer", http.StatusBadRequest)
		return
	}

	answer, sessionID, err := s.start(r.Context(), device, channel, string(offer))
	if err != nil {
		s.failed.Add(1)
		status := http.StatusInternalServerError
		if errors.Is(err, ErrNoStream) {
			status = http.StatusNotFound
		}
		s.log.Warn("whep setup failed", "channel", channel, "err", err)
		http.Error(w, err.Error(), status)
		return
	}

	w.Header().Set("Content-Type", "application/sdp")
	w.Header().Set("Location", "/whep/"+sessionID)
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte(answer))
}

// start negotiates one viewer session and begins pumping frames into it.
func (s *WebRTCServer) start(ctx context.Context, device jtid.CanonicalID, channel uint8, offer string) (string, string, error) {
	key := StreamKey{Device: device, Channel: channel}

	// Subscribing before checking the session is deliberate: it closes the race
	// where a terminal connects and delivers its first key frame between the
	// check and the subscription.
	sub := s.relay.Subscribe(key)

	if _, live := s.relay.Session(key); !live {
		// A stream that has not started yet is not an error — the platform has
		// only just told the device where to connect — but a viewer cannot be
		// held open indefinitely waiting for a device that may never arrive.
		s.log.Debug("viewer attached before the stream started", "channel", channel)
	}

	pc, err := s.api.NewPeerConnection(webrtc.Configuration{
		ICEServers: []webrtc.ICEServer{{URLs: s.cfg.ICEServers}},
	})
	if err != nil {
		sub.Close()
		return "", "", fmt.Errorf("media: create peer connection: %w", err)
	}

	track, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264},
		"video", "jt-"+string(device))
	if err != nil {
		_ = pc.Close()
		sub.Close()
		return "", "", fmt.Errorf("media: create track: %w", err)
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		_ = pc.Close()
		sub.Close()
		return "", "", fmt.Errorf("media: add track: %w", err)
	}

	// Receiver reports must be drained or the transport stalls. Nothing is done
	// with them beyond that: there is no bitrate to adapt, since the relay
	// forwards what the device sends.
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer, SDP: offer,
	}); err != nil {
		_ = pc.Close()
		sub.Close()
		return "", "", fmt.Errorf("media: set remote description: %w", err)
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		_ = pc.Close()
		sub.Close()
		return "", "", fmt.Errorf("media: create answer: %w", err)
	}

	// Gathering is completed before answering rather than trickled. One
	// request-response is the whole point of WHEP, and a viewer on a LAN
	// gathers in milliseconds.
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		_ = pc.Close()
		sub.Close()
		return "", "", fmt.Errorf("media: set local description: %w", err)
	}
	select {
	case <-gathered:
	case <-time.After(5 * time.Second):
		// Proceed with what was gathered. A partial candidate set often still
		// connects, and failing here would turn a slow STUN server into a
		// broken viewer.
		s.log.Debug("ice gathering timed out; answering with partial candidates")
	case <-ctx.Done():
		_ = pc.Close()
		sub.Close()
		return "", "", ctx.Err()
	}

	sessionID := newSessionID()
	pumpCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	sess := &viewerSession{id: sessionID, key: key, pc: pc, sub: sub, cancel: cancel}

	s.mu.Lock()
	s.sessions[sessionID] = sess
	s.mu.Unlock()
	s.viewers.Add(1)
	s.started.Add(1)

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateFailed,
			webrtc.PeerConnectionStateClosed,
			webrtc.PeerConnectionStateDisconnected:
			s.closeSession(sessionID)
		case webrtc.PeerConnectionStateUnknown,
			webrtc.PeerConnectionStateNew,
			webrtc.PeerConnectionStateConnecting,
			webrtc.PeerConnectionStateConnected:
			// Still establishing or healthy; nothing to tear down.
		}
	})

	go s.pump(pumpCtx, sess, track)

	s.log.Info("viewer attached", "session", sessionID, "channel", channel)
	return pc.LocalDescription().SDP, sessionID, nil
}

// pump forwards assembled frames into the peer connection.
func (s *WebRTCServer) pump(ctx context.Context, sess *viewerSession, track *webrtc.TrackLocalStaticSample) {
	defer s.closeSession(sess.id)

	// A decoder cannot start mid-GOP, so predicted frames are discarded until
	// a key frame arrives. Sending them anyway produces a grey rectangle that
	// looks like a broken relay rather than a waiting one.
	var synced bool
	deadline := time.NewTimer(s.cfg.KeyframeWait)
	defer deadline.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			if !synced {
				s.log.Warn("no key frame within the wait window; dropping viewer",
					"session", sess.id, "waited", s.cfg.KeyframeWait)
				return
			}
		case <-sess.sub.Done():
			return
		case frame := <-sess.sub.Frames:
			if !frame.DataType.Video() {
				// Audio is registered but not yet pumped; the samples would
				// need their own track and clock.
				continue
			}
			if !synced {
				if !frame.Keyframe() {
					continue
				}
				synced = true
				s.log.Debug("viewer synced on a key frame", "session", sess.id)
			}
			if err := track.WriteSample(pionmedia.Sample{
				Data:     frame.Data,
				Duration: s.cfg.FrameDuration,
			}); err != nil {
				if !errors.Is(err, io.ErrClosedPipe) {
					s.log.Debug("sample write failed", "session", sess.id, "err", err)
				}
				return
			}
		}
	}
}

func (s *WebRTCServer) closeSession(id string) {
	s.mu.Lock()
	sess, ok := s.sessions[id]
	if ok {
		delete(s.sessions, id)
	}
	s.mu.Unlock()
	if !ok {
		return
	}

	sess.cancel()
	sess.sub.Close()
	_ = sess.pc.Close()
	s.viewers.Add(-1)
	s.log.Info("viewer detached", "session", id, "dropped_frames", sess.sub.Dropped())
}

func (s *WebRTCServer) handleTeardown(w http.ResponseWriter, r *http.Request) {
	s.closeSession(r.PathValue("session"))
	w.WriteHeader(http.StatusNoContent)
}

// handleStreams lists what is currently publishing, which is what a console
// uses to decide whether a live-view button can work.
func (s *WebRTCServer) handleStreams(w http.ResponseWriter, _ *http.Request) {
	type entry struct {
		Device      string    `json:"device"`
		Channel     uint8     `json:"channel"`
		Codec       string    `json:"codec"`
		Frames      uint64    `json:"frames"`
		Keyframes   uint64    `json:"keyframes"`
		Subscribers int       `json:"subscribers"`
		LastFrame   time.Time `json:"last_frame,omitzero"`
	}

	sessions := s.relay.Sessions()
	out := make([]entry, 0, len(sessions))
	for _, sess := range sessions {
		st := sess.Stats()
		out = append(out, entry{
			Device: string(sess.Key.Device), Channel: sess.Key.Channel,
			Codec: sess.PayloadType.String(), Frames: st.Frames,
			Keyframes: st.Keyframes, Subscribers: st.Subscribers, LastFrame: st.LastFrame,
		})
	}
	writeJSONResponse(w, map[string]any{"streams": out, "viewers": s.Viewers()})
}

func parseChannel(s string) (uint8, error) {
	if s == "" {
		return 0, errors.New("media: channel is required")
	}
	var n int
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("media: invalid channel %q", s)
		}
		n = n*10 + int(r-'0')
		if n > 255 {
			return 0, fmt.Errorf("media: channel %q out of range", s)
		}
	}
	return uint8(n), nil
}

const sessionAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

func newSessionID() string {
	var b strings.Builder
	b.Grow(16)
	for range 16 {
		b.WriteByte(sessionAlphabet[randIntn(len(sessionAlphabet))])
	}
	return b.String()
}
