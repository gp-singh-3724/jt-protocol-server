# Scaling playbook

What breaks first at each threshold, what to change, and roughly what it costs. Figures come from [`GENERATED-capacity.md`](GENERATED-capacity.md); regenerate with `make capacity`.

## 1,000 devices — pilot

**Load.** 133 msg/s, 8.6M rows/day, ~20 concurrent streams.

Everything runs on one instance. In-memory registry, one gateway, one relay. Nothing here is stressed.

**What to do:** get a device of each variant onto a bench and start capturing frames. This is the only phase where that is cheap, and everything afterwards depends on it.

## 25,000 devices — launch

**Load.** 3,325 msg/s, 216M rows/day, 1,250 concurrent streams, 0.64 Gbps on sub-stream.

**Breaks first:** the in-memory session registry. A second gateway instance cannot see the first one's sessions, so commands stop routing.

**Change:** Redis registry, two or three gateway instances behind a TCP load balancer. Telemetry moves to ClickHouse — at 216M rows a day Postgres is already the wrong shape.

**Cost:** egress $10K/mo on AWS, $415 on bare metal. The relocation argument starts to bite here.

## 100,000 devices — year one

**Load.** 13,300 msg/s, 864M rows/day, 315B rows/year, 5,000 concurrent streams, 2.56 Gbps.

**Breaks first:** the event backbone. Direct writes to ClickHouse at 13,300/s couple ingest availability to storage availability; a slow write becomes a disconnected fleet.

**Change:** Kafka between gateway and storage, partitioned by device. Eight gateway instances at the 12,500 budget. Media relay to bare metal — $478K/year says so.

**Watch:** the per-connection memory figure. It is marked low-confidence in `assumptions.yaml` because it has never been measured, and eight instances is where being wrong about it becomes expensive.

## 300,000 devices — year three

**Load.** 39,900 msg/s, 2.6B rows/day, 15,000 concurrent streams, 7.68 Gbps.

**Breaks first:** ClickHouse merges, and the reconnect storm. Losing one of 24 instances sends 12,500 devices back at once.

**Change:** sharded ClickHouse. Accept-rate limiting becomes load-bearing rather than precautionary. Multi-region if the fleet has spread — the relay's per-region allocation hook exists for this.

**Cost:** egress $1.4M/year on AWS versus $60K on bare metal. At this point the media tier is not a cost optimisation, it is the business model.

## Numbers to distrust

Four inputs are estimates rather than measurements, and every projection above rests on them:

| Input | Why it matters |
|---|---|
| `gateway.bytes_per_conn` | Multiplies by 100,000. **Measured 2026-08-27**: 33.3 KiB of process memory per connection at 5,000 connections. See [load testing](../05-development/load-testing.md). Remeasure on the deployment platform, with the Kafka sink and Redis registry present. |
| `media.streams_per_relay` | Decides node count and therefore the relocation threshold. |
| `snapshots.enabled_fraction` | The difference between 0.7 and 86 TB a day. |
| `prices.baremetal_egress_per_gb` | Unmetered versus 95th-percentile billing is most of the saving. Get a quote. |
