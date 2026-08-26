// Package app holds the bootstrap shared by every component: configuration,
// logging, signal handling, and ordered shutdown.
//
// Wiring is manual and lives in one place per component. There is deliberately
// no dependency-injection framework: runtime reflection would make the object
// graph ungreppable, which is actively harmful when an assistant is navigating
// the code, and it turns wiring mistakes into startup panics instead of compile
// errors.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// Logger builds the process logger. Level is one of debug, info, warn, error.
//
// Info level must never carry an IMEI, phone number, or coordinate: location
// tied to an identifier is personal data under India's DPDP Act. Frame dumps
// are debug-only for the same reason.
func Logger(level, format string) *slog.Logger {
	var lv slog.Level
	if err := lv.UnmarshalText([]byte(level)); err != nil {
		lv = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: lv}

	var h slog.Handler = slog.NewJSONHandler(os.Stderr, opts)
	if format == "text" {
		h = slog.NewTextHandler(os.Stderr, opts)
	}
	return slog.New(h)
}

// Step is one stage of an ordered shutdown.
type Step struct {
	// Name appears in logs when the step runs or fails.
	Name string
	// Do performs the step. It should respect the context's deadline.
	Do func(context.Context) error
}

// Shutdown runs steps in order under a single deadline.
//
// Order matters and is not expressible as a pile of deferred calls. For a
// gateway it is: stop accepting, drain sessions, then flush the publisher. Get
// that backwards and either devices are cut off mid-command, or every deploy
// silently loses the events that were accepted but not yet sent.
//
// Whatever does not finish inside the deadline is named in the returned error
// rather than swallowed, so a truncated shutdown is visible in the logs of the
// deploy that caused it.
func Shutdown(ctx context.Context, log *slog.Logger, timeout time.Duration, steps ...Step) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	var errs []error
	for _, step := range steps {
		start := time.Now()
		if err := step.Do(ctx); err != nil {
			log.Error("shutdown step failed", "step", step.Name, "err", err)
			errs = append(errs, fmt.Errorf("%s: %w", step.Name, err))
		} else {
			log.Info("shutdown step complete", "step", step.Name, "took", time.Since(start))
		}
		if ctx.Err() != nil {
			errs = append(errs, fmt.Errorf("shutdown deadline reached before %q", step.Name))
			break
		}
	}
	return errors.Join(errs...)
}

// SignalContext returns a context cancelled on SIGINT or SIGTERM.
func SignalContext(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}
