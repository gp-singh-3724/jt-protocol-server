package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/app"
	"github.com/gurpreetsingh/jt-protocol-server/internal/simulator"
)

// runLoadTest drives a fleet at a gateway and decides, numerically, whether the
// result was acceptable.
//
// It differs from `jt sim` in the part that matters: it watches the server as
// well as the client. A load run measured only from the outside cannot tell a
// platform that is coping from one that is leaking a goroutine per connection
// and will fall over in six hours, and the second is the failure this exists to
// catch. Every criterion has a number and a default, and the report says which
// ones were met.
func runLoadTest(args []string) error {
	fs := flag.NewFlagSet("loadtest", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:7611", "gateway address")
	adminURL := fs.String("admin", "http://127.0.0.1:9090", "gateway admin base URL; empty skips server-side sampling")
	devices := fs.Int("devices", 1000, "number of terminals")
	duration := fs.Duration("duration", time.Minute, "how long to hold the load")
	ramp := fs.Int("ramp", 500, "connections per second while ramping up")
	locationInterval := fs.Duration("location-interval", 10*time.Second, "position reporting cadence")
	heartbeat := fs.Duration("heartbeat", 30*time.Second, "heartbeat cadence")
	alarmRate := fs.Float64("alarm-rate", 0.01, "per-report probability of an alarm")
	adversarial := fs.Float64("adversarial", 0, "fraction of devices that misbehave")
	seed := fs.Int64("seed", 20260826, "scenario seed; the whole run is reproducible from this")
	sampleEvery := fs.Duration("sample-every", 5*time.Second, "how often to read the server's statistics")
	reportPath := fs.String("report", "", "write the full report as JSON to this path")

	// Pass criteria. Zero disables one, which is how a run can be used to
	// discover a baseline before there is a number worth enforcing.
	minConnected := fs.Float64("min-connected", 0.99, "fraction of devices that must authenticate")
	maxErrorRate := fs.Float64("max-error-rate", 0.001, "errors as a fraction of messages sent")
	maxAckP99 := fs.Duration("max-ack-p99", 250*time.Millisecond, "ceiling on platform round-trip p99")
	maxConnectP99 := fs.Duration("max-connect-p99", 5*time.Second, "ceiling on dial-through-authentication p99")
	maxHeapGrowth := fs.Float64("max-heap-growth", 1.30, "ratio of late-run to mid-run heap; above this is a leak")
	maxGoroutineGrowth := fs.Float64("max-goroutine-growth", 1.15, "ratio of late-run to mid-run goroutines")
	maxShed := fs.Uint64("max-shed", 0, "events the publisher may drop")
	maxPanics := fs.Uint64("max-panics", 0, "handler panics tolerated")

	logLevel := fs.String("log-level", "info", "debug, info, warn, error")
	if err := fs.Parse(args); err != nil {
		return err
	}

	log := app.Logger(*logLevel, "text")

	cfg := simulator.DefaultFleetConfig()
	cfg.Devices = *devices
	cfg.Seed = *seed
	cfg.RampRate = *ramp
	cfg.LocationInterval = *locationInterval
	cfg.HeartbeatInterval = *heartbeat
	cfg.AlarmRate = *alarmRate
	cfg.AdversarialFraction = *adversarial
	fleet := simulator.NewFleet(cfg)

	ctx, stop := app.SignalContext(context.Background())
	defer stop()

	// The ramp is not part of the measured window from the server's point of
	// view, but it is the part most likely to fall over, so it is inside the
	// run and the report says how long it took.
	rampFor := time.Duration(0)
	if *ramp > 0 {
		rampFor = time.Duration(*devices) * time.Second / time.Duration(*ramp)
	}
	total := *duration + rampFor
	runCtx, cancel := context.WithTimeout(ctx, total)
	defer cancel()

	log.Info("load test starting",
		"devices", *devices, "hold", *duration, "ramp", rampFor.Round(time.Second),
		"addr", *addr, "seed", *seed)

	sampler := newSampler(*adminURL, *sampleEvery)
	samplerDone := make(chan struct{})
	go func() { defer close(samplerDone); sampler.run(runCtx) }()

	started := time.Now()
	fleet.Run(runCtx, *addr)
	elapsed := time.Since(started)

	cancel()
	<-samplerDone

	rep := report{
		Scenario: scenario{
			Devices: *devices, Hold: *duration, Ramp: *ramp, Seed: *seed,
			LocationInterval: *locationInterval, Adversarial: *adversarial,
		},
		Elapsed: elapsed.Round(time.Millisecond),
		Fleet:   fleet.Summary(),
		Server:  sampler.result(),
	}
	rep.judge(criteria{
		MinConnected:       *minConnected,
		MaxErrorRate:       *maxErrorRate,
		MaxAckP99:          *maxAckP99,
		MaxConnectP99:      *maxConnectP99,
		MaxHeapGrowth:      *maxHeapGrowth,
		MaxGoroutineGrowth: *maxGoroutineGrowth,
		MaxShed:            *maxShed,
		MaxPanics:          *maxPanics,
	})

	if *reportPath != "" {
		if err := writeReport(*reportPath, rep); err != nil {
			return err
		}
		log.Info("report written", "path", *reportPath)
	}

	fmt.Print(rep.String())
	switch {
	case rep.NoVerdict != "":
		return errNoCriteria
	case !rep.Passed:
		return fmt.Errorf("load test failed %d of %d criteria", rep.failures(), rep.judged())
	}
	return nil
}

// scenario records what was asked for, so a report is self-describing.
type scenario struct {
	Devices          int           `json:"devices"`
	Hold             time.Duration `json:"hold_ns"`
	Ramp             int           `json:"ramp_per_second"`
	Seed             int64         `json:"seed"`
	LocationInterval time.Duration `json:"location_interval_ns"`
	Adversarial      float64       `json:"adversarial_fraction"`
}

// serverSample is one reading of the gateway's admin surface.
type serverSample struct {
	At         time.Duration    `json:"at_ns"`
	Runtime    app.RuntimeStats `json:"runtime"`
	Publisher  publisherCounts  `json:"publisher"`
	Panics     uint64           `json:"panics"`
	WriteDrops uint64           `json:"write_drops"`
	Live       int64            `json:"sessions_live"`
}

type publisherCounts struct {
	Published uint64 `json:"Published"`
	Shed      uint64 `json:"Shed"`
	Failed    uint64 `json:"Failed"`
}

// sampler polls a component's admin surface for the length of a run.
type sampler struct {
	base    string
	every   time.Duration
	client  *http.Client
	samples []serverSample
	// errs counts polls that failed. A sampler that could never reach the
	// server must not be mistaken for a server that was perfectly healthy.
	errs int
}

func newSampler(base string, every time.Duration) *sampler {
	if every <= 0 {
		every = 5 * time.Second
	}
	return &sampler{
		base:   strings.TrimSuffix(base, "/"),
		every:  every,
		client: &http.Client{Timeout: 3 * time.Second},
	}
}

func (s *sampler) run(ctx context.Context) {
	if s.base == "" {
		return
	}
	start := time.Now()
	t := time.NewTicker(s.every)
	defer t.Stop()

	s.poll(ctx, start)
	for {
		select {
		case <-ctx.Done():
			// One last reading, taken with a fresh context, because the sample
			// after the load stops is the one that shows what did not get
			// cleaned up.
			final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			s.poll(final, start)
			cancel()
			return
		case <-t.C:
			s.poll(ctx, start)
		}
	}
}

func (s *sampler) poll(ctx context.Context, start time.Time) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/stats", nil)
	if err != nil {
		s.errs++
		return
	}
	resp, err := s.client.Do(req)
	if err != nil {
		s.errs++
		return
	}
	defer func() { _ = resp.Body.Close() }()

	var body struct {
		Runtime app.RuntimeStats `json:"runtime"`
		Gateway struct {
			Live     int64 `json:"sessions_live"`
			Counters struct {
				Panics     uint64 `json:"panics"`
				WriteDrops uint64 `json:"write_drops"`
			} `json:"counters"`
		} `json:"gateway"`
		Publisher publisherCounts `json:"publisher"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		s.errs++
		return
	}
	s.samples = append(s.samples, serverSample{
		At:         time.Since(start).Round(time.Millisecond),
		Runtime:    body.Runtime,
		Publisher:  body.Publisher,
		Panics:     body.Gateway.Counters.Panics,
		WriteDrops: body.Gateway.Counters.WriteDrops,
		Live:       body.Gateway.Live,
	})
}

// serverResult is the sampled series plus the parts of it worth judging.
type serverResult struct {
	Samples    []serverSample `json:"samples"`
	PollErrors int            `json:"poll_errors"`

	// Mid and Late are medians over the middle and final thirds of the run.
	// Comparing them is what turns a series into a leak detector: the first
	// third is warm-up and caches filling, which always grows and never means
	// anything.
	MidHeapMiB     float64 `json:"mid_heap_mib"`
	LateHeapMiB    float64 `json:"late_heap_mib"`
	MidGoroutines  float64 `json:"mid_goroutines"`
	LateGoroutines float64 `json:"late_goroutines"`
	PeakHeapMiB    float64 `json:"peak_heap_mib"`
	PeakGoroutines int     `json:"peak_goroutines"`
	PeakSessions   int64   `json:"peak_sessions"`
	Shed           uint64  `json:"shed"`
	Published      uint64  `json:"published"`
	Panics         uint64  `json:"panics"`
	WriteDrops     uint64  `json:"write_drops"`
}

func (s *sampler) result() serverResult {
	r := serverResult{Samples: s.samples, PollErrors: s.errs}
	n := len(s.samples)
	if n == 0 {
		return r
	}

	last := s.samples[n-1]
	r.Shed, r.Published = last.Publisher.Shed, last.Publisher.Published
	r.Panics, r.WriteDrops = last.Panics, last.WriteDrops

	for _, smp := range s.samples {
		if smp.Runtime.HeapAllocMiB > r.PeakHeapMiB {
			r.PeakHeapMiB = smp.Runtime.HeapAllocMiB
		}
		if smp.Runtime.Goroutines > r.PeakGoroutines {
			r.PeakGoroutines = smp.Runtime.Goroutines
		}
		if smp.Live > r.PeakSessions {
			r.PeakSessions = smp.Live
		}
	}

	// Medians rather than means: one GC cycle landing inside a window should
	// not decide whether a soak passed.
	third := n / 3
	if third < 1 {
		third = 1
	}
	mid := s.samples[min(third, n-1):min(2*third, n)]
	late := s.samples[min(2*third, n-1):]
	r.MidHeapMiB = medianBy(mid, func(x serverSample) float64 { return x.Runtime.HeapAllocMiB })
	r.LateHeapMiB = medianBy(late, func(x serverSample) float64 { return x.Runtime.HeapAllocMiB })
	r.MidGoroutines = medianBy(mid, func(x serverSample) float64 { return float64(x.Runtime.Goroutines) })
	r.LateGoroutines = medianBy(late, func(x serverSample) float64 { return float64(x.Runtime.Goroutines) })
	return r
}

func medianBy(xs []serverSample, f func(serverSample) float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	vs := make([]float64, len(xs))
	for i, x := range xs {
		vs[i] = f(x)
	}
	sort.Float64s(vs)
	return vs[len(vs)/2]
}

// criteria are the thresholds a run is judged against.
type criteria struct {
	MinConnected       float64
	MaxErrorRate       float64
	MaxAckP99          time.Duration
	MaxConnectP99      time.Duration
	MaxHeapGrowth      float64
	MaxGoroutineGrowth float64
	MaxShed            uint64
	MaxPanics          uint64
}

// criterion is one judged measurement.
type criterion struct {
	Name     string `json:"name"`
	Measured string `json:"measured"`
	Limit    string `json:"limit"`
	Passed   bool   `json:"passed"`
	// Skipped records a criterion that could not be judged, which is not the
	// same as one that passed and must never be reported as one.
	Skipped string `json:"skipped,omitempty"`
}

// report is the whole outcome.
type report struct {
	Scenario scenario          `json:"scenario"`
	Elapsed  time.Duration     `json:"elapsed_ns"`
	Fleet    simulator.Summary `json:"fleet"`
	Server   serverResult      `json:"server"`
	Criteria []criterion       `json:"criteria"`
	Passed   bool              `json:"passed"`
	// NoVerdict explains a run that could not be judged at all, as distinct
	// from one that was judged and failed.
	NoVerdict string `json:"no_verdict,omitempty"`
}

func (r *report) failures() int {
	n := 0
	for _, c := range r.Criteria {
		if !c.Passed && c.Skipped == "" {
			n++
		}
	}
	return n
}

func (r *report) judge(c criteria) {
	f := r.Fleet
	add := func(name, measured, limit string, ok bool) {
		r.Criteria = append(r.Criteria, criterion{Name: name, Measured: measured, Limit: limit, Passed: ok})
	}
	skip := func(name, why string) {
		r.Criteria = append(r.Criteria, criterion{Name: name, Skipped: why})
	}

	if c.MinConnected > 0 && f.Devices > 0 {
		got := float64(f.Authenticated) / float64(f.Devices)
		add("devices authenticated",
			fmt.Sprintf("%.4f (%d/%d)", got, f.Authenticated, f.Devices),
			fmt.Sprintf(">= %.4f", c.MinConnected), got >= c.MinConnected)
	}

	sent := f.LocationsSent + f.HeartbeatsSent + f.AlarmsSent
	if c.MaxErrorRate > 0 {
		if sent == 0 {
			skip("error rate", "no messages were sent")
		} else {
			got := float64(f.Errors) / float64(sent)
			add("error rate",
				fmt.Sprintf("%.6f (%d/%d)", got, f.Errors, sent),
				fmt.Sprintf("<= %.6f", c.MaxErrorRate), got <= c.MaxErrorRate)
		}
	}

	if c.MaxAckP99 > 0 {
		if f.AckLatency.Count == 0 {
			skip("ack latency p99", "no acknowledgements were timed")
		} else {
			add("ack latency p99", f.AckLatency.P99.String(), "<= "+c.MaxAckP99.String(),
				f.AckLatency.P99 <= c.MaxAckP99)
		}
	}
	if c.MaxConnectP99 > 0 {
		if f.ConnectLatency.Count == 0 {
			skip("connect latency p99", "no device completed a handshake")
		} else {
			add("connect latency p99", f.ConnectLatency.P99.String(), "<= "+c.MaxConnectP99.String(),
				f.ConnectLatency.P99 <= c.MaxConnectP99)
		}
	}

	// Everything below needs the server, and a run that could not reach it has
	// no opinion about the server rather than a good one.
	s := r.Server
	unreachable := len(s.Samples) == 0

	judgeGrowth := func(name string, mid, late, limit float64, unit string) {
		if unit != "" {
			unit = " " + unit
		}
		switch {
		case limit <= 0:
			return
		case unreachable:
			skip(name, "the server's admin surface was not reachable")
		case mid <= 0:
			skip(name, "no mid-run baseline was sampled")
		default:
			got := late / mid
			add(name,
				fmt.Sprintf("%.2fx (%.1f -> %.1f%s)", got, mid, late, unit),
				fmt.Sprintf("<= %.2fx", limit), got <= limit)
		}
	}
	judgeGrowth("heap growth, mid to late run", s.MidHeapMiB, s.LateHeapMiB, c.MaxHeapGrowth, "MiB")
	judgeGrowth("goroutine growth, mid to late run", s.MidGoroutines, s.LateGoroutines, c.MaxGoroutineGrowth, "")

	if unreachable {
		skip("events shed", "the server's admin surface was not reachable")
		skip("handler panics", "the server's admin surface was not reachable")
	} else {
		add("events shed", strconv.FormatUint(s.Shed, 10), "<= "+strconv.FormatUint(c.MaxShed, 10), s.Shed <= c.MaxShed)
		add("handler panics", strconv.FormatUint(s.Panics, 10), "<= "+strconv.FormatUint(c.MaxPanics, 10), s.Panics <= c.MaxPanics)
	}

	// A run where nothing could be judged has no verdict. Reporting it as a
	// pass is the most expensive kind of green: it looks like evidence and is
	// the absence of it.
	if r.judged() == 0 {
		r.NoVerdict = errNoCriteria.Error()
		r.Passed = false
		return
	}
	r.Passed = r.failures() == 0
}

// judged counts criteria that actually produced a verdict.
func (r *report) judged() int {
	n := 0
	for _, c := range r.Criteria {
		if c.Skipped == "" {
			n++
		}
	}
	return n
}

func (r *report) String() string {
	var b strings.Builder
	f := r.Fleet

	fmt.Fprintf(&b, "\nload test: %d devices, %s hold, seed %d\n",
		r.Scenario.Devices, r.Scenario.Hold, r.Scenario.Seed)
	fmt.Fprintf(&b, "ran for %s\n\n", r.Elapsed)

	fmt.Fprintf(&b, "  fleet      authenticated %d/%d   locations %d   alarms %d   errors %d\n",
		f.Authenticated, f.Devices, f.LocationsSent, f.AlarmsSent, f.Errors)
	fmt.Fprintf(&b, "  ack        p50 %-10s p95 %-10s p99 %-10s max %s\n",
		f.AckLatency.P50, f.AckLatency.P95, f.AckLatency.P99, f.AckLatency.Max)
	fmt.Fprintf(&b, "  connect    p50 %-10s p95 %-10s p99 %-10s max %s\n",
		f.ConnectLatency.P50, f.ConnectLatency.P95, f.ConnectLatency.P99, f.ConnectLatency.Max)

	if s := r.Server; len(s.Samples) > 0 {
		fmt.Fprintf(&b, "  server     peak heap %.1f MiB   peak goroutines %d   peak sessions %d\n",
			s.PeakHeapMiB, s.PeakGoroutines, s.PeakSessions)
		fmt.Fprintf(&b, "             published %d   shed %d   panics %d   write drops %d\n",
			s.Published, s.Shed, s.Panics, s.WriteDrops)
	} else {
		fmt.Fprintf(&b, "  server     not sampled (%d failed polls)\n", r.Server.PollErrors)
	}

	fmt.Fprintf(&b, "\n       %-36s %-26s %s\n", "criterion", "measured", "limit")
	for _, c := range r.Criteria {
		if c.Skipped != "" {
			fmt.Fprintf(&b, "  SKIP %-36s %s\n", c.Name, c.Skipped)
			continue
		}
		mark := "PASS"
		if !c.Passed {
			mark = "FAIL"
		}
		fmt.Fprintf(&b, "  %s %-36s %-26s %s\n", mark, c.Name, c.Measured, c.Limit)
	}

	// A verdict that hides how much of it went unmeasured is worth very little.
	// Four passing criteria out of eight is not the same result as eight, and
	// the line that gets pasted into a pull request has to say so.
	skipped := len(r.Criteria) - r.judged()
	verdict := fmt.Sprintf("PASSED %d of %d criteria", r.judged(), len(r.Criteria))
	switch {
	case r.NoVerdict != "":
		verdict = "NO VERDICT: " + r.NoVerdict
	case !r.Passed:
		verdict = fmt.Sprintf("FAILED %d of %d judged criteria", r.failures(), r.judged())
	}
	if skipped > 0 && r.NoVerdict == "" {
		verdict += fmt.Sprintf("; %d could not be judged", skipped)
	}
	fmt.Fprintf(&b, "\n  %s\n\n", verdict)
	return b.String()
}

func writeReport(path string, r report) error {
	out, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	return nil
}

// errNoCriteria is returned when nothing could be judged. It is a failure
// rather than a pass, because a run that measured nothing is not evidence.
var errNoCriteria = errors.New("loadtest: nothing could be judged, so this run is not evidence of anything")
