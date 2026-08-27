package main

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
)

// maxTrackedIssuers bounds the issuer table.
//
// One entry per command in flight on this gateway. A few thousand covers a
// shard's worth of concurrent commands with room to spare, and the bound is
// what makes this safe against an instance that routes commands and never
// stops: nothing here is removed on completion, because a command reports
// twice — once sent, once complete — and the second report needs the entry the
// first would have taken.
const maxTrackedIssuers = 4096

// issuerTable remembers which instance is waiting on each command's outcome.
//
// A plain map with first-in eviction rather than a real LRU: entries live for
// the length of one command, the order they arrive is the order they settle,
// and an evicted entry costs one result that goes nowhere — the issuer times
// out, which is what would have happened anyway.
type issuerTable struct {
	mu    sync.Mutex
	limit int
	by    map[string]string
	order []string
}

func newIssuerTable(limit int) *issuerTable {
	if limit <= 0 {
		limit = maxTrackedIssuers
	}
	return &issuerTable{limit: limit, by: make(map[string]string, limit)}
}

// put records who is waiting on a command.
func (t *issuerTable) put(commandID, issuer string) {
	if commandID == "" || issuer == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	if _, seen := t.by[commandID]; !seen {
		t.order = append(t.order, commandID)
	}
	t.by[commandID] = issuer

	for len(t.order) > t.limit {
		oldest := t.order[0]
		t.order = t.order[1:]
		delete(t.by, oldest)
	}
}

// get returns the instance waiting on a command, or empty if none is.
func (t *issuerTable) get(commandID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.by[commandID]
}

// instanceSuffix returns a short random identifier for this process.
//
// The same self-assigned scheme the gateway uses: nothing hands out identities,
// which is what keeps every component deployable anywhere without coordination.
func instanceSuffix() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// A collision here means two instances share a result stream and each
		// sees the other's outcomes, which the dispatcher already ignores for
		// commands it does not know. Not worth failing startup over.
		return "0000"
	}
	return hex.EncodeToString(b[:])
}
