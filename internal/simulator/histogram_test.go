package simulator

import (
	"sync"
	"testing"
	"time"
)

func TestHistogramQuantilesNeverUnderstate(t *testing.T) {
	t.Parallel()

	// A known distribution: 985 samples at 1ms and 15 at 500ms, so the 99th
	// sample from the top sits inside the tail rather than on its boundary.
	// Anything reporting p99 as 1ms has lost the tail, which is the only part
	// of a latency distribution that matters.
	var h Histogram
	for range 985 {
		h.Record(time.Millisecond)
	}
	for range 15 {
		h.Record(500 * time.Millisecond)
	}

	if got := h.Count(); got != 1000 {
		t.Fatalf("count = %d, want 1000", got)
	}
	if p50 := h.Quantile(0.50); p50 < time.Millisecond || p50 > 2*time.Millisecond {
		t.Errorf("p50 = %v, want about 1ms", p50)
	}
	if p99 := h.Quantile(0.99); p99 < 400*time.Millisecond {
		t.Errorf("p99 = %v, want the 500ms tail", p99)
	}
	if got := h.Max(); got != 500*time.Millisecond {
		t.Errorf("max = %v, want exactly 500ms", got)
	}
}

func TestHistogramResolutionIsWithinOneEighth(t *testing.T) {
	t.Parallel()

	// Every reported percentile is the upper bound of its bucket, so it is
	// never below the truth and never more than an eighth of an octave above.
	for _, d := range []time.Duration{
		1 * time.Microsecond, 37 * time.Microsecond, 999 * time.Microsecond,
		1 * time.Millisecond, 12 * time.Millisecond, 250 * time.Millisecond,
		3 * time.Second, 47 * time.Second,
	} {
		var h Histogram
		for range 100 {
			h.Record(d)
		}
		got := h.Quantile(0.50)
		if got < d {
			t.Errorf("%v: reported %v, which understates the truth", d, got)
		}
		if limit := d + d/8 + time.Microsecond; got > limit {
			t.Errorf("%v: reported %v, beyond the %v resolution limit", d, got, limit)
		}
	}
}

func TestHistogramCountsPastTheTopBucket(t *testing.T) {
	t.Parallel()

	var h Histogram
	huge := 10 * time.Minute
	h.Record(huge)

	s := h.Snapshot()
	if s.Count != 1 {
		t.Fatalf("count = %d, want 1", s.Count)
	}
	if s.Overflow != 1 {
		t.Errorf("overflow = %d, want 1: a sample past the top bucket must still be reported", s.Overflow)
	}
	if s.Max != huge {
		t.Errorf("max = %v, want %v exactly", s.Max, huge)
	}
	if s.P99 != huge {
		t.Errorf("p99 = %v; with one sample every quantile is it", s.P99)
	}
}

func TestHistogramIsSafeUnderConcurrentRecording(t *testing.T) {
	t.Parallel()

	var h Histogram
	var wg sync.WaitGroup
	const writers, each = 8, 1000
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				h.Record(time.Duration(w*each+i) * time.Microsecond)
			}
		}()
	}
	// Reading while writing must not tear or panic.
	for range 50 {
		_ = h.Snapshot()
	}
	wg.Wait()

	if got := h.Count(); got != writers*each {
		t.Fatalf("count = %d, want %d", got, writers*each)
	}
}

func TestHistogramIsEmptyBeforeAnythingIsRecorded(t *testing.T) {
	t.Parallel()

	var h Histogram
	s := h.Snapshot()
	if s.Count != 0 || s.Mean != 0 || s.P99 != 0 || s.Max != 0 {
		t.Fatalf("an empty histogram must report zeros, got %+v", s)
	}
}
