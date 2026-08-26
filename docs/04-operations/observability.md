# Observability

What this platform emits, what it deliberately does not, and how to find out
why a device is misbehaving.

Three layers, each answering a different question:

| Layer | Answers | Where |
|---|---|---|
| Counters (`/stats`) | Is the platform healthy | [health and readiness](health-and-readiness.md) |
| Structured logs | What happened, in order | stdout, JSON in production |
| Wire log | What the bytes actually were | `var/wire.jsonl`, sampled |

## The rule that governs all three

**No metric label, log field at info level, or dashboard dimension may contain
a device identifier, IMEI, phone number, IP, session id, or GPS coordinate.**

Two reasons, and both are sufficient on their own. India's DPDP Act treats
vehicle location tied to an identifiable person as personal data, and a metrics
store is rarely access-controlled to that standard. And a label with 100,000
values is a metrics store that falls over: cardinality is the one failure mode
that takes the observability system down at exactly the moment you need it.

Per-device truth lives in ClickHouse, which is queryable, access-controlled and
built for it. Invariants 13 and 14 in
[`01-architecture/invariants.md`](../01-architecture/invariants.md), which is
where the canonical numbering lives.

## Counter taxonomy

Counters are aggregates by **reason**, never by device.

Frame-level rejections, from `FramerStats` in
[`pkg/jt808/frame.go`](../../pkg/jt808/frame.go):

| Counter | Means | Normal? |
|---|---|---|
| `Discarded` | bytes dropped resynchronising | A trickle is normal; a flood is a framing bug or a hostile device |
| `Frames` | complete frames yielded | |
| `Oversize` | frame past the ceiling, dropped | Never normal — investigate |

A checksum mismatch is not a framer counter: the framer's job ends at
delimiting. It surfaces one level up as `decode_errors{reason="checksum"}`,
alongside `framing`, `subpackage` and `subpackage-body`. A few mean a bad
radio link; many mean the escaping and checksum order is wrong somewhere —
unescape before checksumming, escape after.

Gateway counters, from `Snapshot` in
[`internal/gateway/metrics.go`](../../internal/gateway/metrics.go):

| Counter | Watch for |
|---|---|
| `conns_accepted`, `sessions_opened` | opened far below accepted means handshakes failing |
| `admission_refusals` | the connection ceiling is reached |
| `conns_closed{reason}` | the reason distribution is the first thing to look at in an incident |
| `frames_by_msg_id` | by message id, not by device — the taxonomy is the message set |
| `decode_errors{reason}` | a fixed, low-cardinality set: `checksum`, `escape`, `version-mismatch`, `field-range`, `truncated`, `bcd`, `encrypted`, `oversize`, `framing`, `subpackage`, `subpackage-body`, `other`. A new reason appearing after a firmware rollout is the signal |
| `anomalies{kind}` | protocol-legal but suspicious: serial jumps, version mismatches |
| `write_drops` | a write channel filled; the connection was too slow |
| `publish_failures{reason}` | the event pipeline is backing up |
| `panics` | **must be zero.** Recovery keeps the process alive; a non-zero count is a bug with a fixture waiting to be written |

## Alert on these

| Alert | Threshold | Because |
|---|---|---|
| `panics` > 0 | any | a malformed frame reached a handler that could not cope |
| `readyz` failing | 2 consecutive | the instance should already be out of rotation |
| goroutines / sessions ≠ ~3 | sustained | the gateway runs exactly three per connection; drift is a leak |
| `shed` > 0 | any, sustained | the publisher is dropping events, so data is being lost |
| `admission_refusals` rising | any | at the connection ceiling; add an instance |
| `decode_errors` new reason | any | usually a firmware rollout; capture a frame before it stops |

## The wire log

Sampled raw frames, written to a path the operator chooses (`-wire-log`), at a
fraction set by `-wire-sample` (1% by default).

It exists because **a firmware quirk that was not recorded cannot be
reproduced**. A truck in another state cannot be asked to resend the frame, and
this protocol's failures are the kind that produce plausible-looking wrong
answers rather than errors — a one-bit version misread shifts every later field
by five bytes and still decodes to a position.

Sampling keeps the volume affordable. At 100,000 devices reporting every ten
seconds, 1% is still 100 frames a second; full capture is for a single device
under investigation, not for a fleet.

Promote a captured frame into a permanent test fixture with `tools/wiretool`.
That is the path from "a device did something strange" to "a test that fails
until it is handled".

Because the wire log contains raw device data — identifiers and positions — it
is subject to the same handling as any other personal data. Choose its path
deliberately and give it a retention.

## Finding out why one device is misbehaving

Not from metrics — they are aggregate by design. Use the console's **wire tap**
(Device → Wire tap), which shows raw hex beside decoded fields for one device,
expires on its own, and is limited across the fleet. Raw bytes beside the
decode is the only view that shows a misread bitfield, because the decoded view
alone looks entirely reasonable.
