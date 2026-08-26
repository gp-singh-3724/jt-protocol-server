# jt-protocol-server

Fleet-telematics backend for dashcams speaking **JT/T 808-2019** (device control over long-lived raw TCP) and **JT/T 1078-2016** (audio/video), targeting 100,000+ concurrent devices.

## Status

| Component | State |
|---|---|
| `pkg/jt808` — protocol codec, 37 messages | working, fuzzed |
| `pkg/jt1078` — media packet codec and frame assembly | working, fuzzed |
| `pkg/jtsatl` — active-safety alarms and attachments | ⚠ built to spec, **never met hardware** |
| `jt gateway` — TCP termination, sessions, events | working |
| `jt media` — JT/T 1078 relay | working (frame fan-out; no WebRTC yet) |
| `jt ftp-ingest` — `0x9206` uploads | working |
| `jt attach-ingest` — active-safety evidence | working |
| `jt sim` — device fleet simulator | working |
| `jt worker` — telemetry into ClickHouse and Postgres | not built |
| `jt api` / `jt console` — API and operator UI | not built |
| `jt smsgw` — SMS command dispatch | library only, no command |

Storage is in-memory or on-disk. Redis, Kafka, ClickHouse and S3 slot in behind the interfaces the consumers already declare, without those consumers changing.

## Quick start

```sh
make test                      # unit + component, race-enabled, under 15s
make lint                      # static analysis, including the pkg/ purity guard
make capacity                  # regenerate the capacity and cost model
make fuzz TARGET=FuzzFramer

make build
./bin/jt sim -devices 200 -write-provisioning devices.json
./bin/jt gateway -devices devices.json -log-format text &
./bin/jt sim -devices 200 -duration 10s -location-interval 1s
```

## Layout

| Path | |
|---|---|
| `pkg/` | Pure protocol codecs — no I/O, no logging, no internal imports. Enforced by depguard. |
| `internal/` | Everything with side effects: gateway, command dispatch, media, ingest, stores. |
| `internal/gateway/session` | The session state machine: `Step(Event) []Action`, no sockets, no clock. |
| `internal/simulator` | Device fleet simulator, a library first so end-to-end tests run in-process. |
| `tools/capacitymodel` | Derives every capacity and cost figure from `assumptions.yaml`, showing its arithmetic. |
| `docs/` | Architecture, protocol references, capacity model, decisions. Start at `docs/README.md`. |

## Where to look first

- **Rules that must not be broken** — `docs/01-architecture/invariants.md`
- **Why something is the way it is** — `docs/adr/`
- **What things cost at scale** — `docs/03-capacity/GENERATED-cost.md`
- **The sharpest known hazard** — `docs/02-protocol/jt1078/device-identity.md`

## Two questions the vendor has to answer

1. **What does the device put in the JT/T 1078 twelve-digit identifier field?** It cannot hold a fifteen-digit IMEI, and truncating drops the digits that identify the manufacturer — so two devices from different ODMs can collide onto one media identity and one vehicle's video can reach a viewer who asked for another. The code resolves this through a provisioning lookup, which is correct whichever answer comes back, but the mapping has to be populated.
2. **Which active-safety protocol does the cabin variant speak?** `pkg/jtsatl` implements T/JSATL12 from the specification. Nothing in it has been checked against a real device.

Contributors, human or otherwise, should read `CLAUDE.md` before writing code.
