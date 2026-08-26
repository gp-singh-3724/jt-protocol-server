# 0013. H.264 only for live streaming

- Status: accepted
- Date: 2026-08-26
- Confidence: high
- Tags: media

## Context

The device specifications permit both H.264 and H.265. H.265 roughly halves
bitrate, which is attractive given that egress dominates our cost model
(`docs/03-capacity/GENERATED-cost.md`).

But browsers do not universally decode H.265 over WebRTC. Serving H.265 live
would require transcoding, and at the year1 scenario's 5,000 concurrent streams
that is hundreds of GPUs — an order of magnitude more expensive than the egress
it would save, and it would turn the relay from a NIC-bound transmux into a
compute-bound service.

## Decision

Live streams are H.264. The relay transmuxes and never transcodes.

H.265 remains permitted and encouraged for on-device SD recording, where it
saves storage and never reaches a browser without an offline conversion step.

Devices are set to H.264 at provisioning via `0x8103` or the SMS compression
command. A device negotiating H.265 for a live session raises an alarm rather
than being silently transcoded.

## Options considered

- **H.264 only for live (chosen)** — keeps the relay a pure repackager.
- **Transcode H.265 → H.264 at the relay** — infeasible at this concurrency.
- **H.265 end-to-end, browser support permitting** — Safari has it; Chrome's is
  hardware-dependent and inconsistent. Not something to bet the product on.

## Consequences

**Good:** relay capacity is bounded by bandwidth, not CPU; no GPU fleet; live
view works in every browser.
**Bad:** live streams use roughly twice the bitrate H.265 would. Mitigated by
ADR-0014 (sub-stream default), which saves 4x and dominates this.
**Neutral:** a device procurement constraint — confirm H.264 live capability
before approving any new ODM.

## Revisit when

H.265 in WebRTC is broadly usable across Chrome, Safari and Edge on the hardware
our operators actually use. Recheck yearly.
