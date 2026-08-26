package console_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/internal/console"
)

func newConsole(t *testing.T, apiBase, mediaBase string) *httptest.Server {
	t.Helper()
	srv, err := console.New(console.Config{
		Addr: "127.0.0.1:0", APIBase: apiBase, MediaBase: mediaBase,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func get(t *testing.T, base, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+path, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// TestUIIsServedFromTheBinary is the point of embedding: no build step, no
// asset directory to deploy, nothing to get out of sync with the binary.
func TestUIIsServedFromTheBinary(t *testing.T) {
	ts := newConsole(t, "http://127.0.0.1:1", "")

	for _, tc := range []struct{ path, contains string }{
		{"/", "jt&nbsp;console"},
		{"/style.css", "--bg:"},
		{"/app.js", "connectStream"},
	} {
		status, body := get(t, ts.URL, tc.path)
		if status != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", tc.path, status)
			continue
		}
		if !strings.Contains(body, tc.contains) {
			t.Errorf("GET %s did not serve the expected asset", tc.path)
		}
	}
}

func TestAssetsAreEmbedded(t *testing.T) {
	names := console.AssetNames()
	want := map[string]bool{"index.html": false, "style.css": false, "app.js": false}
	for _, n := range names {
		if _, ok := want[n]; ok {
			want[n] = true
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("%s is not embedded; the binary would serve a 404", name)
		}
	}
}

// TestProxyForwardsIdentity checks that the API's audit trail records who
// actually issued a command rather than recording the console.
func TestProxyForwardsIdentity(t *testing.T) {
	var gotIdentity string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotIdentity = r.Header.Get("Cf-Access-Authenticated-User-Email")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	ts := newConsole(t, upstream.URL, "")

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/api/v1/fleet", nil)
	req.Header.Set("Cf-Access-Authenticated-User-Email", "operator@example.com")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if gotIdentity != "operator@example.com" {
		t.Errorf("upstream saw identity %q, want it forwarded", gotIdentity)
	}
}

// TestUnreachableUpstreamDegradesCleanly covers starting the console before the
// API is up, which is the ordinary case in a local stack.
func TestUnreachableUpstreamDegradesCleanly(t *testing.T) {
	// Port 1 is reliably closed.
	ts := newConsole(t, "http://127.0.0.1:1", "")

	status, body := get(t, ts.URL, "/api/v1/fleet")
	if status != http.StatusBadGateway {
		t.Errorf("unreachable API = %d, want 502", status)
	}
	if !strings.Contains(body, "unreachable") {
		t.Errorf("body = %q, want it to say which upstream failed", body)
	}

	// The UI itself must still load, so an operator sees a console reporting a
	// problem rather than a blank page.
	if status, _ := get(t, ts.URL, "/"); status != http.StatusOK {
		t.Errorf("UI = %d with the API down, want 200", status)
	}
}

func TestMediaProxyIsOptional(t *testing.T) {
	ts := newConsole(t, "http://127.0.0.1:1", "")
	// With no media base configured, the WHEP path is simply not routed, and
	// the file server answers instead.
	if status, _ := get(t, ts.URL, "/whep/861234567890123/1"); status == http.StatusBadGateway {
		t.Error("media proxy registered despite no media base being configured")
	}
}

func TestInvalidUpstreamIsRejectedAtStartup(t *testing.T) {
	_, err := console.New(console.Config{
		Addr: "127.0.0.1:0", APIBase: "://not a url",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil {
		t.Error("New() accepted an invalid API base URL")
	}
}

func TestShutdownWithoutServeIsSafe(t *testing.T) {
	srv, err := console.New(console.DefaultConfig(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Errorf("Shutdown() before Serve error = %v", err)
	}
}
