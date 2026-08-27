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
	// byDevice is the fallback for replies that name no command.
	//
	// Several 2019 answers — terminal attributes, driver identity, the area
	// readback — echo nothing of the request, so the gateway cannot know which
	// command they settle; the dispatcher works that out from what it has in
	// flight. But the outcome still has to be addressed to someone, and the
	// only fact available is the device it came from. The most recent instance
	// to command that device is the right guess, and a wrong one costs a
	// timeout on a command that was answered — never a wrong answer to the
	// wrong caller, because the dispatcher matches on identifier at the far
	// end.
	byDevice    map[string]string
	deviceOrder []string
}

func newIssuerTable(limit int) *issuerTable {
	if limit <= 0 {
		limit = maxTrackedIssuers
	}
	return &issuerTable{
		limit:    limit,
		by:       make(map[string]string, limit),
		byDevice: make(map[string]string, limit),
	}
}

// put records who is waiting on a command, and on that device's next
// serial-less answer.
func (t *issuerTable) put(commandID, device, issuer string) {
	if issuer == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	if device != "" {
		if _, seen := t.byDevice[device]; !seen {
			t.deviceOrder = append(t.deviceOrder, device)
		}
		t.byDevice[device] = issuer
		for len(t.deviceOrder) > t.limit {
			oldest := t.deviceOrder[0]
			t.deviceOrder = t.deviceOrder[1:]
			delete(t.byDevice, oldest)
		}
	}

	if commandID == "" {
		return
	}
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

// get returns the instance waiting on a command, falling back to the last one
// to command this device when the reply names no command.
func (t *issuerTable) get(commandID, device string) string {
	t.mu.Lock()
	defer t.mu.Unlock()

	if issuer, ok := t.by[commandID]; ok && commandID != "" {
		return issuer
	}
	return t.byDevice[device]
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
