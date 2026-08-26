# jt-protocol-server

Fleet-telematics backend for dashcams speaking **JT/T 808-2019** (device control over long-lived raw TCP) and **JT/T 1078-2016** (audio/video). Target 100,000+ concurrent devices on AWS ap-south-1. Built solo with AI assistance.

Architecture: `docs/01-architecture/system-overview.md` · Invariants: `docs/01-architecture/invariants.md` · Protocol byte layouts: `docs/02-protocol/` · Decisions: `docs/adr/`

For any non-trivial task, read `docs/README.md` first and follow the matching reading path.

## Commands

Always use `make` targets. Do not invent `go` invocations.

| Target | Does |
|---|---|
| `make build` | build the `jt` binary |
| `make test` | unit + component, `-race -short`. **Must stay under 15s.** |
| `make test PKG=./pkg/jt808` | one package |
| `make test-one NAME=TestDecodeLocation` | one test |
| `make test-int` | integration, needs a container runtime |
| `make fuzz TARGET=FuzzFramer` | fuzz one target for 30s |
| `make lint` | golangci-lint + buf lint |
| `make gen` | regenerate message registry + docs from `messages.yaml` |
| `make capacity` | regenerate `docs/03-capacity/GENERATED-*.md` |
| `make bench` | codec benchmarks |
| `make dev` / `make run` / `make sim` / `make demo` | local stack — **not implemented until phase 2** |

## Repository map

| Path | Holds |
|---|---|
| `pkg/jt808`, `pkg/jt1078`, `pkg/jtsatl` | **Pure protocol codecs.** No I/O. See invariant 1. |
| `pkg/jt808/messages.yaml` | Single source of truth for all 67 implemented message IDs — generates Go + docs |
| `internal/app` | Shared bootstrap: config, logging, health, ordered shutdown |
| `internal/gateway` | TCP listener, connection shell, dispatch |
| `internal/gateway/session` | Pure session state machine (`Step(Event) []Action`) |
| `internal/session` | Redis session registry (device → gateway instance) |
| `internal/command` | Dispatch and response correlation |
| `internal/device` | Vendor quirk profiles |
| `internal/events` | Kafka topics, producer, protobuf envelopes |
| `internal/store/{pg,ch,s3,redis}` | Storage adapters |
| `internal/simulator` | Device fleet simulator — a **library**, wrapped by `cmd/jt sim` |
| `internal/wirelog` | Always-on frame recording |
| `tools/capacitymodel` | Capacity/cost model; emits generated docs + `capacity.json` |
| `tools/wiretool` | Promotes a captured frame into a test fixture |

## Architectural invariants — NEVER violate

This is the working summary. `docs/01-architecture/invariants.md` is the
canonical list and its numbering is the one code comments cite — they are not
the same numbers.

1. **`pkg/` is pure.** No I/O, no `context`, no logging, no `internal/` imports. Enforced by depguard; a violation fails the build.
2. **Exactly one goroutine writes to a `net.Conn`.** All writes go through that connection's write channel. Concurrent writes interleave frames and corrupt the stream.
3. **No unbounded channels, queues, maps or buffers anywhere.** Every queue has a limit and an explicit drop-or-block policy.
4. **All Kafka messages are keyed by canonical device ID.** Per-device ordering is a correctness requirement, not a nicety.
5. **Decoders never retain the input slice.** Anything outliving the call is copied.
6. **Handlers never block the read loop.** Slow work goes to a worker pool or to Kafka.
7. **Every handler runs under panic recovery.** One malformed frame must never kill 12,500 sessions.
8. **Server receive-time is authoritative.** Device time is data (`occurred_at`), server time is truth (`ingested_at`). Never conflate them. Store and transport UTC.
9. **Never log IMEI, phone number, or GPS coordinates at info level.** India DPDP Act exposure. Hex dumps are debug-only and rate-limited.
10. **No metric label may contain a device ID, IMEI, IP, or session ID.** Per-device truth lives in ClickHouse. One violation kills the metrics store.

## Code style

Deltas from stock Go only.

- **No interface until there are two implementations or a test genuinely needs a fake.** Interfaces are declared by the *consumer*, not beside the implementation.
- Errors: lowercase, package-prefixed, no trailing punctuation. Sentinels where callers branch; typed errors where callers need forensics. Wrap with `%w` only when adding context the callee couldn't know — never `fmt.Errorf("failed to X: %w", err)`.
- No `Get` prefix on getters. Consistent initialisms: `deviceID`, `msgID`, `IMEI`, `ICCID`, `URL` — never `Id`, `Imei`.
- Message constants are `MsgXxx`; body types are semantic (`LocationReport`); files are `body_<hex>_<name>.go` so a hexdump maps to a file via `ls | grep`.
- Table-driven tests with named subtests. A new message means a fixture file plus a round-trip test.
- **No new third-party dependency without asking first.**
- "Functional" here means pure functions, immutable data, and errors as values. It does **not** mean `Option[T]`, `Result[T]`, monads, or method chains — Go has no higher-kinded types and these read badly.

## Comments

The code says *what*; a comment says *why*. If a comment restates the code, delete it. If code needs a comment to be understood as *what*, rename things instead.

**Must** be commented: exported identifiers (godoc form, full sentence starting with the name); package docs in `doc.go`; byte layouts as **one compact offset/length/field table** in the type's doc comment; **every spec deviation and vendor workaround, with evidence** (model, firmware, date, and the fixture proving it); concurrency and buffer-ownership contracts; non-obvious performance decisions.

**Must not**: restate code; commented-out code; banner dividers; file headers with author/date; trivial getters; copies of `docs/02-protocol/` tables — cite them, never duplicate.

## Binary protocol pitfalls

These cause most JT808 bugs. Read before touching codec code.

- **Big-endian everywhere.** `binary.BigEndian`, always.
- Frames delimited by `0x7E`. Escaping is `0x7D 0x02 → 0x7E` and `0x7D 0x01 → 0x7D`. **Unescape before checksumming; escape after.** Wrong order is the single most common bug in this protocol.
- Checksum is **XOR** over the unescaped header+body, excluding both delimiters and the checksum byte itself.
- Phone numbers and timestamps are **BCD**, not ASCII and not integers. `BCD[6]` timestamps are `YYMMDDhhmmss` and are specified in **UTC+8** — devices frequently default to Beijing time regardless of SIM region. Normalise on ingest.
- Text fields are **GBK** (some vendors GB2312), never UTF-8. Convert at the codec boundary; everything above it is UTF-8.
- Coordinates are degrees × 10⁶ as **unsigned** ints — **the sign lives in the status bitfield**, not the coordinate. Chinese devices may emit **GCJ-02**; India needs WGS-84. Check per vendor profile.
- Speed is 0.1 km/h. Altitude is metres. Direction is 0–359.
- **2019 vs 2013 headers differ** (body-properties bit 14, an extra version byte, BCD[10] vs BCD[6] device ID). Some vendors set the bit wrong. A one-bit misread shifts every later field by 5 bytes and still yields a plausible-looking position.
- **Message serial numbers are uint16 and wrap.** Correlation keys need a monotonic epoch or you get cross-talk after 65,536 messages on one connection.
- Sub-package reassembly needs a **bounded, TTL'd** buffer with a global byte budget. A device sending packet 1 of 100 and stopping is a memory-exhaustion vector across 100k connections.
- `0x0200` additional info is a **TLV list with vendor extensions**. Unknown IDs increment a metric and are skipped — never fatal.
- JT/T 1078 media headers are **variable length**: audio frames omit the two interval fields that video frames carry. Do not assume a fixed offset.
- **JT/T 1078 identifies the device with BCD[6] = 12 digits, but an IMEI is 15.** See `docs/02-protocol/jt1078/device-identity.md` — naive truncation collides across vendors.

## Do not

AI assistants add abstraction by default. This list is the counterweight.

- No DI framework (`fx`, `dig`). Manual wiring in `internal/app`; `wire` only if that passes ~250 lines.
- No reflection or struct-tag-driven binary codec. Hand-written codecs are debuggable in a hexdump and fuzzable to a line number.
- No generic `EventBus` interface over Kafka. You are not swapping Kafka, and the abstraction costs you partitions, headers, and consumer groups.
- No repository pattern over ClickHouse or S3.
- No mock frameworks for internal interfaces. Use `kfake`, `miniredis`, real containers, or a fake you own.
- No interface with one implementation. No `init()` for registration — use an explicit `registerAll`.
- No clean/hexagonal layering across the repo. The one seam that matters is `pkg/` purity.
- No `Clock` interface — Go 1.26 `testing/synctest` makes it obsolete.

## Definition of done

Builds · `make lint` clean · `make test` passes with `-race` · new messages have a fixture and a fuzz seed · exported symbols documented · spec deviations commented with evidence · no new dependencies · `docs/02-protocol/` updated if the wire understanding changed.

## Glossary

**JT/T 808** Chinese national standard for vehicle terminal ↔ platform comms · **JT/T 1078** its audio/video companion · **T/JSATL12** ("苏标") the active-safety extension carrying ADAS/DSM alarms and attachment upload · **terminal** the device · **platform** this server · **ADAS** forward-collision/lane-departure warnings · **DMS** driver monitoring (fatigue, distraction) · **TLV** tag-length-value · **sub-package** a message split across frames · **general response** `0x0001`/`0x8001`, the universal ack · **auth code** issued at registration, presented at `0x0102` · **sub-stream** the low-bitrate video channel, our live-view default.
