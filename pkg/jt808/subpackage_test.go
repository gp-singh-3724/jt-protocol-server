package jt808_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

var epoch = time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)

func testLimits() jt808.Limits {
	return jt808.Limits{
		MaxPartsPerMessage:   8,
		MaxBytesPerMessage:   1024,
		MaxPendingPerSession: 2,
		MaxBytesGlobal:       4096,
		TTL:                  30 * time.Second,
	}
}

func frag(serial, total, index uint16) jt808.Header {
	return jt808.Header{
		MsgID: jt808.MsgBulkLocationUpload, Version: jt808.Version2019,
		DeviceID: testIMEI, Serial: serial,
		Subpackage: true, Total: total, Index: index,
	}
}

func TestReassemblerJoinsInOrder(t *testing.T) {
	r, err := jt808.NewReassembler(testLimits())
	if err != nil {
		t.Fatalf("NewReassembler() error = %v", err)
	}

	if _, done, err := r.Accept(frag(1, 3, 1), []byte("aaa"), epoch); err != nil || done {
		t.Fatalf("part 1: done=%v err=%v", done, err)
	}
	if _, done, err := r.Accept(frag(1, 3, 2), []byte("bbb"), epoch); err != nil || done {
		t.Fatalf("part 2: done=%v err=%v", done, err)
	}
	out, done, err := r.Accept(frag(1, 3, 3), []byte("ccc"), epoch)
	if err != nil || !done {
		t.Fatalf("part 3: done=%v err=%v", done, err)
	}
	if string(out) != "aaabbbccc" {
		t.Errorf("joined = %q, want %q", out, "aaabbbccc")
	}
	if r.Bytes() != 0 || r.Pending() != 0 {
		t.Errorf("after completion: bytes=%d pending=%d, want 0/0", r.Bytes(), r.Pending())
	}
}

// TestReassemblerIsOrderIndependent asserts that parts arriving out of order
// join identically. TCP preserves order within a connection, but a terminal
// retransmitting after a 0x8003 request does not.
func TestReassemblerIsOrderIndependent(t *testing.T) {
	orders := [][]uint16{{1, 2, 3}, {3, 2, 1}, {2, 1, 3}, {2, 3, 1}}
	parts := map[uint16][]byte{1: []byte("aaa"), 2: []byte("bbb"), 3: []byte("ccc")}

	for _, order := range orders {
		r, err := jt808.NewReassembler(testLimits())
		if err != nil {
			t.Fatalf("NewReassembler() error = %v", err)
		}
		var got []byte
		for _, idx := range order {
			out, done, err := r.Accept(frag(1, 3, idx), parts[idx], epoch)
			if err != nil {
				t.Fatalf("order %v index %d: %v", order, idx, err)
			}
			if done {
				got = out
			}
		}
		if string(got) != "aaabbbccc" {
			t.Errorf("order %v joined to %q, want %q", order, got, "aaabbbccc")
		}
	}
}

// TestReassemblerRejectsHostileInput is the memory-exhaustion table. Each case
// is something a broken or malicious terminal actually does, and each must be
// refused without the reassembler retaining anything.
func TestReassemblerRejectsHostileInput(t *testing.T) {
	tests := []struct {
		name    string
		run     func(*testing.T, *jt808.Reassembler)
		wantErr error
	}{
		{
			name: "part count beyond the limit",
			run: func(t *testing.T, r *jt808.Reassembler) {
				_, _, err := r.Accept(frag(1, 65535, 1), []byte("x"), epoch)
				requireErrIs(t, err, jt808.ErrFragmentBudget)
			},
		},
		{
			name: "part count changes mid-message",
			run: func(t *testing.T, r *jt808.Reassembler) {
				mustAccept(t, r, frag(1, 3, 1), []byte("aaa"))
				_, _, err := r.Accept(frag(1, 4, 2), []byte("bbb"), epoch)
				requireErrIs(t, err, jt808.ErrFragmentConflict)
			},
		},
		{
			name: "same part resent with different content",
			run: func(t *testing.T, r *jt808.Reassembler) {
				mustAccept(t, r, frag(1, 3, 1), []byte("aaa"))
				_, _, err := r.Accept(frag(1, 3, 1), []byte("zzz"), epoch)
				requireErrIs(t, err, jt808.ErrFragmentConflict)
			},
		},
		{
			name: "message exceeds the per-message byte budget",
			run: func(t *testing.T, r *jt808.Reassembler) {
				big := bytes.Repeat([]byte{0x41}, 600)
				mustAccept(t, r, frag(1, 3, 1), big)
				_, _, err := r.Accept(frag(1, 3, 2), big, epoch)
				requireErrIs(t, err, jt808.ErrFragmentBudget)
			},
		},
		{
			name: "too many concurrent messages for one device",
			run: func(t *testing.T, r *jt808.Reassembler) {
				mustAccept(t, r, frag(1, 2, 1), []byte("a"))
				mustAccept(t, r, frag(2, 2, 1), []byte("b"))
				_, _, err := r.Accept(frag(3, 2, 1), []byte("c"), epoch)
				requireErrIs(t, err, jt808.ErrFragmentBudget)
			},
		},
		{
			name: "frame without the subpackage flag",
			run: func(t *testing.T, r *jt808.Reassembler) {
				h := frag(1, 2, 1)
				h.Subpackage = false
				_, _, err := r.Accept(h, []byte("a"), epoch)
				requireErrIs(t, err, jt808.ErrNotSubpackage)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := jt808.NewReassembler(testLimits())
			if err != nil {
				t.Fatalf("NewReassembler() error = %v", err)
			}
			tt.run(t, r)
			if r.Bytes() > testLimits().MaxBytesGlobal {
				t.Errorf("Bytes() = %d, exceeds the global budget", r.Bytes())
			}
		})
	}
}

// TestReassemblerGlobalBudget is the case per-session limits do not cover: many
// devices each holding a legal amount still add up. At 100k sessions this is
// the difference between a bounded system and an unbounded one.
func TestReassemblerGlobalBudget(t *testing.T) {
	limits := testLimits()
	limits.MaxBytesGlobal = 256
	r, err := jt808.NewReassembler(limits)
	if err != nil {
		t.Fatalf("NewReassembler() error = %v", err)
	}

	chunk := bytes.Repeat([]byte{0x41}, 100)
	var rejected bool
	// Distinct indices, so each fragment genuinely adds bytes — resending one
	// index is idempotent by design and would never reach the budget.
	for serial := uint16(1); serial <= 2; serial++ {
		for index := uint16(1); index <= 3; index++ {
			if _, _, err := r.Accept(frag(serial, 8, index), chunk, epoch); err != nil {
				rejected = true
			}
		}
	}
	if !rejected {
		t.Error("global budget never refused a fragment")
	}
	if r.Bytes() > limits.MaxBytesGlobal {
		t.Errorf("Bytes() = %d, exceeds the global budget %d", r.Bytes(), limits.MaxBytesGlobal)
	}
}

// TestReassemblerExpiry covers the terminal that sends part one and vanishes —
// common enough that TTL reclaim is the only reliable recovery, since 0x8003
// retransmission requests are not universally honoured.
func TestReassemblerExpiry(t *testing.T) {
	r, err := jt808.NewReassembler(testLimits())
	if err != nil {
		t.Fatalf("NewReassembler() error = %v", err)
	}

	mustAccept(t, r, frag(1, 3, 1), []byte("aaa"))
	if r.Bytes() == 0 {
		t.Fatal("nothing held after the first fragment")
	}

	if n := r.Expire(epoch.Add(29 * time.Second)); n != 0 {
		t.Errorf("expired %d messages before the TTL", n)
	}
	if n := r.Expire(epoch.Add(31 * time.Second)); n != 1 {
		t.Errorf("expired %d messages after the TTL, want 1", n)
	}
	if r.Bytes() != 0 || r.Pending() != 0 {
		t.Errorf("after expiry: bytes=%d pending=%d, want 0/0", r.Bytes(), r.Pending())
	}
	if r.Stats().Expired != 1 {
		t.Errorf("Stats().Expired = %d, want 1", r.Stats().Expired)
	}
}

func TestReassemblerMissingReportsGaps(t *testing.T) {
	r, err := jt808.NewReassembler(testLimits())
	if err != nil {
		t.Fatalf("NewReassembler() error = %v", err)
	}
	mustAccept(t, r, frag(1, 4, 1), []byte("a"))
	mustAccept(t, r, frag(1, 4, 3), []byte("c"))

	got := r.Missing(testIMEI, 1)
	want := []uint16{2, 4}
	if len(got) != len(want) {
		t.Fatalf("Missing() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Missing() = %v, want %v", got, want)
		}
	}
}

func TestReassemblerDuplicateIsIdempotent(t *testing.T) {
	r, err := jt808.NewReassembler(testLimits())
	if err != nil {
		t.Fatalf("NewReassembler() error = %v", err)
	}
	mustAccept(t, r, frag(1, 2, 1), []byte("aa"))
	before := r.Bytes()
	mustAccept(t, r, frag(1, 2, 1), []byte("aa"))

	if r.Bytes() != before {
		t.Errorf("Bytes() = %d after a duplicate, want %d", r.Bytes(), before)
	}
	if r.Stats().Duplicates != 1 {
		t.Errorf("Stats().Duplicates = %d, want 1", r.Stats().Duplicates)
	}
}

func TestReassemblerResetReleasesSession(t *testing.T) {
	r, err := jt808.NewReassembler(testLimits())
	if err != nil {
		t.Fatalf("NewReassembler() error = %v", err)
	}
	mustAccept(t, r, frag(1, 3, 1), []byte("aaa"))
	mustAccept(t, r, frag(2, 3, 1), []byte("bbb"))

	r.Reset(testIMEI)
	if r.Bytes() != 0 || r.Pending() != 0 {
		t.Errorf("after Reset: bytes=%d pending=%d, want 0/0", r.Bytes(), r.Pending())
	}
}

func TestReassemblerRejectsZeroLimits(t *testing.T) {
	if _, err := jt808.NewReassembler(jt808.Limits{}); err == nil {
		t.Error("expected an error for zero limits; a forgotten bound is a memory-exhaustion vector")
	}
}

func mustAccept(t *testing.T, r *jt808.Reassembler, h jt808.Header, body []byte) {
	t.Helper()
	if _, _, err := r.Accept(h, body, epoch); err != nil {
		t.Fatalf("Accept() error = %v", err)
	}
}

func requireErrIs(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("error = %v, want %v", got, want)
	}
}
