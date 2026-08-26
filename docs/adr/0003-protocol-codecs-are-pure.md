# 0003. Protocol codecs are pure functions

- Status: accepted
- Date: 2026-08-26
- Confidence: high
- Tags: protocol

## Context

The codecs parse attacker-controlled bytes from 100,000 devices. The failure we
actually fear is not a crash — that is loud and fixed within the hour. It is
silent corruption: a fraction of location reports decoded with latitude off by a
factor of ten because a device sent a 2013-shaped header with the 2019 version
bit set. That corrupts 864M rows/day and stays invisible until a customer
complains.

Making that class of bug findable before production is the single highest-value
thing the architecture can do.

## Decision

`pkg/jt808`, `pkg/jt1078` and `pkg/jtsatl` are pure: bytes in, values and errors
out. No I/O, no `context`, no logging, no clock, no global state, and no imports
from `internal/`.

This is enforced by `depguard` rather than by convention, so a violation fails
the build.

## Options considered

- **Pure library, enforced (chosen)** — enables exhaustive fuzzing, table tests
  driven by golden files, and reproduction of any bug from a single hex string.
- **Codec with an injected logger and metrics** — the conventional shape, but it
  makes fuzzing awkward, adds allocation to the hot path, and lets a decoder
  quietly acquire a dependency on a database lookup for vendor quirks.
- **Reflection or struct-tag driven codec** — tempting for ~80 messages, but it
  cannot express JT808's length-prefixed TLVs and conditional fields without a
  tag mini-language, it is slow, and it defeats fuzzing's ability to point at a
  line. AI assistance makes hand-written codecs cheap to produce anyway.

## Consequences

**Good:** fuzzing is trivial and has already run ~7.5M executions against the
frame layer; any decode bug reproduces offline; the packages are publishable.
**Bad:** vendor quirks must be passed in explicitly as options rather than
looked up, which makes some call sites more verbose.
**Neutral:** metrics about decode failures are emitted by the *caller*, from the
typed errors the codec returns.

## Revisit when

Never, realistically. If a decoder genuinely needs I/O, that is a signal the
work belongs in a caller, not that this decision was wrong.
