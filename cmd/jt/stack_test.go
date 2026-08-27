package main

import (
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The supervisor is exercised against /bin/sh rather than against jt itself.
// What is under test is process supervision — start ordering, readiness gating,
// shutdown ordering, signal delivery — and none of that has anything to do with
// which program the children are. Using a shell keeps these tests at
// milliseconds and removes a build of the real binary from the test path.
const sh = "/bin/sh"

// The supervisor's own banner is not what any of these assert on, and five
// copies of it buries the output that matters.
func TestMain(m *testing.M) {
	stackErr = io.Discard
	os.Exit(m.Run())
}

func script(body string) []string { return []string{"-c", body} }

func TestSuperviseStopsEverythingWhenAComponentFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	witness := filepath.Join(dir, "term")

	svcs := []*service{
		{
			name: "long-lived",
			// Records that it was signalled, which is what proves the
			// supervisor stopped it rather than the test simply outliving it.
			args: script(`trap 'echo stopped > ` + witness + `; exit 0' TERM; while :; do sleep 0.05; done`),
		},
		// The delay is for the trap above, not for the supervisor: a shell
		// signalled before it reaches its trap statement dies without running
		// it, and that would fail this test for the wrong reason.
		{name: "fails", args: script(`sleep 0.3; exit 3`)},
	}

	err := supervise(sh, svcs, time.Second, 10*time.Second)
	if err == nil {
		t.Fatal("a component exiting non-zero must fail the stack")
	}
	if !strings.Contains(err.Error(), "fails") {
		t.Fatalf("error should name the component that exited, got %v", err)
	}

	if _, statErr := os.Stat(witness); statErr != nil {
		t.Fatalf("the surviving component was not signalled: %v", statErr)
	}
}

func TestSuperviseWaitsForTCPReadiness(t *testing.T) {
	t.Parallel()
	requireNetcat(t)
	port := freePort(t)

	svcs := []*service{
		{
			name: "listener",
			// Listens only after a delay, so a supervisor that did not wait
			// would start the next component against a closed port.
			//
			// -k rather than a shell loop around `nc -l`: the readiness probe
			// is itself a connection, and a loop leaves a gap between accepts
			// that the dependent can land in — which fails this test for a
			// reason that has nothing to do with what it checks.
			args:     script(`sleep 0.3; nc -k -l ` + port + ` </dev/null >/dev/null 2>&1`),
			readyTCP: "127.0.0.1:" + port,
		},
		{
			name: "dependent",
			// Exit 9 means the port was not open when this component started,
			// which is precisely the ordering failure being tested for.
			args: script(`nc -z 127.0.0.1 ` + port + ` || exit 9`),
		},
	}

	err := supervise(sh, svcs, time.Second, 10*time.Second)
	if err == nil {
		t.Fatal("expected the stack to end when the dependent finished")
	}
	if strings.Contains(err.Error(), "exit status 9") {
		t.Fatalf("the dependent started before the listener was accepting: %v", err)
	}
}

func requireNetcat(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("nc"); err != nil {
		t.Skip("nc is not installed; this test needs a listener it can start from a shell")
	}
	// Not every netcat keeps the socket open across connections, and without
	// that this test is racy rather than wrong. Skipping beats a flake.
	probe := exec.CommandContext(t.Context(), "nc", "-k", "-l", "0")
	if err := probe.Start(); err != nil {
		t.Skip("this netcat cannot keep a socket open across connections")
	}
	_ = probe.Process.Kill()
	_, _ = probe.Process.Wait()
}

func TestSuperviseReportsAComponentThatNeverListens(t *testing.T) {
	t.Parallel()
	port := freePort(t)

	svcs := []*service{{
		name:     "silent",
		args:     script(`sleep 5`),
		readyTCP: "127.0.0.1:" + port,
	}}

	start := time.Now()
	err := supervise(sh, svcs, 500*time.Millisecond, 400*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "never listened") {
		t.Fatalf("want a readiness timeout naming the address, got %v", err)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatal("readiness timeout took longer than the deadline it enforces")
	}
}

func TestSuperviseExitsEarlyWhenAComponentDiesDuringStartup(t *testing.T) {
	t.Parallel()
	port := freePort(t)

	svcs := []*service{{
		name:     "crashes",
		args:     script(`exit 1`),
		readyTCP: "127.0.0.1:" + port,
	}}

	// Without the process-state check in waitReady this waits out the full
	// readiness timeout for a process that is already gone.
	start := time.Now()
	err := supervise(sh, svcs, time.Second, 10*time.Second)
	if err == nil {
		t.Fatal("want an error for a component that died during startup")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("waited %s for a process that had already exited", elapsed)
	}
}

func TestSuperviseKeepsRunningWhenATransientComponentFinishes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	witness := filepath.Join(dir, "after-sim")

	svcs := []*service{
		{
			name: "platform",
			args: script(`sleep 0.6; echo late > ` + witness + `; exit 5`),
		},
		// Stands in for the simulator: finishing is its success, and it must
		// not take the platform down with it.
		{name: "sim", args: script(`exit 0`), transient: true},
	}

	err := supervise(sh, svcs, time.Second, 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), "platform") {
		t.Fatalf("want the stack to end on the platform's exit, got %v", err)
	}
	if _, statErr := os.Stat(witness); statErr != nil {
		t.Fatalf("the platform was torn down when the transient component finished: %v", statErr)
	}
}

func TestConcatSkipsAbsentBackends(t *testing.T) {
	t.Parallel()
	opt := func(flag, value string) []string {
		if value == "" {
			return nil
		}
		return []string{flag, value}
	}
	got := concat([]string{"gateway"}, opt("-redis", ""), opt("-brokers", "b:9092"), []string{"-log-format", "text"})
	want := []string{"gateway", "-brokers", "b:9092", "-log-format", "text"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func freePort(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	_, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}
