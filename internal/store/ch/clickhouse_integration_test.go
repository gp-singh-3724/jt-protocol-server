//go:build integration

// These tests need a real ClickHouse. There is no credible in-memory fake for
// it, which is why this is the one store with no fast-loop coverage.
package ch_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/ch"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const testDevice = jtid.CanonicalID("861234567890123")

func newStore(t *testing.T) *ch.Store {
	t.Helper()
	addr := os.Getenv("JT_TEST_CLICKHOUSE")
	if addr == "" {
		addr = "127.0.0.1:9000"
	}
	opts := ch.DefaultOptions(addr)
	store, err := ch.New(opts)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	ctx := context.Background()
	if err := store.Ping(ctx); err != nil {
		t.Skipf("no ClickHouse at %s: %v", addr, err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestWriteAndReadTrack covers the query the platform actually runs: one
// vehicle over a time range. The table's ORDER BY exists to make this a range
// scan rather than a scan of 315 billion rows.
func TestWriteAndReadTrack(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()

	base := time.Now().UTC().Truncate(time.Millisecond)
	var rows []ch.Position
	for i := range 100 {
		rows = append(rows, ch.Position{
			Device: testDevice, IngestedAt: base.Add(time.Duration(i) * time.Second),
			OccurredAt: base.Add(time.Duration(i)*time.Second - 2*time.Second),
			GatewayID:  "gw-test",
			Latitude:   28.6139 + float64(i)*0.0001, Longitude: 77.2090,
			Altitude: 216, SpeedKPH: 42.5, Heading: 271, Positioned: true,
		})
	}
	if err := store.WritePositions(ctx, rows); err != nil {
		t.Fatalf("WritePositions: %v", err)
	}

	got, err := store.Track(ctx, testDevice, base.Add(-time.Minute), base.Add(2*time.Minute), 1000)
	if err != nil {
		t.Fatalf("Track: %v", err)
	}
	if len(got) < 100 {
		t.Fatalf("Track returned %d rows, want at least 100", len(got))
	}
	// Rows must come back in time order; the map draws a line through them.
	for i := 1; i < len(got); i++ {
		if got[i].IngestedAt.Before(got[i-1].IngestedAt) {
			t.Fatalf("row %d is out of order", i)
		}
	}
}

func TestBatcherFlushesOnSizeAndAge(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()

	var failures []error
	b := ch.NewBatcher(store, 10, 50*time.Millisecond, func(err error) { failures = append(failures, err) })

	now := time.Now().UTC()
	for i := range 10 {
		b.AddPosition(ctx, ch.Position{
			Device: testDevice, IngestedAt: now.Add(time.Duration(i) * time.Millisecond),
			Latitude: 28.6, Longitude: 77.2, Positioned: true,
		})
	}
	// Ten rows at a size threshold of ten flushes without waiting.
	if p, _ := b.Pending(); p != 0 {
		t.Errorf("Pending() = %d after reaching the size threshold, want 0", p)
	}

	b.AddPosition(ctx, ch.Position{Device: testDevice, IngestedAt: now, Latitude: 28.6, Longitude: 77.2})
	if b.Due() {
		t.Error("Due() true immediately after queueing")
	}
	time.Sleep(60 * time.Millisecond)
	if !b.Due() {
		t.Error("Due() false after the age threshold; a quiet fleet would never flush")
	}
	b.Flush(ctx)

	if len(failures) > 0 {
		t.Errorf("batcher reported failures: %v", failures)
	}
}
