# jt-protocol-server

Fleet-telematics backend for dashcams speaking **JT/T 808-2019** (device control over long-lived raw TCP) and **JT/T 1078-2016** (audio/video), targeting 100,000+ concurrent devices.

## Status

Phase 0 — foundations. The frame layer is implemented and fuzzed; the message codec, gateway, and everything above it are not yet built. See the delivery phases in `docs/README.md`.

## Quick start

```sh
make test       # unit + component, race-enabled
make lint       # static analysis, including the pkg/ purity guard
make capacity   # regenerate the capacity and cost model
make fuzz TARGET=FuzzFramer
```

## Layout

| Path | |
|---|---|
| `pkg/` | Pure protocol codecs — no I/O, no logging, no internal imports. Enforced by depguard. |
| `internal/` | Everything with side effects: gateway, stores, media, ingest. |
| `tools/capacitymodel` | Derives every capacity and cost figure from `docs/03-capacity/assumptions.yaml`, showing its arithmetic. |
| `docs/` | Architecture, protocol references, capacity model, decisions. Start at `docs/README.md`. |

## Where to look first

- **What this is and how it fits together** — `docs/01-architecture/`
- **Rules that must not be broken** — `docs/01-architecture/invariants.md`
- **Why something is the way it is** — `docs/adr/`
- **The sharpest known hazard** — `docs/02-protocol/jt1078/device-identity.md`

Contributors, human or otherwise, should read `CLAUDE.md` before writing code.
