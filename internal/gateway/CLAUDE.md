# internal/gateway

Concurrency contracts for the TCP gateway. Violating any of these produces failures that look like device bugs and cost days to trace.

## Goroutine ownership

Each connection owns exactly two goroutines:

- **Read goroutine** — owns the `Framer` and the read buffer. It decodes, calls `Step`, and hands resulting Actions to the executor. It must never block on a downstream system.
- **Write goroutine** — the *only* goroutine permitted to call `Write` on the `net.Conn`, ever. Everything that wants to send a frame puts it on the bounded write channel.

Concurrent writes to a TCP connection interleave frames and corrupt the stream. There is no lock that makes it acceptable; the single-writer rule is the design.

## Session logic is pure

```go
func (m *Machine) Step(e Event) []Action
```

Events in, **Actions as values** out — `SendFrame`, `PublishEvent`, `SetTimer`, `RegisterSession`, `CloseConn`. The machine performs no I/O and holds no references to sockets, producers, or clocks.

The I/O shell that executes Actions is small and gets a handful of socket tests. Everything interesting — registration, auth failure, heartbeat timeout, duplicate login, drain, unknown message policy — is tested as a table of (state, event) → actions, in microseconds, with no goroutines and no sleeps.

Do not "simplify" this by having the machine call the Kafka producer directly. That change would convert the entire test suite from table-driven to sleep-based and flaky.

## Bounded, always

| Structure | Bound | On exceeding |
|---|---|---|
| Write channel | 16–32 frames | Command: fail fast with `ErrWriteQueueFull`. Best-effort push: drop and count. |
| Frame buffer | `MaxFrameSize` | Discard partial frame, resync at next delimiter, count `oversize`. |
| Reassembly, per session | max packets, max bytes, max pending | Typed error, count. |
| Reassembly, global | shared byte budget | Reject new sessions' fragments. Per-session limits × 100k sessions is still hundreds of GB. |

Never an unbounded channel. Never a map keyed by device ID without an eviction policy.

## Memory budget

At 12,500 connections per instance, per-connection cost is a fleet-level number. Budget ~16 KB: two goroutine stacks, a **4 KB** reader, and the write channel. Do **not** give each connection a 64 KB buffer — that is 800 MB per instance for buffers alone. Large frames use a `sync.Pool` of scratch buffers, not a permanently large per-connection buffer.

This figure is currently marked low-confidence in `docs/03-capacity/assumptions.yaml`. Measure it in the first load run and correct the assumption.

## Timeouts and testing

Use plain `time` in production code. Do **not** build a `Clock` interface — Go 1.26's `testing/synctest` gives tests a fake clock with no production contortion, so the 90-second session TTL is verified at the 89s/91s boundary in about a millisecond.

Test the shell over `net.Pipe` — it is durably blocking, so it works inside synctest bubbles. But always also run the suite over `testkit.AdversarialPipe`, which splits writes inside escape sequences and at header boundaries. A plain pipe never fragments the way TCP does and will not catch the bug that actually bites at 3am under 4G packet loss.

Real loopback sockets are reserved for what pipes cannot model: read deadlines, half-close, RST, accept backlog, and file-descriptor accounting.

## Shutdown

Order matters and is not expressible as a pile of `defer`s:

1. Deregister from the load balancer.
2. Stop accepting new connections; keep existing ones.
3. Publish "draining"; wait a grace window for in-flight commands.
4. Close connections in **jittered waves** — 12,500 devices reconnecting in the same second is a self-inflicted thundering herd.
5. Remove session registry entries **actively**. Leaving 12,500 ghost entries to expire by TTL breaks command routing for 90 seconds after every deploy.
6. Flush the Kafka producer. This must complete, or every deploy loses in-flight events.

Bound the whole sequence under the platform's termination grace period and log whatever did not finish.

## Panic recovery

Mandatory on every handler. Recover, log the offending frame as hex at debug level, drop that one connection, keep the process. One malformed frame must never take down the 12,500 sessions sharing this instance.
