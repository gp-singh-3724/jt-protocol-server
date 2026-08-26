# Health, readiness and statistics

Every component serves the same three endpoints on a separate admin listener,
set with `-admin-addr` (default `:9090`, empty disables it).

| Endpoint | Answers | Use it for |
|---|---|---|
| `GET /healthz` | Is this process able to serve at all | Liveness probe, container restart policy |
| `GET /readyz` | Should traffic be sent here | Readiness probe, load balancer membership |
| `GET /stats` | What is it doing | Load tests, incident triage, dashboards |
| `GET /debug/pprof/*` | Profiles | Only with `-pprof`; see [security](security.md) |

## Why a separate listener

A gateway's own listener carries raw JT/T 808 and has no notion of an HTTP
health check. An API loaded enough to fail readiness is loaded enough that the
check would queue behind the work that made you ask. Separating them means the
answer to "is this process alive" does not wait on the thing you are worried
about.

## Liveness is not readiness

`/healthz` deliberately checks nothing but the process. A gateway holding twelve
thousand sessions with an unreachable Redis is **degraded, not dead**, and
restarting it drops every one of those sessions and fixes nothing. Configure
the liveness probe against `/healthz` and the readiness probe against
`/readyz`, never both against the same one.

`/readyz` is where dependencies matter. It runs its checks concurrently, so the
timeout bounds the slowest rather than their sum, and it survives a check that
panics. A failure names the dependency and the reason:

```json
{ "ready": false, "checks": { "postgres": "ok", "kafka": "no broker available" } }
```

Which dependencies are checked differs by component, and the difference is
intentional:

| Component | Readiness depends on |
|---|---|
| gateway | Redis, Kafka — it can serve without them, but nothing downstream sees the result |
| api | Postgres, ClickHouse — it is useless without its stores |
| worker | ClickHouse |
| media, console | Nothing; they hold no state a dependency can invalidate |

## Draining

On `SIGTERM`, readiness fails **first** and the admin listener closes **last**.
For the whole of a shutdown, `/readyz` answers:

```json
{ "ready": false, "checks": { "lifecycle": "draining" } }
```

This is the half of graceful shutdown that the thing routing traffic actually
observes. A process that goes silent at the start of its shutdown is
indistinguishable from one that crashed, and the load balancer keeps sending to
it until its own health check times out.

Give the drain enough time. A gateway's `terminationGracePeriodSeconds` must
exceed its session drain grace, or the orchestrator kills it mid-drain.

## /stats

Always includes a `runtime` block:

```json
{ "runtime": { "uptime_seconds": 3600, "goroutines": 37530,
               "heap_alloc_mib": 204.1, "total_sys_mib": 397.3,
               "gc_count": 812, "gc_pause_p99_ms": 0.48 } }
```

plus one block per component. `jt loadtest` samples this endpoint for the
length of a run and judges heap and goroutine growth from it — see
[load testing](../05-development/load-testing.md).

Two numbers to know: the gateway runs **three goroutines per connection**, and
takes roughly **33 KiB of process memory per connection**. Goroutines growing
without connections growing is a leak. Both figures were measured; see
[`03-capacity/assumptions.yaml`](../03-capacity/assumptions.yaml).

No endpoint here exposes a device identifier. That is invariant 13, and it
holds on this surface as it does in the metrics store.
