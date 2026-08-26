package httpapi

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Event is one message pushed to a subscribed console.
type Event struct {
	Kind string          `json:"kind"`
	At   time.Time       `json:"at"`
	Data json.RawMessage `json:"data"`
}

// Event kinds the hub broadcasts.
const (
	EventPosition = "position"
	EventAlarm    = "alarm"
	EventDevice   = "device"
	EventFrame    = "frame"
)

// Hub fans events out to subscribed consoles.
//
// Server-sent events rather than WebSockets: this traffic is one-directional,
// SSE reconnects on its own, and it needs no upgrade handshake or third-party
// library. The console's commands go over ordinary POSTs, which is where a
// bidirectional channel would otherwise have been used for no gain.
type Hub struct {
	log *slog.Logger

	mu   sync.RWMutex
	subs map[*subscriber]struct{}

	delivered atomic.Uint64
	dropped   atomic.Uint64
	closed    atomic.Bool
}

type subscriber struct {
	ch chan Event
	// device, when set, narrows this subscription to one vehicle. The fleet
	// map wants everything; a device detail page wants one.
	device jtid.CanonicalID
	// kinds, when non-empty, narrows to particular event kinds.
	kinds map[string]bool
}

// NewHub returns an empty hub.
func NewHub(log *slog.Logger) *Hub {
	if log == nil {
		log = slog.Default()
	}
	return &Hub{log: log, subs: make(map[*subscriber]struct{})}
}

// Subscribers reports how many consoles are attached.
func (h *Hub) Subscribers() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.subs)
}

// Stats reports delivery counters.
func (h *Hub) Stats() (delivered, dropped uint64) {
	return h.delivered.Load(), h.dropped.Load()
}

// Publish broadcasts an event to matching subscribers.
//
// It never blocks. A console that stops reading is dropped from rather than
// waited on: this is a live view, and one stalled browser tab must not slow
// the ingest path that feeds it.
func (h *Hub) Publish(kind string, device jtid.CanonicalID, payload any) {
	if h.closed.Load() {
		return
	}

	data, err := json.Marshal(payload)
	if err != nil {
		h.log.Warn("cannot encode broadcast payload", "kind", kind, "err", err)
		return
	}
	ev := Event{Kind: kind, At: time.Now().UTC(), Data: data}

	h.mu.RLock()
	defer h.mu.RUnlock()
	for sub := range h.subs {
		if sub.device != "" && sub.device != device {
			continue
		}
		if len(sub.kinds) > 0 && !sub.kinds[kind] {
			continue
		}
		select {
		case sub.ch <- ev:
			h.delivered.Add(1)
		default:
			h.dropped.Add(1)
		}
	}
}

func (h *Hub) add(sub *subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.subs[sub] = struct{}{}
}

func (h *Hub) remove(sub *subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subs, sub)
}

// Close stops broadcasting.
func (h *Hub) Close() {
	h.closed.Store(true)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.subs = make(map[*subscriber]struct{})
}

// handleStream serves the event stream.
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	sub := &subscriber{
		// Bounded. A console that stalls loses events rather than growing this
		// queue until the API runs out of memory.
		ch:     make(chan Event, 256),
		device: jtid.CanonicalID(r.URL.Query().Get("device")),
	}
	if kinds := r.URL.Query()["kind"]; len(kinds) > 0 {
		sub.kinds = make(map[string]bool, len(kinds))
		for _, k := range kinds {
			sub.kinds[k] = true
		}
	}

	s.hub.add(sub)
	defer s.hub.remove(sub)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// Without this an intermediary proxy will buffer the stream and the console
	// will show nothing until the connection closes.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// A comment line every fifteen seconds. Idle SSE connections are otherwise
	// reaped by proxies, and a console watching a quiet fleet is exactly the
	// case where the connection is idle.
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev := <-sub.ch:
			payload, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Kind, payload); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// handleTap turns on the per-device wire tap.
//
// This is the feature that pays for itself fastest when a device misbehaves,
// and also the one most able to hurt the gateway, so it is bounded twice: by
// how many taps may run at once and by how long each lives.
func (s *Server) handleTap(w http.ResponseWriter, r *http.Request) {
	if s.opts.Tapper == nil {
		writeError(w, http.StatusServiceUnavailable, "no wire log configured")
		return
	}

	s.tapMu.Lock()
	s.pruneTaps(time.Now())
	if len(s.activeTaps) >= s.cfg.MaxTaps {
		s.tapMu.Unlock()
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": "too many active taps", "limit": s.cfg.MaxTaps,
		})
		return
	}
	wire := jtid.DeviceID808(r.PathValue("imei"))
	until := time.Now().Add(s.cfg.TapDuration)
	s.activeTaps[wire] = until
	s.tapMu.Unlock()

	s.opts.Tapper.Tap(wire, until)
	s.log.Info("wire tap started", "by", callerIdentity(r), "until", until)

	writeJSON(w, http.StatusOK, map[string]any{
		"tapping": true, "until": until, "seconds": int(s.cfg.TapDuration.Seconds()),
	})
}

func (s *Server) handleUntap(w http.ResponseWriter, r *http.Request) {
	if s.opts.Tapper == nil {
		writeError(w, http.StatusServiceUnavailable, "no wire log configured")
		return
	}
	wire := jtid.DeviceID808(r.PathValue("imei"))

	s.tapMu.Lock()
	delete(s.activeTaps, wire)
	s.tapMu.Unlock()

	s.opts.Tapper.Untap(wire)
	writeJSON(w, http.StatusOK, map[string]any{"tapping": false})
}

// pruneTaps drops expired entries. Callers hold the lock.
func (s *Server) pruneTaps(now time.Time) {
	for device, until := range s.activeTaps {
		if now.After(until) {
			delete(s.activeTaps, device)
		}
	}
}

// ActiveTaps reports how many wire taps are running.
func (s *Server) ActiveTaps() int {
	s.tapMu.Lock()
	defer s.tapMu.Unlock()
	s.pruneTaps(time.Now())
	return len(s.activeTaps)
}
