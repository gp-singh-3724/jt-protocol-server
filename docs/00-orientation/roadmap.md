# Roadmap

What exists, what does not, and what has to happen before any of it faces a real fleet.

## Built

| Phase | Delivered |
|---|---|
| 0 | Frame layer (escaping, XOR checksum, streaming framer), lint guardrails enforcing `pkg/` purity, capacity model |
| 1 | JT/T 808 codec: header with 2013/2019 reconciliation, 24 core message bodies, bounded sub-package reassembly, distinct device-identity types |
| 2 | Gateway: pure session state machine, I/O shell, provisioning whitelist, session registry, event publisher with a shedding policy, wire log, device simulator |
| 3 | Command dispatch with wrap-safe correlation, audit trail, SMS fallback library |
| 4 | JT/T 1078: variable-length media header, frame assembly, relay with identity resolution and codec policy; 9 signalling messages |
| 5 | Object storage, snapshot admission control, FTP upload ingest |
| 6 | T/JSATL12 active-safety alarms and attachment ingest |
| 7 | Storage adapters: Redis session registry and command router, Kafka producer, ClickHouse, Postgres, S3-compatible blob store |
| 8 | Worker: events into ClickHouse and Postgres, batched, with dead-lettering and per-device status throttling |
| 9 | API: REST over the fleet, devices, tracks, alarms and commands, plus a server-sent event stream |
| 10 | WebRTC delivery: assembled JT/T 1078 frames to a browser over WHEP |
| 11 | Console: fleet map, device detail, wire tap, command console with byte preview, live video, alarm feed, health |
| 12 | Local stack: compose for the backing services, `jt stack` for the components, container image, CI and nightly fuzzing |
| 13 | Health, readiness and statistics on every component; `jt loadtest` with numeric pass criteria |
| 14 | The rest of the JT/T 808 message set — 67 identifiers — plus geofencing, over-the-air upgrade, stored-media retrieval, driver identity and terminal attributes, each reachable from the API and the console |

Sixty-seven message identifiers are implemented, every one with a fixture and
therefore a fuzz seed, and every uplink message is handled by the session
machine rather than refused. Three of those fixtures carry bytes computed independently of this codec; the rest are generated specimens.

`jt help` lists every component. All of them run, and `make demo` runs all seven
at once against a simulated fleet.

## Measured, not estimated

One load run replaced a guess with a number. 5,000 devices against one gateway,
400 connections per second, 45 seconds: all authenticated, zero errors,
acknowledgement p99 of 2.8ms, connect p99 of 7.7ms, and 33.3 KiB of process
memory and exactly three goroutines per connection. See
[`05-development/load-testing.md`](../05-development/load-testing.md).

That is a laptop with the Kafka sink and Redis registry absent, at 5,000
connections rather than the 12,500 a shard is sized for, sharing a machine with
its own load generator. Treat it as a floor.

## Not built

- **AWS infrastructure, provisioned** — `deploy/terraform/pilot` has been
  applied, deployed onto, exercised and destroyed twice. The second run
  verified every fix from the code review on a genuinely fresh instance:
  secrets absent from user-data, bind-mount ownership correct on first boot,
  Parameter Store rendering, the data path, the command path, the attachment
  and FTP ports, a rollback that stays rolled back, and reboot survival with
  telemetry and Kafka topics intact. Nothing is currently provisioned; that is
  a deliberate teardown, not an untested configuration.

  Measured from India to `ap-south-1`: acknowledgement p50 37 ms, connect p50
  74 ms, zero errors.

- **A multi-architecture image** — the image builds and runs, but only for
  arm64, which is what this machine and the Graviton instance in
  `deploy/terraform/pilot` both are. It has never been built for amd64, and
  buildx is not installed here, so an Intel machine cannot build for the pilot
  today. `scripts/deploy-pilot.sh` refuses rather than pushing the wrong one.
- **Remote Terraform state** — state is a local file holding two passwords in
  clear. Losing it orphans every resource; it cannot be shared. Move it to S3
  with locking before a second person touches this.
- **An SMS carrier** — `jt smsgw` renders commands and refuses to send them.
  Choosing a provider is a business decision; the transport behind it is an
  afternoon once made.
- **Authentication on the API and console** — deliberate, not missing. Both run
  behind an identity-aware proxy and both say so at startup. See
  [`04-operations/security.md`](../04-operations/security.md).
- **Multi-region** — the design keeps it open. Nothing implements it.

## Blocked on the vendor

Two questions gate real work, and neither can be answered from the specification:

1. **What does a terminal put in the JT/T 1078 twelve-digit identifier?** See `docs/02-protocol/jt1078/device-identity.md`. Until this is known, the provisioning mapping cannot be populated and no media stream will be admitted.
2. **Which active-safety protocol does the cabin variant speak?** `pkg/jtsatl` implements T/JSATL12 from the standard and has never met hardware.

## Before a fleet

In rough order of what would hurt most if skipped:

1. **Get one device of each variant onto a bench.** Everything up to that point is tested against a reading of the standard, which is a hypothesis. Capture frames, promote them into `testdata/capture/`, and let them start seeding the fuzzer.
2. **Run the stack under Compose, not just the test tier.** The adapters are now
   proven against real Redis, Kafka, ClickHouse, Postgres and MinIO, but
   `docker-compose.full.yml` — startup ordering, signal handling, the things
   that only appear under a runtime — has still never been brought up.
3. **Confirm what a terminal actually names its attachment files.** Manifests
   are indexed by declared filename because the attachment connection carries
   nothing else, and two vehicles claiming one name inside a window resolve to
   neither. How often that happens depends entirely on the vendor's naming
   scheme, which is unknown.
4. **Remeasure the per-connection memory budget on the deployment platform,** with Kafka and Redis attached and at a full shard of 12,500. The figure in `assumptions.yaml` is now measured rather than guessed, but it was measured on the wrong machine under the wrong conditions and is a floor.
5. **Establish the relay's real stream capacity.** `media.streams_per_relay` is still a guess, and unlike the connection budget nothing has measured it.
6. **Raise `net.core.somaxconn`** on any host that will take a connection ramp. The default cost 8% of a fleet in testing, and it fails in a way that leaves every application counter looking healthy.
7. **Recalibrate the fleet-behaviour alert thresholds** after two weeks of baseline. Trucks parked in basements are legitimately offline.
