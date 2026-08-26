// Package console serves the operator interface.
//
// The UI is plain HTML, CSS and JavaScript embedded in the binary. There is no
// build step, no node_modules, and nothing to install before `make build`
// works. That is a deliberate trade: a framework would give richer components
// and would also put a JavaScript toolchain in the path of every build and
// every deploy, which for a solo operator is a cost paid forever against a
// benefit paid once.
//
// The console is a separate binary from the API because it holds state the API
// must not: an in-memory index of every device's latest position, fed by its
// own event subscription. That is a different memory and lifecycle profile from
// a stateless request-server, and it is the first thing to shed under load.
package console

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

//go:embed ui
var uiFS embed.FS

// Config parameterises a Server.
type Config struct {
	// Addr is the listen address.
	Addr string
	// APIBase is where the platform API lives. The console proxies to it so
	// the browser makes same-origin requests and needs no CORS configuration.
	APIBase string
	// MediaBase is where WebRTC signalling lives, proxied for the same reason.
	MediaBase string
	// ReadHeaderTimeout bounds request headers.
	ReadHeaderTimeout time.Duration
}

// DefaultConfig returns a configuration pointing at local services.
func DefaultConfig() Config {
	return Config{
		Addr:              ":8081",
		APIBase:           "http://127.0.0.1:8080",
		MediaBase:         "http://127.0.0.1:8090",
		ReadHeaderTimeout: 5 * time.Second,
	}
}

// Server serves the console.
type Server struct {
	cfg Config
	log *slog.Logger
	mux *http.ServeMux
	srv *http.Server
}

// New constructs a Server.
func New(cfg Config, log *slog.Logger) (*Server, error) {
	d := DefaultConfig()
	if cfg.Addr == "" {
		cfg.Addr = d.Addr
	}
	if cfg.APIBase == "" {
		cfg.APIBase = d.APIBase
	}
	if cfg.ReadHeaderTimeout <= 0 {
		cfg.ReadHeaderTimeout = d.ReadHeaderTimeout
	}
	if log == nil {
		log = slog.Default()
	}

	s := &Server{cfg: cfg, log: log, mux: http.NewServeMux()}
	if err := s.routes(); err != nil {
		return nil, err
	}
	return s, nil
}

// Handler exposes the router.
func (s *Server) Handler() http.Handler { return s.mux }

func (s *Server) routes() error {
	ui, err := fs.Sub(uiFS, "ui")
	if err != nil {
		return err
	}
	// Registered for every method rather than "GET /": the proxy patterns below
	// are method-agnostic, and Go's router refuses a method-specific catch-all
	// alongside a more specific method-agnostic one.
	s.mux.Handle("/", http.FileServerFS(ui))

	apiURL, err := url.Parse(s.cfg.APIBase)
	if err != nil {
		return errors.New("console: invalid API base URL")
	}
	s.mux.Handle("/api/", s.proxy(apiURL, "api"))

	if s.cfg.MediaBase != "" {
		mediaURL, err := url.Parse(s.cfg.MediaBase)
		if err != nil {
			return errors.New("console: invalid media base URL")
		}
		s.mux.Handle("/whep/", s.proxy(mediaURL, "media"))
		s.mux.Handle("/streams", s.proxy(mediaURL, "media"))
	}
	return nil
}

// proxy forwards to a backend, so the browser only ever talks to one origin.
//
// Same-origin means no CORS configuration to get wrong, and it means the
// console is the single thing an identity-aware proxy has to sit in front of.
func (s *Server) proxy(target *url.URL, name string) http.Handler {
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = target.Host
			// The identity the outer proxy asserted is forwarded, so the API's
			// audit trail records who actually issued a command rather than
			// recording the console.
			for _, h := range []string{
				"Cf-Access-Authenticated-User-Email",
				"X-Forwarded-User",
				"Tailscale-User-Login",
			} {
				if v := r.In.Header.Get(h); v != "" {
					r.Out.Header.Set(h, v)
				}
			}
		},
		// FlushInterval -1 flushes every write immediately, which is what the
		// server-sent event stream needs: buffering it would leave the console
		// showing nothing until the connection closed.
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			s.log.Warn("upstream unreachable", "upstream", name, "err", err)
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"` + name + ` is unreachable"}`))
		},
	}
	return rp
}

// ListenAndServe runs until the context is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	s.srv = &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           s.mux,
		ReadHeaderTimeout: s.cfg.ReadHeaderTimeout,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	s.log.Info("console listening",
		"addr", s.cfg.Addr, "api", s.cfg.APIBase, "media", s.cfg.MediaBase)
	if err := s.srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Shutdown stops accepting and waits for in-flight requests.
func (s *Server) Shutdown(ctx context.Context) error {
	if s.srv == nil {
		return nil
	}
	return s.srv.Shutdown(ctx)
}

// AssetNames lists the embedded files, which is what the startup log reports so
// a stale build is visible.
func AssetNames() []string {
	var out []string
	_ = fs.WalkDir(uiFS, "ui", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, strings.TrimPrefix(path, "ui/"))
		}
		return nil
	})
	return out
}
