package simulator

import (
	"math/bits"
	"sync/atomic"
	"time"
)

// Histogram counts latencies in fixed logarithmic buckets.
//
// Fixed buckets rather than retained samples, because a hundred thousand
// devices reporting every ten seconds produce ten thousand samples a second and
// keeping them would make the load harness the thing that runs out of memory.
// Bucket counts are atomic, so recording costs one add and no lock, and the
// whole structure is a little over 1.6 KiB regardless of how long a soak runs.
//
// Resolution is eight buckets per octave, so a reported percentile is within
// about 9% of the true value and is always the upper bound of the bucket
// holding it — a percentile from this is never optimistic.
type Histogram struct {
	buckets [histBuckets]atomic.Uint64
	count   atomic.Uint64
	sumNano atomic.Uint64
	maxNano atomic.Uint64
	// over counts samples past the top bucket. They are still counted and
	// still move the maximum; what is lost is only their resolution.
	over atomic.Uint64
}

const (
	// Eight sub-buckets per octave over 26 octaves of microseconds covers 1µs
	// to roughly 67 seconds, which is wider than any latency this system can
	// produce without something else having already failed.
	histSubBits = 3
	histSub     = 1 << histSubBits
	histOctaves = 26
	histBuckets = histOctaves * histSub
)

// bucketFor maps a duration onto its bucket index.
func bucketFor(d time.Duration) (int, bool) {
	us := d.Microseconds()
	if us < 1 {
		return 0, true
	}
	octave := bits.Len64(uint64(us)) - 1
	if octave >= histOctaves {
		return 0, false
	}
	base := int64(1) << octave
	sub := ((us - base) << histSubBits) / base
	return octave*histSub + int(sub), true
}

// upperBound returns the largest duration a bucket can hold.
func upperBound(idx int) time.Duration {
	octave := idx / histSub
	sub := idx % histSub
	base := int64(1) << octave
	us := base + (int64(sub+1)*base)>>histSubBits
	return time.Duration(us) * time.Microsecond
}

// Record adds one observation.
func (h *Histogram) Record(d time.Duration) {
	if d < 0 {
		return
	}
	nanos := uint64(d.Nanoseconds()) //nolint:gosec // G115: negative durations returned above

	h.count.Add(1)
	h.sumNano.Add(nanos)
	for {
		cur := h.maxNano.Load()
		if nanos <= cur || h.maxNano.CompareAndSwap(cur, nanos) {
			break
		}
	}
	if idx, ok := bucketFor(d); ok {
		h.buckets[idx].Add(1)
	} else {
		h.over.Add(1)
	}
}

// Count returns how many observations were recorded.
func (h *Histogram) Count() uint64 { return h.count.Load() }

// Mean returns the arithmetic mean, which unlike the percentiles is exact.
func (h *Histogram) Mean() time.Duration {
	n := h.count.Load()
	if n == 0 {
		return 0
	}
	return time.Duration(h.sumNano.Load() / n) //nolint:gosec // G115: a mean of non-negative durations
}

// Max returns the largest observation, exactly.
func (h *Histogram) Max() time.Duration {
	return time.Duration(h.maxNano.Load()) //nolint:gosec // G115: durations are non-negative
}

// Quantile returns the upper bound of the bucket containing the given
// quantile, so the answer errs high rather than low. A quantile that falls past
// the top bucket returns the exact maximum instead.
func (h *Histogram) Quantile(q float64) time.Duration {
	n := h.count.Load()
	if n == 0 {
		return 0
	}
	if q <= 0 {
		q = 0
	}
	if q > 1 {
		q = 1
	}
	// The rank of the sample being asked for, one-based.
	want := uint64(q * float64(n))
	if want == 0 {
		want = 1
	}

	var seen uint64
	for i := range h.buckets {
		seen += h.buckets[i].Load()
		if seen >= want {
			if ub := upperBound(i); ub < h.Max() {
				return ub
			}
			return h.Max()
		}
	}
	return h.Max()
}

// Snapshot is a Histogram flattened for reporting.
type Snapshot struct {
	Count uint64        `json:"count"`
	Mean  time.Duration `json:"mean_ns"`
	P50   time.Duration `json:"p50_ns"`
	P95   time.Duration `json:"p95_ns"`
	P99   time.Duration `json:"p99_ns"`
	Max   time.Duration `json:"max_ns"`
	// Overflow counts samples past the top bucket, which are counted but
	// reported only through Max.
	Overflow uint64 `json:"overflow"`
}

// Snapshot reads the histogram. Concurrent recording is safe; the result is a
// consistent-enough view rather than an instant, which is what a load report
// needs and all that a lock-free structure can offer.
func (h *Histogram) Snapshot() Snapshot {
	return Snapshot{
		Count:    h.Count(),
		Mean:     h.Mean(),
		P50:      h.Quantile(0.50),
		P95:      h.Quantile(0.95),
		P99:      h.Quantile(0.99),
		Max:      h.Max(),
		Overflow: h.over.Load(),
	}
}
