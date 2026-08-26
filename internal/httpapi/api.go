// Package httpapi serves the platform's HTTP surface: fleet state, device
// detail, position history, the alarm feed, command issuing, and the live
// streams the console subscribes to.
//
// Authentication is deliberately absent. This sits behind an identity-aware
// proxy — Cloudflare Access or Tailscale — which is both less code and more
// secure than a hand-rolled login for an internal tool. The proxy's identity
// header is trusted; see docs/04-operations/security.md.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/ch"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/pg"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Fleet reads relational state.
type Fleet interface {
	FleetStatus(ctx context.Context, tenant string, limit int) ([]pg.Status, error)
	DeviceByIMEI(ctx context.Context, imei jtid.IMEI) (pg.Device, error)
	ListDevices(ctx context.Context, tenant string, limit, offset int) ([]pg.Device, error)
	RecentAlarms(ctx context.Context, openOnly bool, limit int) ([]pg.AlarmRecord, error)
	AcknowledgeAlarm(ctx context.Context, id int64, by, note string) error
	CommandsForDevice(ctx context.Context, device jtid.CanonicalID, limit int) ([]pg.CommandRecord, error)
	DriversForDevice(ctx context.Context, device jtid.CanonicalID, limit int) ([]pg.DriverSession, error)
}

// Telemetry reads position history.
type Telemetry interface {
	Track(ctx context.Context, device jtid.CanonicalID, from, to time.Time, limit int) ([]ch.Position, error)
	Stats(ctx context.Context, since time.Time) (ch.FleetStats, error)
}

// Commands issues platform-originated messages.
type Commands interface {
	Send(ctx context.Context, device jtid.CanonicalID, body jt808.Body, source command.Source) (*command.Command, error)
	Wait(ctx context.Context, id string) (*command.Command, error)
}

// Tapper turns the per-device wire tap on and off.
//
// The tap is bounded and expiring by construction. An unbounded tap across the
// fleet would be a way to melt the gateway from its own admin interface.
type Tapper interface {
	Tap(device jtid.DeviceID808, until time.Time)
	Untap(device jtid.DeviceID808)
}

// Config parameterises a Server.
type Config struct {
	Addr string
	// ReadTimeout and WriteTimeout bound a request. WriteTimeout is zero for
	// the streaming endpoints, which is why they are served on their own mux
	// path rather than sharing these.
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
	// MaxTrackPoints caps a history query. A year of one vehicle at ten-second
	// intervals is three million points, which no browser will draw.
	MaxTrackPoints int
	// TapDuration bounds a wire tap.
	TapDuration time.Duration
	// MaxTaps bounds concurrent taps across the fleet.
	MaxTaps int
}

// DefaultConfig returns a usable configuration.
func DefaultConfig() Config {
	return Config{
		Addr:           ":8080",
		ReadTimeout:    10 * time.Second,
		WriteTimeout:   30 * time.Second,
		MaxTrackPoints: 20000,
		TapDuration:    5 * time.Minute,
		MaxTaps:        10,
	}
}

// Options bundles a Server's dependencies. Every one is optional: an API with
// no telemetry store still serves fleet state, which is what lets the local
// stack run without ClickHouse.
type Options struct {
	Fleet     Fleet
	Telemetry Telemetry
	Commands  Commands
	// Firmware holds upgrade packages. Absent, the OTA endpoints return 503
	// rather than pretending the feature exists.
	Firmware FirmwareStore
	Tapper   Tapper
	Hub      *Hub
	Logger   *slog.Logger
}

// Server is the HTTP surface.
type Server struct {
	cfg  Config
	opts Options
	log  *slog.Logger
	hub  *Hub
	mux  *http.ServeMux
	srv  *http.Server

	// activeTaps bounds concurrent wire taps and expires them, so a forgotten
	// tap cannot quietly record forever and a careless operator cannot melt
	// the gateway from its own admin interface.
	tapMu      sync.Mutex
	activeTaps map[jtid.DeviceID808]time.Time
}

// New constructs a Server.
func New(cfg Config, opts Options) *Server {
	d := DefaultConfig()
	if cfg.Addr == "" {
		cfg.Addr = d.Addr
	}
	if cfg.MaxTrackPoints <= 0 {
		cfg.MaxTrackPoints = d.MaxTrackPoints
	}
	if cfg.TapDuration <= 0 {
		cfg.TapDuration = d.TapDuration
	}
	if cfg.MaxTaps <= 0 {
		cfg.MaxTaps = d.MaxTaps
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	hub := opts.Hub
	if hub == nil {
		hub = NewHub(log)
	}

	s := &Server{
		cfg: cfg, opts: opts, log: log, hub: hub,
		mux:        http.NewServeMux(),
		activeTaps: make(map[jtid.DeviceID808]time.Time),
	}
	s.routes()
	return s
}

// Hub returns the broadcast hub, so a producer can publish into it.
func (s *Server) Hub() *Hub { return s.hub }

// Handler exposes the router, which is what lets the console embed this
// without a second listener.
func (s *Server) Handler() http.Handler { return s.withMiddleware(s.mux) }

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /api/v1/fleet", s.handleFleet)
	s.mux.HandleFunc("GET /api/v1/fleet/stats", s.handleFleetStats)
	s.mux.HandleFunc("GET /api/v1/devices", s.handleDevices)
	s.mux.HandleFunc("GET /api/v1/devices/{imei}", s.handleDevice)
	s.mux.HandleFunc("GET /api/v1/devices/{imei}/track", s.handleTrack)
	s.mux.HandleFunc("GET /api/v1/devices/{imei}/commands", s.handleDeviceCommands)
	s.mux.HandleFunc("GET /api/v1/devices/{imei}/drivers", s.handleDeviceDrivers)
	s.mux.HandleFunc("POST /api/v1/devices/{imei}/commands", s.handleIssueCommand)
	s.mux.HandleFunc("POST /api/v1/devices/{imei}/tap", s.handleTap)
	s.mux.HandleFunc("DELETE /api/v1/devices/{imei}/tap", s.handleUntap)
	s.mux.HandleFunc("GET /api/v1/commands", s.handleCommandCatalogue)
	s.mux.HandleFunc("POST /api/v1/firmware", s.handleUploadFirmware)
	s.mux.HandleFunc("GET /api/v1/firmware", s.handleListFirmware)
	s.mux.HandleFunc("GET /api/v1/alarms", s.handleAlarms)
	s.mux.HandleFunc("POST /api/v1/alarms/{id}/ack", s.handleAckAlarm)
	s.mux.HandleFunc("GET /api/v1/stream", s.handleStream)
}

// ListenAndServe runs until the context is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	s.srv = &http.Server{
		Addr:        s.cfg.Addr,
		Handler:     s.Handler(),
		ReadTimeout: s.cfg.ReadTimeout,
		// WriteTimeout is deliberately unset. The streaming endpoint holds a
		// response open indefinitely, and a write deadline would cut it.
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(_ net.Listener) context.Context { return ctx },
	}
	s.log.Info("api listening", "addr", s.cfg.Addr)
	if err := s.srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown stops accepting and waits for in-flight requests.
func (s *Server) Shutdown(ctx context.Context) error {
	s.hub.Close()
	if s.srv == nil {
		return nil
	}
	return s.srv.Shutdown(ctx)
}

// withMiddleware wraps the router with logging and panic recovery.
func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				// One bad request must not take down the process that every
				// operator is watching the fleet through.
				s.log.Error("handler panicked", "path", r.URL.Path, "panic", rec)
				writeError(w, http.StatusInternalServerError, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleFleet(w http.ResponseWriter, r *http.Request) {
	if s.opts.Fleet == nil {
		writeError(w, http.StatusServiceUnavailable, "no fleet store configured")
		return
	}
	tenant := r.URL.Query().Get("tenant")
	limit := intParam(r, "limit", 5000)

	statuses, err := s.opts.Fleet.FleetStatus(r.Context(), tenant, limit)
	if err != nil {
		s.fail(w, "fleet status", err)
		return
	}

	out := make([]fleetEntry, 0, len(statuses))
	for _, st := range statuses {
		out = append(out, fleetEntry{
			Device: string(st.Device), Plate: st.Plate, Variant: st.Variant,
			Online: st.Online, GatewayID: st.GatewayID, LastSeen: st.LastSeen,
			Latitude: st.Latitude, Longitude: st.Longitude,
			SpeedKPH: st.SpeedKPH, Heading: st.Heading,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out, "count": len(out)})
}

func (s *Server) handleFleetStats(w http.ResponseWriter, r *http.Request) {
	since := time.Now().Add(-time.Hour)
	if v := r.URL.Query().Get("since"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			since = time.Now().Add(-d)
		}
	}

	resp := map[string]any{"since": since}
	if s.opts.Telemetry != nil {
		stats, err := s.opts.Telemetry.Stats(r.Context(), since)
		if err != nil {
			s.fail(w, "fleet stats", err)
			return
		}
		resp["devices_reporting"] = stats.Devices
		resp["positions"] = stats.Positions
		resp["alarms"] = stats.Alarms
		resp["last_ingested"] = stats.LastIngested
	}
	if s.opts.Fleet != nil {
		statuses, err := s.opts.Fleet.FleetStatus(r.Context(), "", 100000)
		if err == nil {
			var online int
			for _, st := range statuses {
				if st.Online {
					online++
				}
			}
			resp["provisioned"] = len(statuses)
			resp["online"] = online
		}
	}
	resp["subscribers"] = s.hub.Subscribers()
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	if s.opts.Fleet == nil {
		writeError(w, http.StatusServiceUnavailable, "no fleet store configured")
		return
	}
	devices, err := s.opts.Fleet.ListDevices(r.Context(),
		r.URL.Query().Get("tenant"), intParam(r, "limit", 100), intParam(r, "offset", 0))
	if err != nil {
		s.fail(w, "list devices", err)
		return
	}

	out := make([]deviceEntry, 0, len(devices))
	for _, d := range devices {
		out = append(out, newDeviceEntry(d))
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out, "count": len(out)})
}

func (s *Server) handleDevice(w http.ResponseWriter, r *http.Request) {
	if s.opts.Fleet == nil {
		writeError(w, http.StatusServiceUnavailable, "no fleet store configured")
		return
	}
	imei := jtid.IMEI(r.PathValue("imei"))
	d, err := s.opts.Fleet.DeviceByIMEI(r.Context(), imei)
	if errors.Is(err, pg.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such device")
		return
	}
	if err != nil {
		s.fail(w, "device detail", err)
		return
	}
	writeJSON(w, http.StatusOK, newDeviceEntry(d))
}

func (s *Server) handleTrack(w http.ResponseWriter, r *http.Request) {
	if s.opts.Telemetry == nil {
		writeError(w, http.StatusServiceUnavailable, "no telemetry store configured")
		return
	}
	device := jtid.CanonicalID(r.PathValue("imei"))

	to := time.Now()
	from := to.Add(-time.Hour)
	if v := r.URL.Query().Get("from"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			from = t
		}
	}
	if v := r.URL.Query().Get("to"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			to = t
		}
	}

	limit := intParam(r, "limit", 5000)
	// A year of one vehicle at ten-second intervals is three million points.
	// Capping is not a nicety: no browser will draw that, and streaming it
	// would occupy the API for minutes.
	if limit > s.cfg.MaxTrackPoints {
		limit = s.cfg.MaxTrackPoints
	}

	points, err := s.opts.Telemetry.Track(r.Context(), device, from, to, limit)
	if err != nil {
		s.fail(w, "track", err)
		return
	}

	out := make([]trackPoint, 0, len(points))
	for _, p := range points {
		out = append(out, trackPoint{
			At: p.IngestedAt, OccurredAt: p.OccurredAt,
			Latitude: p.Latitude, Longitude: p.Longitude,
			SpeedKPH: p.SpeedKPH, Heading: p.Heading,
			Alarm: p.Alarm, Positioned: p.Positioned,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device": string(device), "from": from, "to": to,
		"points": out, "count": len(out), "truncated": len(out) >= limit,
	})
}

func (s *Server) handleAlarms(w http.ResponseWriter, r *http.Request) {
	if s.opts.Fleet == nil {
		writeError(w, http.StatusServiceUnavailable, "no fleet store configured")
		return
	}
	openOnly := r.URL.Query().Get("open") == "true"
	alarms, err := s.opts.Fleet.RecentAlarms(r.Context(), openOnly, intParam(r, "limit", 100))
	if err != nil {
		s.fail(w, "alarms", err)
		return
	}

	out := make([]alarmEntry, 0, len(alarms))
	for _, a := range alarms {
		out = append(out, alarmEntry{
			ID: a.ID, Device: string(a.Device), Kind: a.Kind, AlarmBits: a.AlarmBits,
			OccurredAt: a.OccurredAt, IngestedAt: a.IngestedAt,
			Latitude: a.Latitude, Longitude: a.Longitude, Acknowledged: a.Acknowledged,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"alarms": out, "count": len(out)})
}

func (s *Server) handleAckAlarm(w http.ResponseWriter, r *http.Request) {
	if s.opts.Fleet == nil {
		writeError(w, http.StatusServiceUnavailable, "no fleet store configured")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid alarm id")
		return
	}

	var body struct {
		Note string `json:"note"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	if err := s.opts.Fleet.AcknowledgeAlarm(r.Context(), id, callerIdentity(r), body.Note); err != nil {
		if errors.Is(err, pg.ErrNotFound) {
			writeError(w, http.StatusNotFound, "no such alarm")
			return
		}
		s.fail(w, "acknowledge alarm", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "acknowledged"})
}

func (s *Server) fail(w http.ResponseWriter, what string, err error) {
	// The message reaching the client is deliberately generic: a store error
	// can carry a DSN or a query, and this surface is not the place for either.
	s.log.Error("request failed", "operation", what, "err", err)
	writeError(w, http.StatusInternalServerError, what+" failed")
}

// callerIdentity reads the identity the proxy asserted.
//
// This is trusted because the API is only reachable through that proxy. If it
// were ever exposed directly, this header would be forgeable — which is why
// the deployment note in docs/04-operations/security.md is not optional.
func callerIdentity(r *http.Request) string {
	for _, h := range []string{"Cf-Access-Authenticated-User-Email", "X-Forwarded-User", "Tailscale-User-Login"} {
		if v := r.Header.Get(h); v != "" {
			return v
		}
	}
	return "anonymous"
}

func intParam(r *http.Request, name string, fallback int) int {
	v := r.URL.Query().Get(name)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
