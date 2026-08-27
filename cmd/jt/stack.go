package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// runStack runs every component of the platform locally, against the backing
// services that `make dev` starts.
//
// The components run as child processes rather than as goroutines in this one.
// A single process would be smaller and would also be a different program from
// the one that ships: each component would share a metrics registry and a flag
// namespace it does not share in production, a panic in one would take the rest
// with it, and "the gateway is wedged" could not be answered by looking at a
// process. Child processes cost a few milliseconds of startup and keep the
// local stack the same shape as the deployed one.
func runStack(args []string) error {
	fs := flag.NewFlagSet("stack", flag.ExitOnError)
	postgres := fs.String("postgres", "postgres://jt:jt@127.0.0.1:5432/jt?sslmode=disable", "Postgres DSN")
	redisAddr := fs.String("redis", "127.0.0.1:6379", "Redis address")
	brokers := fs.String("brokers", "127.0.0.1:9092", "comma-separated Kafka seed brokers")
	clickhouse := fs.String("clickhouse", "127.0.0.1:9000", "ClickHouse address")
	devicesFile := fs.String("devices", "", "provisioning file; generated for --fleet if empty")
	fleet := fs.Int("fleet", 0, "generate this many devices and drive them against the gateway")
	fleetDuration := fs.Duration("fleet-duration", 0, "how long the simulated fleet runs; zero runs until interrupted")
	only := fs.String("only", "", "comma-separated subset of components to run")
	logLevel := fs.String("log-level", "info", "debug, info, warn, error")
	stopGrace := fs.Duration("stop-grace", 10*time.Second, "how long a component gets to shut down cleanly")
	readyTimeout := fs.Duration("ready-timeout", 30*time.Second, "how long a component gets to become ready before the stack gives up")
	if err := fs.Parse(args); err != nil {
		return err
	}

	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate own binary: %w", err)
	}

	// A generated fleet needs a provisioning file that the gateway, the media
	// relay and the simulator all agree on, so it is written once here.
	provisioning := *devicesFile
	if provisioning == "" && *fleet > 0 {
		genCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		provisioning, err = generateFleet(genCtx, self, *fleet)
		cancel()
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "stack: provisioned %d devices in %s\n", *fleet, provisioning)
	}

	common := []string{"-log-level", *logLevel, "-log-format", "text"}

	// An empty backend address means "run without it". The components already
	// treat it that way and say so at startup, and it makes
	// `jt stack -redis= -brokers= -only gateway,console` a working protocol
	// bring-up on a machine with no container runtime at all.
	opt := func(flag, value string) []string {
		if value == "" {
			return nil
		}
		return []string{flag, value}
	}

	// Ordered by dependency. The worker applies the schemas, so it goes first
	// and everything that reads them waits behind it.
	svcs := []*service{
		{
			name: "worker",
			args: concat([]string{
				"worker", "-snapshot-root", "var/snapshots",
				"-admin-addr", "127.0.0.1:9101",
			},
				opt("-brokers", *brokers), opt("-clickhouse", *clickhouse),
				opt("-postgres", *postgres), common),
			// The worker serves no traffic, so its admin listener is the only
			// thing that can say it is up — which is exactly what that surface
			// is for.
			readyTCP: "127.0.0.1:9101",
		},
		{
			name: "gateway",
			args: concat([]string{
				"gateway", "-addr", "127.0.0.1:7611",
				"-admin-addr", "127.0.0.1:9102",
				"-wire-log", "var/wire.jsonl", "-wire-sample", "1.0",
			}, opt("-brokers", *brokers), opt("-redis", *redisAddr), common),
			readyTCP: "127.0.0.1:9102",
		},
		{
			name: "media",
			args: concat([]string{
				"media", "-addr", "127.0.0.1:7800", "-whep-addr", "127.0.0.1:8090",
				"-admin-addr", "127.0.0.1:9103",
			}, common),
			readyTCP: "127.0.0.1:9103",
		},
		{
			name: "ftp-ingest",
			args: concat([]string{
				"ftp-ingest", "-addr", "127.0.0.1:2121",
				"-admin-addr", "127.0.0.1:9106",
				"-root", "var/uploads",
			}, common),
			readyTCP: "127.0.0.1:9106",
		},
		{
			name: "attach-ingest",
			args: concat([]string{
				"attach-ingest", "-addr", "127.0.0.1:7900",
				"-admin-addr", "127.0.0.1:9107",
				"-root", "var/attachments",
			}, opt("-redis", *redisAddr), common),
			readyTCP: "127.0.0.1:9107",
		},
		{
			name: "api",
			args: concat([]string{"api", "-addr", "127.0.0.1:8080", "-admin-addr", "127.0.0.1:9104"},
				opt("-postgres", *postgres), opt("-clickhouse", *clickhouse),
				opt("-redis", *redisAddr), common),
			readyTCP: "127.0.0.1:9104",
		},
		{
			name: "console",
			args: concat([]string{
				"console", "-addr", "127.0.0.1:8081",
				"-admin-addr", "127.0.0.1:9105",
				"-api", "http://127.0.0.1:8080", "-media", "http://127.0.0.1:8090",
			}, common),
			readyTCP: "127.0.0.1:9105",
		},
	}

	if provisioning != "" {
		for _, s := range svcs {
			if s.name == "gateway" || s.name == "media" {
				s.args = append(s.args, "-devices", provisioning)
			}
		}
	}

	if *fleet > 0 {
		sim := []string{
			"sim", "-addr", "127.0.0.1:7611",
			"-devices", strconv.Itoa(*fleet), "-ramp", "200",
			"-location-interval", "10s", "-log-level", *logLevel,
		}
		if *fleetDuration > 0 {
			sim = append(sim, "-duration", fleetDuration.String())
		}
		svcs = append(svcs, &service{name: "sim", args: sim, transient: true})
	}

	if *only != "" {
		wanted := map[string]bool{}
		for _, n := range strings.Split(*only, ",") {
			wanted[strings.TrimSpace(n)] = true
		}
		var kept []*service
		for _, s := range svcs {
			if wanted[s.name] {
				kept = append(kept, s)
			}
			delete(wanted, s.name)
		}
		for n := range wanted {
			return fmt.Errorf("stack: no component named %q", n)
		}
		svcs = kept
	}
	if len(svcs) == 0 {
		return errors.New("stack: nothing to run")
	}

	if err := os.MkdirAll("var/snapshots", 0o750); err != nil {
		return fmt.Errorf("create var directory: %w", err)
	}

	return supervise(self, svcs, *stopGrace, *readyTimeout)
}

// concat flattens argument fragments, several of which are empty depending on
// which backends were given.
func concat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// service is one child process under the stack.
type service struct {
	name string
	args []string
	// readyTCP is an address that accepting a connection proves is ready.
	// It is the component's admin listener rather than the port it serves
	// traffic on: probing the gateway's device port would record a connection
	// that no device made, and a counter that includes the health check is a
	// counter you cannot reason from.
	readyTCP string
	// transient marks a component expected to finish on its own, so its exit
	// does not bring the stack down.
	transient bool

	cmd   *exec.Cmd
	ready chan struct{}
	once  sync.Once

	// done is closed once Wait has returned, at which point state holds the
	// result. Reading cmd.ProcessState directly is a data race against the
	// goroutine in Wait, and the race is not theoretical: readiness polling
	// reads it on every tick while the child is still running.
	done  chan struct{}
	state atomic.Pointer[os.ProcessState]
}

func (s *service) markReady() { s.once.Do(func() { close(s.ready) }) }

// exited reports whether the process has been reaped, and with what.
func (s *service) exited() (*os.ProcessState, bool) {
	select {
	case <-s.done:
		return s.state.Load(), true
	default:
		return nil, false
	}
}

// supervise starts the components in order and runs until one of them fails or
// the operator interrupts.
func supervise(self string, svcs []*service, grace, readyTimeout time.Duration) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	width := 0
	for _, s := range svcs {
		if len(s.name) > width {
			width = len(s.name)
		}
	}

	exited := make(chan *service, len(svcs))
	var started []*service
	var wg sync.WaitGroup

	for _, s := range svcs {
		s.ready = make(chan struct{})
		s.done = make(chan struct{})
		s.cmd = exec.CommandContext(ctx, self, s.args...) //nolint:gosec // G204: our own binary, arguments built above
		// A process group of its own, so that stopping the stack stops each
		// component deliberately rather than relying on the terminal to
		// broadcast a signal that a non-interactive caller never sends.
		s.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		// Cancellation asks politely and then insists. This duplicates what
		// shutdown does below, on purpose: shutdown gives the components a
		// deliberate reverse order, and this catches every path that never
		// reaches it, so no child can outlive the supervisor either way.
		s.cmd.Cancel = func() error { return signalGroup(s, syscall.SIGTERM) }
		s.cmd.WaitDelay = grace

		stdout, err := s.cmd.StdoutPipe()
		if err != nil {
			return err
		}
		stderr, err := s.cmd.StderrPipe()
		if err != nil {
			return err
		}
		if err := s.cmd.Start(); err != nil {
			return fmt.Errorf("start %s: %w", s.name, err)
		}
		started = append(started, s)

		// Wait closes the pipes as soon as the child is reaped, so it must not
		// run until the readers have drained them. os/exec documents this, and
		// the cost of getting it wrong is exactly the output that matters: a
		// component that dies on startup writes its reason and exits, and the
		// reason is discarded from the pipe buffer.
		readers := &sync.WaitGroup{}
		readers.Add(2)
		go func() {
			defer readers.Done()
			prefix(s, stdout, width)
		}()
		go func() {
			defer readers.Done()
			prefix(s, stderr, width)
		}()

		wg.Add(1)
		go func() {
			defer wg.Done()
			readers.Wait()
			_ = s.cmd.Wait()
			s.state.Store(s.cmd.ProcessState)
			close(s.done)
			s.markReady() // unblock anyone waiting on a component that died
			exited <- s
		}()

		if err := waitReady(ctx, s, readyTimeout); err != nil {
			shutdown(started, grace)
			wg.Wait()
			return err
		}
	}

	banner(svcs)

	var failure error
	select {
	case <-ctx.Done():
		_, _ = fmt.Fprintln(stackErr, "\nstack: interrupted, stopping components")
	case s := <-exited:
		if s.transient {
			_, _ = fmt.Fprintf(stackErr, "stack: %s finished\n", s.name)
			// A finished simulator is the expected end of `make demo`; keep the
			// platform up so its results can be looked at.
			select {
			case <-ctx.Done():
			case s := <-exited:
				failure = exitError(s)
			}
		} else {
			failure = exitError(s)
		}
	}

	shutdown(started, grace)
	wg.Wait()
	return failure
}

// waitReady blocks until a component is accepting connections or has logged the
// line that stands in for it.
func waitReady(ctx context.Context, s *service, timeout time.Duration) error {
	if s.readyTCP == "" {
		s.markReady()
		return nil
	}
	deadline := time.Now().Add(timeout)

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var d net.Dialer
		dialCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		conn, err := d.DialContext(dialCtx, "tcp", s.readyTCP)
		cancel()
		if err == nil {
			_ = conn.Close()
			s.markReady()
			return nil
		}
		if st, done := s.exited(); done {
			return fmt.Errorf("stack: %s exited before it listened on %s: %s", s.name, s.readyTCP, st)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("stack: %s never listened on %s", s.name, s.readyTCP)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// prefix labels a component's output with its name, so one terminal carrying
// five components stays readable.
func prefix(s *service, r io.Reader, width int) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		fmt.Printf("%-*s | %s\n", width, s.name, line)
	}
}

// shutdown stops components in reverse start order, so that a component is
// never left talking to one that has already gone.
func shutdown(started []*service, grace time.Duration) {
	for i := len(started) - 1; i >= 0; i-- {
		s := started[i]
		if _, done := s.exited(); done || s.cmd.Process == nil {
			continue
		}
		_ = signalGroup(s, syscall.SIGTERM)

		select {
		case <-s.done:
		case <-time.After(grace):
			_, _ = fmt.Fprintf(stackErr, "stack: %s ignored SIGTERM for %s, killing\n", s.name, grace)
			_ = signalGroup(s, syscall.SIGKILL)
		}
	}
}

// exitError describes how a component ended.
func exitError(s *service) error {
	st, _ := s.exited()
	return fmt.Errorf("stack: %s exited: %s", s.name, st)
}

// signalGroup signals a component's whole process group, so a component that
// spawns anything of its own goes down with it.
func signalGroup(s *service, sig syscall.Signal) error {
	if s.cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-s.cmd.Process.Pid, sig)
}

// stackErr receives the supervisor's own messages, as distinct from the
// components' output. Tests silence it.
var stackErr io.Writer = os.Stderr

func banner(svcs []*service) {
	running := make([]string, 0, len(svcs))
	for _, s := range svcs {
		running = append(running, s.name)
	}
	_, _ = fmt.Fprintf(stackErr, `
stack: %s

  console      http://127.0.0.1:8081
  api          http://127.0.0.1:8080/api/v1
  gateway      127.0.0.1:7611   (JT/T 808 over TCP)
  media        127.0.0.1:7800   (JT/T 1078 ingest)
  wire log     var/wire.jsonl
  ftp ingest   127.0.0.1:2121   (0x9206 file uploads)
  attachments  127.0.0.1:7900   (active-safety evidence)
  admin        127.0.0.1:9101-9107
               /healthz  /readyz  /stats

Ctrl-C stops everything.

`, strings.Join(running, ", "))
}

// generateFleet writes a provisioning file for a synthetic fleet.
func generateFleet(ctx context.Context, self string, n int) (string, error) {
	path := "var/devices.json"
	if err := os.MkdirAll("var", 0o750); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, self, "sim", "-devices", strconv.Itoa(n), "-write-provisioning", path) //nolint:gosec // G204: our own binary
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("generate provisioning: %w", err)
	}
	return path, nil
}
