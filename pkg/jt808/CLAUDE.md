# pkg/jt808

Read this before adding or changing anything in the JT/T 808 codec.

## The purity rule

This package imports no `net`, `os`, `log/slog`, `context`, or anything from `internal/`. `depguard` enforces it — a violation fails `make lint`, not review. If you find yourself wanting I/O here, the work belongs in the caller. See ADR-0003.

## Helpers that already exist — reuse, do not rewrite

Before writing a conversion, check for it. A fifth hand-rolled BCD converter is how subtle divergence gets in.

| Need | Use |
|---|---|
| Escape / unescape | `AppendEscaped`, `AppendUnescaped` |
| XOR checksum | `Checksum` |
| Whole frame in / out | `AppendFrame`, `DecodeFrame` |
| Stream splitting | `Framer` |

## Adding a message

1. **Add it to `messages.yaml`** — id, name, direction, versions, subpackage capability, ack. This is the single source of truth: it generates the constants, the registry, direction and version metadata, `String()`, and the documentation table. Nothing else declares a message ID.
2. **Run `make gen`.**
3. **Create `body_<hex>_<snake_name>.go`.** Hex in the filename so `ls | grep 8103` finds it from a hexdump; the type name is semantic (`SetParams`, not `Msg8103`).
4. **Document the byte layout as one table** in the type's doc comment — offset, length, field. One table, then silence in the function body. Do not annotate individual `binary.BigEndian` calls.
5. **Add a fixture** in `testdata/spec/<hex>-<name>.txtar`, hand-built from the standard. The shared runner picks it up; there is no Go boilerplate to write.
6. **Verify** with `make test PKG=./pkg/jt808`.

A message without a fixture fails `TestRegistryCompleteness`. That is deliberate — it is what makes *fixtures ÷ implemented* a real progress metric.

## Fixtures: two roots, different rules

- **`testdata/spec/`** — hand-authored from the standard. `-update` may regenerate the expected decode.
- **`testdata/capture/`** — **immutable evidence** from real hardware. `-update` must refuse to touch it. A capture's expected output changes only through a reviewed change with a written justification.

That asymmetry exists so you cannot "fix" a failing test by accepting corrupted output. Every capture carries provenance: device model, firmware, capture date, and whether a human confirmed the decode against the physical device.

Every fixture is automatically a fuzz seed. That is why capturing real frames is the highest-leverage thing you can do for codec confidence.

## Traps specific to this protocol

- **Escape before checksum on the way in, checksum before escape on the way out.** Reversing this is the most common defect in JT808 implementations. The split between `Framer` (delimiting only) and `DecodeFrame` (unescape + verify) exists to make the ordering hard to get wrong.
- **Version detection is bit 14** of the body-properties word — mask `0x4000`. A misread shifts every later field by five bytes and still yields a plausible-looking position. Some vendors set the bit wrong; trust the body length when they disagree.
- **BCD, not ASCII, not integers**, for phone numbers and timestamps. `BCD[6]` timestamps are `YYMMDDhhmmss` in **UTC+8**.
- **Coordinates are unsigned**, degrees × 10⁶ — the hemisphere lives in the status bitfield.
- **Serial numbers are uint16 and wrap.**
- **Text is GBK**, sometimes GB2312. Convert at this boundary; above it, everything is UTF-8.
- **Never trust a length field.** Bounds-check before every slice; return a typed error, never panic.

## Errors

Sentinels (`ErrShortFrame`, `ErrTrailingEscape`) where callers branch. Typed errors (`ChecksumError`, `EscapeError`) where the caller needs forensic detail for a metric label or a log line. In the hot path prefer sentinels — allocating a wrapped error per malformed frame is a denial-of-service vector when a broken device spews garbage at 100 Hz.
