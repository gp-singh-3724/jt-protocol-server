package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func quietAdmin(cfg AdminConfig) *Admin {
	return NewAdmin(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	return rec.Code, rec.Body.String()
}

func TestLivenessIgnoresDependencies(t *testing.T) {
	t.Parallel()

	a := quietAdmin(AdminConfig{})
	// A dependency being down must not make the process look dead. Restarting
	// a gateway because Redis is unreachable drops every session it holds and
	// fixes nothing.
	a.Ready("redis", func(context.Context) error { return errors.New("connection refused") })

	h := a.Handler()
	if code, _ := get(t, h, "/healthz"); code != http.StatusOK {
		t.Errorf("healthz = %d, want 200 while a dependency is down", code)
	}
	if code, _ := get(t, h, "/readyz"); code != http.StatusServiceUnavailable {
		t.Errorf("readyz = %d, want 503 while a dependency is down", code)
	}
}

func TestReadinessNamesWhatFailed(t *testing.T) {
	t.Parallel()

	a := quietAdmin(AdminConfig{})
	a.Ready("postgres", func(context.Context) error { return nil })
	a.Ready("kafka", func(context.Context) error { return errors.New("no broker available") })

	code, body := get(t, a.Handler(), "/readyz")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d, want 503", code)
	}

	var res readyResult
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	if res.Ready {
		t.Error("ready = true with a failing check")
	}
	if res.Checks["postgres"] != "ok" {
		t.Errorf("postgres = %q, want ok", res.Checks["postgres"])
	}
	// The reason has to survive to the response: an operator reading a 503
	// needs to know which dependency, not merely that there was one.
	if !strings.Contains(res.Checks["kafka"], "no broker") {
		t.Errorf("kafka = %q, want the underlying reason", res.Checks["kafka"])
	}
}

func TestReadinessBoundsTheSlowestCheck(t *testing.T) {
	t.Parallel()

	a := quietAdmin(AdminConfig{CheckTimeout: 100 * time.Millisecond})
	a.Ready("hangs", func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})

	start := time.Now()
	code, _ := get(t, a.Handler(), "/readyz")
	elapsed := time.Since(start)

	if code != http.StatusServiceUnavailable {
		t.Errorf("code = %d, want 503 when a check hangs", code)
	}
	if elapsed > time.Second {
		t.Errorf("took %v; a hanging dependency must not hang the checker", elapsed)
	}
}

func TestReadinessChecksRunConcurrently(t *testing.T) {
	t.Parallel()

	a := quietAdmin(AdminConfig{CheckTimeout: 2 * time.Second})
	for range 4 {
		a.Ready("slow", func(context.Context) error {
			time.Sleep(150 * time.Millisecond)
			return nil
		})
	}

	start := time.Now()
	code, _ := get(t, a.Handler(), "/readyz")
	elapsed := time.Since(start)

	if code != http.StatusOK {
		t.Errorf("code = %d, want 200", code)
	}
	// Four 150ms checks in sequence would take 600ms. The deadline exists to
	// bound the slowest check, not their sum.
	if elapsed > 450*time.Millisecond {
		t.Errorf("four concurrent 150ms checks took %v; they ran in sequence", elapsed)
	}
}

func TestReadinessSurvivesAPanickingCheck(t *testing.T) {
	t.Parallel()

	a := quietAdmin(AdminConfig{})
	a.Ready("panics", func(context.Context) error { panic("dependency went badly wrong") })
	a.Ready("fine", func(context.Context) error { return nil })

	code, body := get(t, a.Handler(), "/readyz")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d, want 503", code)
	}
	if !strings.Contains(body, "panicked") {
		t.Errorf("body should report the panic, got %s", body)
	}
}

func TestStatsCarryRuntimeAndComponentCounters(t *testing.T) {
	t.Parallel()

	a := quietAdmin(AdminConfig{})
	a.Stat("gateway", func() any { return map[string]int{"sessions": 12500} })

	code, body := get(t, a.Handler(), "/stats")
	if code != http.StatusOK {
		t.Fatalf("code = %d, want 200", code)
	}

	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}

	var rt RuntimeStats
	if err := json.Unmarshal(out["runtime"], &rt); err != nil {
		t.Fatal(err)
	}
	if rt.Goroutines < 1 || rt.GOMAXPROCS < 1 {
		t.Errorf("runtime stats look wrong: %+v", rt)
	}
	if !strings.Contains(string(out["gateway"]), "12500") {
		t.Errorf("component counters missing: %s", body)
	}
}

func TestPprofIsOffUnlessAskedFor(t *testing.T) {
	t.Parallel()

	// A heap profile is a copy of memory contents, which here includes
	// positions and identifiers. It must never be on because nobody turned it
	// off.
	if code, _ := get(t, quietAdmin(AdminConfig{}).Handler(), "/debug/pprof/"); code != http.StatusNotFound {
		t.Errorf("pprof answered %d by default; it must be opt-in", code)
	}
	if code, _ := get(t, quietAdmin(AdminConfig{Pprof: true}).Handler(), "/debug/pprof/"); code != http.StatusOK {
		t.Errorf("pprof = %d when explicitly enabled, want 200", code)
	}
}

func TestAdminWithNoAddressServesNothingAndDoesNotFail(t *testing.T) {
	t.Parallel()

	a := quietAdmin(AdminConfig{})
	if err := a.ListenAndServe(context.Background()); err != nil {
		t.Fatalf("an empty address is a choice, not an error: %v", err)
	}
	if err := a.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutting down a surface that never started: %v", err)
	}
}

func TestDrainingFailsReadinessWithoutAskingDependencies(t *testing.T) {
	t.Parallel()

	asked := false
	a := quietAdmin(AdminConfig{})
	a.Ready("postgres", func(context.Context) error { asked = true; return nil })

	h := a.Handler()
	if code, _ := get(t, h, "/readyz"); code != http.StatusOK {
		t.Fatalf("code = %d before draining, want 200", code)
	}
	asked = false

	a.Drain()

	code, body := get(t, h, "/readyz")
	if code != http.StatusServiceUnavailable {
		t.Errorf("code = %d while draining, want 503", code)
	}
	if !strings.Contains(body, "draining") {
		t.Errorf("body should say why: %s", body)
	}
	if asked {
		t.Error("a draining process asked its dependencies; the answer cannot change the outcome")
	}
	// Liveness stays true: the process is still serving the connections it
	// holds, and killing it would drop them.
	if code, _ := get(t, h, "/healthz"); code != http.StatusOK {
		t.Errorf("healthz = %d while draining, want 200", code)
	}
}
