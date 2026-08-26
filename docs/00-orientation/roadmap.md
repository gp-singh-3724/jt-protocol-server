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

Thirty-seven message identifiers are implemented, every one with a fixture. Three of those fixtures carry bytes computed independently of this codec; the rest are generated specimens.

## Not built

- **`jt worker`** — nothing consumes the event stream into ClickHouse or Postgres yet. Events are published to an in-memory sink.
- **`jt api` and `jt console`** — no HTTP surface and no operator UI. The wire tap, the fleet map and the command console described in the architecture do not exist.
- **WebRTC** — the media relay assembles frames and fans them out to subscribers. Nothing converts those frames into something a browser can play; that is where Pion goes.
- **Real infrastructure** — Redis, Kafka, ClickHouse, S3. Each has an interface declared by its consumer and an in-memory implementation behind it, so adding the real one changes no caller.
- **Deployment** — no Terraform, no container images, no CI pipeline.

## Blocked on the vendor

Two questions gate real work, and neither can be answered from the specification:

1. **What does a terminal put in the JT/T 1078 twelve-digit identifier?** See `docs/02-protocol/jt1078/device-identity.md`. Until this is known, the provisioning mapping cannot be populated and no media stream will be admitted.
2. **Which active-safety protocol does the cabin variant speak?** `pkg/jtsatl` implements T/JSATL12 from the standard and has never met hardware.

## Before a fleet

In rough order of what would hurt most if skipped:

1. **Get one device of each variant onto a bench.** Everything up to that point is tested against a reading of the standard, which is a hypothesis. Capture frames, promote them into `testdata/capture/`, and let them start seeding the fuzzer.
2. **Install a container runtime** and build the integration tier. There is none on the current machine, so nothing has been tested against real Redis, Kafka or ClickHouse.
3. **Measure the per-connection memory budget.** `gateway.bytes_per_conn` in `assumptions.yaml` is marked low-confidence because it is an estimate; the capacity model rests on it.
4. **Establish the relay's real stream capacity.** `media.streams_per_relay` is likewise a guess.
5. **Recalibrate the fleet-behaviour alert thresholds** after two weeks of baseline. Trucks parked in basements are legitimately offline.
