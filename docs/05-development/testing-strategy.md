# Testing strategy

The failure this suite exists to prevent is not a crash. A crash is loud and fixed within the hour. It is *0.3% of location reports carrying a latitude off by a factor of ten because one firmware sets a version bit wrong* — silent, corrupting 864 million rows a day, and invisible until a customer complains.

Everything below is arranged to make that loud.

## Shape

Not a pyramid — a skewed diamond. The risk here is concentrated in byte-level parsing and stateful concurrency, so the base is fat and the mocked-service tier that dominates typical Go backends is empty.

| Tier | Effort | Budget | Where |
|---|---|---|---|
| Codec and pure logic | 45% | <5s | `pkg/**` |
| Component, faked deps | 20% | <30s | `internal/**` |
| Integration, real infra | 15% | <90s | **not built — no container runtime** |
| End-to-end via simulator | 12% | <2min | `internal/gateway/e2e_test.go` |
| Load, soak, chaos | 5% | nightly | not built |
| Hardware interop | 3% | — | blocked: no device |

`make test` must stay under 15 seconds. Past that it stops being run and the strategy collapses. It currently runs in about four.

## Fixtures

Two roots, deliberately different rules:

- **`testdata/spec/`** — hand-built from the standard. `-update` may regenerate the expected decode.
- **`testdata/capture/`** — real device bytes. **`-update` refuses to touch it.** A capture's expected output changes only through a reviewed edit with a written reason.

That asymmetry is the point: it means a failing test can never be "fixed" by accepting corrupted output.

Coverage is currently 37 of 37 implemented messages. Three fixtures carry bytes computed independently of this codec and so validate it; the rest are generated specimens that pin behaviour without proving it. **Replacing them with real captures is the highest-value testing work available.**

## Properties over examples

The most valuable test in the repository is chunk-invariant framing: no matter how TCP segments the stream — *including a boundary falling inside a `7D 02` escape pair* — the framer recovers exactly the frames sent. Naive framers fail it immediately, and it is the bug that bites at 3am under packet loss.

Others: round-trips, exhaustive single-bit checksum sensitivity, fragmentation as a bijection, and — for JT/T 1078 — that fields absent for a data type decode as zero rather than as whatever followed them.

## Fuzzing

Nine targets across the three codecs, seeded automatically from every fixture. Any real frame captured becomes a fuzz seed for free, so the corpus grows with the fleet.

The invariants asserted are not just "does not panic": reassembly asserts its byte budget after *every* operation, which makes memory exhaustion structurally impossible rather than merely unobserved.

Run one with `make fuzz TARGET=FuzzFramer`.

## No mock frameworks

Not for internal interfaces. Those tests assert that the code calls the functions the code calls; they break on every refactor and find nothing. Fakes here are real implementations we own — the in-memory registry, the memory blob store, the simulator.

The simulator is a library first and a command second, which is what lets end-to-end tests run a fleet in-process. Devices are seeded from `hash(scenarioSeed, index)`, so a failure at ten thousand devices is reproducible by rerunning one.

## Coverage

Repository-wide coverage percentage is a distraction that would make this suite worse — it rewards testing constructors and error-wrapping paths. Track these instead:

1. **Fixture coverage** — message IDs with a reviewed *real-capture* fixture. Currently zero; this is the honest number.
2. **Fuzz new-coverage rate** — should trend to zero. A spike means something risky just changed.
3. **Production anomaly rate per firmware** — the only measure of the decoder against reality. Needs the conformance job, which does not exist.

## Gaps

- **No integration tier.** No container runtime on this machine, so nothing has run against real Redis, Kafka or ClickHouse.
- **No load, soak or chaos runs.** The simulator can drive them; the harness and pass criteria are not written.
- **No hardware.** Everything is tested against a reading of the standard, which is a hypothesis.
