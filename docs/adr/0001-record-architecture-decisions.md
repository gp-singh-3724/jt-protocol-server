# 0001. Record architecture decisions

- Status: accepted
- Date: 2026-08-26
- Confidence: high
- Tags: process

## Context

This system is built by one engineer with heavy AI assistance. Six months from
now neither that engineer nor an assistant reading the repository will recall
why the session registry is ephemeral, or why the media relay avoids AWS-specific
dependencies. Without a record, settled decisions get relitigated — and an AI
assistant, having no memory of the reasoning, will confidently propose undoing them.

## Decision

We will record architecturally significant decisions as numbered ADRs in
`docs/adr/`, using the MADR-lite template in `0000-template.md`.

An ADR is warranted when a decision is **expensive to reverse** or
**non-obvious in retrospect**. "We use `slog`" is not an ADR. "Codecs never do
I/O" is, because someone will eventually try to add a database lookup inside a
decoder, and this is the artefact that says no.

## Options considered

- **MADR-lite (chosen)** — keeps Context/Decision/Options/Consequences, adds a
  "Revisit when" trigger, drops the optional sections that make full MADR too
  heavy for a solo author to sustain past ADR #6.
- **Nygard's original** — admirably thin, but omits rejected alternatives, which
  is exactly what prevents relitigating.
- **Full MADR 4.0** — too much ceremony; it would stop being written.
- **No ADRs** — the reasoning lives only in one person's head.

## Consequences

**Good:** decisions survive their author's memory; an AI assistant can recover
intent; quarterly review is a ten-minute grep of "Revisit when" lines.
**Bad:** a few minutes per decision.
**Neutral:** numbers are allocated sequentially and never reused. Superseded
ADRs stay in place with status updated and links both ways.

## Revisit when

A second engineer joins and the team wants a heavier process, or ADRs stop
being written for a quarter — which would mean the format is too costly.
