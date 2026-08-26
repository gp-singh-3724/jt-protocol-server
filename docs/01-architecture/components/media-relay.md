# Media relay

Receives JT/T 1078 streams and fans assembled frames out to viewers.

## Why it is a separate component

It scales on a different axis from everything else. The gateway is bounded by concurrent connections; the relay is bounded by bandwidth — and bandwidth is the dominant cost in the system by an order of magnitude. See [`../../03-capacity/egress-economics.md`](../../03-capacity/egress-economics.md).

That is also why it shares no database with the control plane, holds no state outliving a stream, and is addressed only by the IP handed to a terminal in `0x9101`. Relocating it is a configuration change.

## Flow

```mermaid
flowchart LR
    dev{{"Dashcam"}}
    reader(["packet reader<br/>resync on marker"])
    admit(["admission<br/>identity + codec"])
    asm(["frame assembler"])
    fan(["fan-out"])
    v1{{"Viewer"}}

    dev -->|"RTP-ish packets"| reader
    reader --> admit
    admit --> asm
    asm -->|"whole frames"| fan
    fan --> v1
```

## Admission

A stream is admitted only after two checks, and both refuse rather than guess.

**Identity.** The twelve-digit media identifier resolves through the provisioning registry. It is *not* derived from an IMEI — that cannot be done correctly, and guessing misroutes video between vehicles. An unprovisioned identifier is refused.

**Codec.** H.265 is refused for live. Browsers cannot decode it over WebRTC and this relay does not transcode, so accepting it would mean delivering something that renders as a black rectangle. The refusal is policy, not incapacity: `RequireBrowserPlayable=false` accepts it, which recorded footage needs.

## Transmux, never transcode

Frames are repackaged, never re-encoded. Capacity is therefore bounded by network interface rather than CPU, which is what makes a node's throughput predictable and its cost linear.

## Slow viewers are dropped, not buffered

Each subscriber has a bounded queue. A viewer that stops draining loses frames and is counted; it never slows the stream.

This is live video. Buffering grows the delay without ever recovering, and one stalled viewer must not degrade the stream for everyone else. A test pushes thirty frames at a viewer with a two-frame queue and asserts the stream kept flowing.

## Resynchronisation

Unlike JT/T 808 there are no delimiters — the only recovery from a desynchronised stream is to scan for the next frame marker. The reader does that, counts what it discarded, and bounds how much it will hold while waiting for a packet that never completes.

## Not built yet

Nothing converts assembled frames into something a browser can play. That is where Pion and a WHEP endpoint go. The relay currently delivers frames to in-process subscribers, which is enough to test everything below that layer.
