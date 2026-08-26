# Architectural invariants

Rules that must never be broken. Each states its rationale and, where one exists, the mechanism that enforces it. Prefer adding an enforcement mechanism over adding a rule.

An invariant without enforcement is a suggestion. Where the "Enforced by" column says *review*, that is a known gap worth closing.

## Protocol layer

**1. `pkg/` is pure.** No I/O, no `context`, no logging, no imports from `internal/`. Decoders are total functions from bytes to values and errors.
*Why:* purity is what makes the codecs exhaustively fuzzable and reasoning about them local. It is also what lets a decode bug be reproduced from a single hex string rather than a running system.
*Enforced by:* `depguard` in `.golangci.yml`; a violation fails `make lint`.

**2. Decoders never retain the input slice.** Anything outliving the call is copied. Encoders append to a caller-owned buffer and never retain it.
*Why:* aliasing bugs are the dominant class of heisenbug in byte-protocol code, and the gateway reuses read buffers per connection.
*Enforced by:* review, plus `go test -race`.

**3. Never trust a length field.** Bounds-check before every slice. Malformed input returns a typed error; it never panics.
*Why:* every length in a JT808 frame is attacker-controlled.
*Enforced by:* fuzz targets asserting no panic.

**4. Unknown message IDs and unknown TLV tags are not fatal.** They increment a metric and are skipped or passed through as raw.
*Why:* vendors invent both freely. A strict decoder drops legitimate traffic after an OTA update.
*Enforced by:* review.

## Gateway

**5. Exactly one goroutine writes to a `net.Conn`.** All writes go through that connection's bounded write channel.
*Why:* concurrent writes interleave frames and corrupt the stream, producing failures that look like device bugs and cost days to trace.
*Enforced by:* review; `internal/gateway/CLAUDE.md` states the ownership contract.

**6. No unbounded channels, queues, maps, or buffers.** Every queue has a limit and an explicit drop-or-block policy, and every eviction is counted.
*Why:* at 100k connections, any per-connection unbounded structure is a memory-exhaustion vector reachable by one misbehaving device.
*Enforced by:* review; `Framer.Buffered()` and the reassembler budget are asserted in fuzz targets.

**7. Handlers never block the read loop.** Slow work goes to a worker pool or to Kafka.
*Why:* a stalled downstream must degrade throughput, not disconnect the fleet.
*Enforced by:* review.

**8. Every handler runs under panic recovery.** Recover, log the frame as hex at debug level, drop that connection, keep the process.
*Why:* one malformed frame must not take down the 12,500 sessions sharing a gateway.
*Enforced by:* middleware in the dispatch chain.

## Data

**9. Kafka messages are keyed by canonical device ID.** Always.
*Why:* per-device ordering is a correctness requirement — a position report must not overtake an ignition-off event.
*Enforced by:* review; the producer wrapper takes a `CanonicalDeviceID`, not a string.

**10. Server receive-time is authoritative.** Device time is `occurred_at`; server time is `ingested_at`. Order and partition by server time. Store and transport UTC.
*Why:* device clocks lie constantly — Chinese firmware commonly defaults to UTC+8 regardless of SIM region.
*Enforced by:* the shared `EventHeader` carries both fields, so neither can be omitted.

**11. Redis holds nothing that cannot be rebuilt.** The session registry is ephemeral, reconstructible from device reconnection.
*Why:* it sets the durability expectation and keeps Redis off the critical recovery path.
*Enforced by:* review.

**12. Protobuf field numbers are append-only.** Never reused, never retyped; `reserved` on delete.
*Why:* Kafka retains days of messages encoded with the old schema.
*Enforced by:* `buf breaking` against `main` in CI.

## Operations

**13. No metric label may contain a device ID, IMEI, IP address, vehicle registration, or session ID.** Per-device truth lives in ClickHouse and is reachable from a dashboard link.
*Why:* one high-cardinality label kills the metrics database. This is not a soft preference.
*Enforced by:* review; a cardinality check in the nightly digest.

**14. Never log IMEI, phone number, or GPS coordinates at info level.** Hex dumps are debug-only and rate-limited.
*Why:* India's DPDP Act. Location data tied to an identifier is personal data.
*Enforced by:* review.

**15. Kafka producer flush completes before process exit.** Bounded by a hard timeout under the platform's termination grace period.
*Why:* otherwise every deploy silently loses the events in flight.
*Enforced by:* ordered shutdown in `internal/app`.
