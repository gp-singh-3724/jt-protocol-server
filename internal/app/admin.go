package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/pprof"
	"runtime"
	"sort"
	"sync"
	"time"
)

// Admin is the operational surface every component serves: liveness,
// readiness, a statistics snapshot, and optionally pprof.
//
// It is a separate listener from anything that serves users. A gateway's
// listener carries raw JT/T 808 and has no notion of a health check; an API
// under enough load to fail readiness is under too much load to answer the
// check. Separating them means the answer to "is this process alive" does not
// queue behind the work that made you ask.
//
// Nothing here is authenticated, so the listener belongs on a private
// interface. It exposes no device identifiers: invariant 10 holds here as it
// does in the metrics store, and the counters below are aggregates by message
// identifier and failure reason, never by device.
type Admin struct {
	cfg AdminConfig
	log *slog.Logger
	srv *http.Server

	mu       sync.RWMutex
	checks   []namedCheck
	stats    []namedStat
	draining bool

	started time.Time
}

// AdminConfig parameterises an Admin.
type AdminConfig struct {
	// Addr is the listen address. Empty disables the surface entirely, which
	// is legitimate for a one-off local run and never right in a deployment.
	Addr string
	// Pprof enables the profiling endpoints. Off by default: a heap profile is
	// a copy of memory contents, which for this platform includes positions
	// and identifiers.
	Pprof bool
	// CheckTimeout bounds every readiness check together. A dependency that
	// hangs must fail the check, not hang the checker.
	CheckTimeout time.Duration
	// ReadHeaderTimeout bounds request headers.
	ReadHeaderTimeout time.Duration
}

type namedCheck struct {
	name  string
	check func(context.Context) error
}

type namedStat struct {
	name string
	fn   func() any
}

// NewAdmin constructs the surface. It serves nothing until ListenAndServe.
func NewAdmin(cfg AdminConfig, log *slog.Logger) *Admin {
	if cfg.CheckTimeout <= 0 {
		cfg.CheckTimeout = 2 * time.Second
	}
	if cfg.ReadHeaderTimeout <= 0 {
		cfg.ReadHeaderTimeout = 5 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &Admin{cfg: cfg, log: log, started: time.Now()}
}

// Ready registers a readiness check. Checks run on every /readyz request, so a
// check must be cheap and must not itself be the thing that falls over.
func (a *Admin) Ready(name string, check func(context.Context) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.checks = append(a.checks, namedCheck{name: name, check: check})
}

// Stat registers a source of counters for /stats. The function is called on
// each request, so it must return a snapshot rather than live state.
func (a *Admin) Stat(name string, fn func() any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stats = append(a.stats, namedStat{name: name, fn: fn})
}

// Drain marks the process as shutting down, so that readiness fails from here
// on. Call it at the start of shutdown, before anything is actually torn down:
// whatever is routing traffic needs time to notice, and it only notices by
// asking.
func (a *Admin) Drain() {
	a.mu.Lock()
	a.draining = true
	a.mu.Unlock()
}

// Handler builds the router, exported so that tests need no listener.
func (a *Admin) Handler() http.Handler {
	mux := http.NewServeMux()

	// Liveness answers one question: is this process able to serve at all.
	// It deliberately checks nothing else — a gateway whose Redis is down is
	// degraded, not dead, and restarting it would drop twelve thousand
	// sessions to no purpose.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("ok\n"))
	})

	mux.HandleFunc("GET /readyz", a.readyz)
	mux.HandleFunc("GET /stats", a.statsz)

	if a.cfg.Pprof {
		mux.HandleFunc("GET /debug/pprof/", pprof.Index)
		mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	}
	return mux
}

// readyResult is the body of a readiness response.
type readyResult struct {
	Ready  bool              `json:"ready"`
	Checks map[string]string `json:"checks"`
}

func (a *Admin) readyz(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	draining := a.draining
	checks := make([]namedCheck, len(a.checks))
	copy(checks, a.checks)
	a.mu.RUnlock()

	// A draining process is not ready and never will be again, so there is
	// nothing to ask its dependencies. Answering promptly matters: this is the
	// response that takes the instance out of rotation, and every second it is
	// delayed is a second of connections still being sent here.
	if draining {
		writeJSON(w, http.StatusServiceUnavailable,
			readyResult{Ready: false, Checks: map[string]string{"lifecycle": "draining"}})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), a.cfg.CheckTimeout)
	defer cancel()

	// Concurrently, so the deadline bounds the slowest check rather than their
	// sum. A component with four dependencies should not need four times the
	// budget to report that it is fine.
	type outcome struct {
		name string
		err  error
	}
	results := make(chan outcome, len(checks))
	for _, c := range checks {
		go func() {
			defer func() {
				if p := recover(); p != nil {
					results <- outcome{c.name, fmt.Errorf("check panicked: %v", p)}
				}
			}()
			results <- outcome{c.name, c.check(ctx)}
		}()
	}

	res := readyResult{Ready: true, Checks: map[string]string{}}
	for range checks {
		select {
		case o := <-results:
			if o.err != nil {
				res.Ready = false
				res.Checks[o.name] = o.err.Error()
			} else {
				res.Checks[o.name] = "ok"
			}
		case <-ctx.Done():
			res.Ready = false
			res.Checks["*"] = "readiness checks did not finish within " + a.cfg.CheckTimeout.String()
		}
	}

	status := http.StatusOK
	if !res.Ready {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, res)
}

// RuntimeStats is what every component reports about the process itself.
type RuntimeStats struct {
	UptimeSeconds float64 `json:"uptime_seconds"`
	Goroutines    int     `json:"goroutines"`
	GOMAXPROCS    int     `json:"gomaxprocs"`
	HeapAllocMiB  float64 `json:"heap_alloc_mib"`
	HeapSysMiB    float64 `json:"heap_sys_mib"`
	// TotalSysMiB is what the process has taken from the operating system,
	// which is the number that matters when sizing a container.
	TotalSysMiB  float64 `json:"total_sys_mib"`
	GCCount      uint32  `json:"gc_count"`
	GCPauseP99Ms float64 `json:"gc_pause_p99_ms"`
}

func currentRuntimeStats(since time.Time) RuntimeStats {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	// PauseNs is a 256-entry ring of recent pauses. Sorting a copy is cheap and
	// gives the tail, which is the part that shows up as a latency spike.
	pauses := make([]uint64, 0, len(m.PauseNs))
	for _, p := range m.PauseNs {
		if p > 0 {
			pauses = append(pauses, p)
		}
	}
	sort.Slice(pauses, func(i, j int) bool { return pauses[i] < pauses[j] })
	var p99 float64
	if n := len(pauses); n > 0 {
		rank := int(math.Ceil(0.99 * float64(n))) // nearest-rank, one-based
		p99 = float64(pauses[rank-1]) / 1e6
	}

	const miB = 1024 * 1024
	return RuntimeStats{
		UptimeSeconds: time.Since(since).Seconds(),
		Goroutines:    runtime.NumGoroutine(),
		GOMAXPROCS:    runtime.GOMAXPROCS(0),
		HeapAllocMiB:  float64(m.HeapAlloc) / miB,
		HeapSysMiB:    float64(m.HeapSys) / miB,
		TotalSysMiB:   float64(m.Sys) / miB,
		GCCount:       m.NumGC,
		GCPauseP99Ms:  p99,
	}
}

func (a *Admin) statsz(w http.ResponseWriter, _ *http.Request) {
	a.mu.RLock()
	sources := make([]namedStat, len(a.stats))
	copy(sources, a.stats)
	a.mu.RUnlock()

	out := map[string]any{"runtime": currentRuntimeStats(a.started)}
	for _, s := range sources {
		out[s.name] = s.fn()
	}
	writeJSON(w, http.StatusOK, out)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(body)
}

// ListenAndServe runs the surface until ctx is cancelled. An empty address is
// not an error: it means the operator asked for no surface.
func (a *Admin) ListenAndServe(ctx context.Context) error {
	if a.cfg.Addr == "" {
		a.log.Warn("no admin address given; this process serves no health check and no statistics")
		return nil
	}
	a.srv = &http.Server{
		Addr:              a.cfg.Addr,
		Handler:           a.Handler(),
		ReadHeaderTimeout: a.cfg.ReadHeaderTimeout,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	a.log.Info("admin listening", "addr", a.cfg.Addr, "pprof", a.cfg.Pprof)
	if err := a.srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown stops the surface.
func (a *Admin) Shutdown(ctx context.Context) error {
	if a.srv == nil {
		return nil
	}
	return a.srv.Shutdown(ctx)
}

// Serve starts the surface in the background and returns the two shutdown
// steps it needs, in the order they must run: the first stops advertising
// readiness, the last closes the listener once everything else has drained.
//
// Every component wants the same lines, and writing them several different
// ways is how they drift apart.
func (a *Admin) Serve(ctx context.Context) (first, last Step) {
	go func() {
		if err := a.ListenAndServe(ctx); err != nil {
			a.log.Error("admin surface failed", "err", err)
		}
	}()
	return Step{
			Name: "stop-advertising-ready",
			Do: func(context.Context) error {
				a.Drain()
				return nil
			},
		}, Step{
			Name: "close-admin",
			Do:   a.Shutdown,
		}
}
