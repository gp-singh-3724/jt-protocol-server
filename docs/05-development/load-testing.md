# Load testing

```sh
make dev && make run          # in one terminal
make load SCENARIO=smoke      # in another
```

`jt loadtest` drives a fleet at a gateway and decides, **numerically**, whether
the result was acceptable. It exits non-zero when it was not.

## Why not just `jt sim`

`jt sim` measures from the outside. That cannot distinguish a platform that is
coping from one that is leaking a goroutine per connection and will fall over
in six hours — and the second is the failure a load test exists to catch. So
`jt loadtest` samples the gateway's `/stats` for the length of the run and
judges the server as well as the client.

## Scenarios

Defined in [`scripts/load.sh`](../../scripts/load.sh), where the criteria live
so that changing what counts as acceptable is a reviewable diff.

| Scenario | Shape | Catches |
|---|---|---|
| `smoke` | 200 devices, 30s | that load runs at all |
| `load` | 12,500 devices, 5m | one shard at its design ceiling |
| `soak` | 5,000 devices, 2h | leaks: heap and goroutine growth |
| `ramp` | 12,500 devices at 2,000/s | deploy day, the whole shard reconnecting |

## The criteria

| Criterion | Default | Means |
|---|---|---|
| `min-connected` | 0.99 | fraction of devices that authenticated |
| `max-error-rate` | 0.001 | errors over messages sent |
| `max-ack-p99` | 250ms | platform round trip: report out, `0x8001` back |
| `max-connect-p99` | 5s | dial through registration and authentication |
| `max-heap-growth` | 1.30 | late-run heap over mid-run heap |
| `max-goroutine-growth` | 1.15 | the same for goroutines |
| `max-shed` | 0 | events the publisher dropped |
| `max-panics` | 0 | handler panics |

Growth is a **median over the final third against the median over the middle
third**. The first third is warm-up and caches filling, which always grows and
never means anything; medians rather than means so one GC cycle landing inside
a window cannot decide whether a soak passed.

Setting a criterion to zero disables it, which is how a run is used to discover
a baseline before there is a number worth enforcing. A run where nothing could
be judged reports **NO VERDICT** and exits non-zero — a run that measured
nothing is not evidence, and reporting it as a pass is the most expensive kind
of green.

A partial run says so: `PASSED 4 of 8 criteria; 4 could not be judged`.

## Measured baseline

2026-08-27, darwin/arm64, one gateway, no Kafka sink and no Redis registry,
client and server on the same machine.

| | 5,000 devices, 400/s ramp, 45s |
|---|---|
| authenticated | 5,000 / 5,000 |
| errors | 0 |
| ack latency | p50 208µs, p95 704µs, **p99 2.8ms** |
| connect latency | p50 2.8ms, p95 4.1ms, **p99 7.7ms** |
| peak heap | 81.8 MiB → **17.1 KiB/conn** |
| peak process memory | 158.9 MiB → **33.3 KiB/conn** |
| goroutines | 15,011 → **exactly 3 per connection** |
| events shed | 0 |

Projected to a full shard of 12,500: ~397 MiB of process memory and ~37,500
goroutines. `gateway.bytes_per_conn` in
[`assumptions.yaml`](../03-capacity/assumptions.yaml) was updated from this
run; the previous estimate of 16,384 B was within 5% of measured live heap.

Treat these as a floor. The measurement lacked the Kafka sink and Redis
registry, ran at 5,000 rather than 12,500 connections, and shared a laptop with
its own load generator. All three push the real figure up.

## The accept backlog will bite you first

The same fleet at a **1,000/s** ramp instead of 400/s:

| | 1,000/s ramp |
|---|---|
| authenticated | 4,579 / 5,000 |
| errors | 421 |
| connect p99 | **6.1s** |

Nothing in the platform changed. The host's `kern.ipc.somaxconn` was 128, and
connections were refused by the kernel before the process ever saw them — so
the gateway's own counters looked perfectly healthy while 8% of the fleet
failed to connect.

Raise `net.core.somaxconn` on any host that will take a ramp, and rule this out
before reading a ramp result as a platform limit. It is in the
[runbook](../04-operations/runbooks/gateway-not-accepting.md) for the same
reason.

## Reading a report

`-report path.json` writes the whole thing: scenario, fleet summary with latency
percentiles, every server sample, and each criterion with its measured value and
limit. The sample series is what to plot when a growth criterion fails — the
shape says whether it is a leak, a cache filling, or one bad GC.

Latency percentiles come from a fixed-bucket histogram with eight buckets per
octave, so a reported percentile is within about 9% of the truth and is always
the bucket's **upper** bound. A percentile from this is never optimistic. Fixed
buckets rather than retained samples because 100,000 devices reporting every ten
seconds would otherwise make the load harness the thing that runs out of memory;
it is 1.6 KiB regardless of how long a soak runs.
