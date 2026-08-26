# System overview

Fleet telematics for dashcams speaking two Chinese national standards. Devices dial in over long-lived raw TCP and stay connected for days; the platform decodes what they send, stores it, and issues commands back.

Diagram conventions are in [`../README.md`](../README.md): rounded = a service we run, cylinder = a datastore, hexagon = external, dashed = asynchronous.

## Context

```mermaid
flowchart LR
    dashcam{{"Dashcams<br/>front · front+rear · front+cabin"}}
    operator{{"Fleet operator"}}
    carrier{{"SMS carrier"}}
    sys(["jt-protocol-server"])
    obj[("Object storage")]

    dashcam -->|"JT/T 808 control"| sys
    dashcam -->|"JT/T 1078 media"| sys
    dashcam -->|"file + evidence upload"| sys
    sys -.->|"SMS fallback"| carrier
    carrier -.-> dashcam
    sys --> obj
    operator -->|"live view, commands, evidence"| sys
```

The device dials the platform, never the reverse — which is what makes 100,000 units behind carrier-grade NAT workable at all, and also why every command must be routed to whichever process happens to hold that device's socket.

## Containers

```mermaid
flowchart TB
    subgraph edge["Inbound — free on the major clouds"]
        nlb(["TCP load balancer"])
        gw(["gateway ×N<br/>self-registered ids"])
        ftp(["ftp-ingest"])
        att(["attach-ingest"])
    end

    subgraph state["State"]
        reg[("session registry<br/>ephemeral leases")]
        bus[("event backbone<br/>keyed by device")]
        tsdb[("telemetry store")]
        rel[("relational store")]
        obj[("object storage")]
    end

    subgraph relocatable["Outbound — relocatable"]
        media(["media relay ×M<br/>transmux only"])
    end

    dashcam{{"Dashcam"}}
    viewer{{"Viewer"}}

    dashcam --> nlb --> gw
    dashcam --> ftp
    dashcam --> att
    dashcam -->|"told where by 0x9101"| media

    gw --> reg
    gw -.-> bus
    bus -.-> tsdb
    bus -.-> rel
    ftp --> obj
    att --> obj
    media --> viewer
```

Two boundaries in that picture carry most of the design weight.

**Inbound versus outbound.** Everything a device *sends* is free to receive on the major clouds; what costs money is fanning video back *out*. So file upload, evidence upload and snapshot ingest all sit inside the cloud boundary, and only the media relay is built to leave. See [`../03-capacity/egress-economics.md`](../03-capacity/egress-economics.md).

**Decoded events, not protocol bytes.** The gateway decodes and publishes domain events; nothing downstream ever parses JT/T 808 again. That is what lets storage be swapped and consumers be added without touching the ingest path.

## Inside a gateway

```mermaid
flowchart LR
    sock{{"socket"}}
    reader(["read loop<br/>owns framer + reassembler"])
    machine(["session machine<br/>pure: Step(Event) []Action"])
    exec(["action executor"])
    writer(["write loop<br/>ONLY writer"])

    sock --> reader
    reader -->|"events, bounded"| machine
    machine -->|"actions as values"| exec
    exec -->|"frames, bounded 32"| writer
    writer --> sock
    exec -.->|"drop-or-block policy"| bus[("backbone")]
    exec --> reg[("registry")]
```

Three goroutines with strict ownership. Exactly one of them ever writes to the socket — concurrent writes interleave frames and corrupt the stream in ways that look like device faults.

The machine in the middle is pure: events in, actions out as *values*, no sockets and no clock. That is what makes registration, authentication, heartbeat expiry, duplicate login and drain testable as a table in microseconds. Collapsing it — having the machine call the producer directly — would convert the entire suite to timing-dependent tests.

Every queue on that path is bounded, with a stated policy for what happens when it fills. See [`invariants.md`](invariants.md).

## Registration and authentication

```mermaid
sequenceDiagram
    participant D as Dashcam
    participant G as Gateway
    participant P as Provisioning
    participant R as Registry

    D->>G: 0x0100 register
    G->>P: look up manufacturer/model/id
    Note over G: the machine waits;<br/>the lookup runs off the session loop
    P-->>G: known, here is an auth code
    G->>D: 0x8100 + auth code
    D->>G: 0x0102 auth (+ IMEI)
    G->>P: verify credential and identity
    P-->>G: accepted, canonical id
    G->>R: register lease (90s)
    G->>D: 0x8001 ok
    D->>G: 0x0200 location
    G->>D: 0x8001 ok
```

A device absent from provisioning is refused and disconnected. JT/T 808 has no transport security and these terminals cannot do TLS, so this whitelist plus IMEI cross-checking is the primary control available. It is a mitigation, not a solution.

## Command dispatch

```mermaid
sequenceDiagram
    participant A as API
    participant Reg as Registry
    participant G as Gateway holding the socket
    participant D as Dashcam

    A->>Reg: which instance holds this device?
    Reg-->>A: gw-7f3a
    A->>G: deliver (locally, or routed)
    G->>G: allocate serial + epoch
    G->>D: 0x8xxx command
    G-->>A: sent (serial, epoch)
    D->>G: 0x0001 ack (serial)
    G->>A: complete — matched on (device, serial, epoch)
```

The epoch is load-bearing. Serials are 16-bit and a busy connection exhausts them in hours; without it a reply would resolve whichever command happened to share its serial 65,536 messages earlier.

## Live video

```mermaid
sequenceDiagram
    participant V as Viewer
    participant A as API
    participant M as Media relay
    participant G as Gateway
    participant D as Dashcam

    V->>A: watch vehicle X, camera 1
    A->>M: allocate + subscribe
    M-->>A: relay address
    A->>G: 0x9101 (address, channel, sub-stream)
    G->>D: 0x9101
    D->>M: opens a separate connection, pushes RTP
    M->>M: resolve 12-digit id via provisioning
    M->>M: reassemble fragments into frames
    M->>V: frames from the first keyframe
```

Three things about this flow are policy rather than mechanism, and each is enforced in code:

- **Sub-stream by default.** Roughly a quarter of main-stream bandwidth, and egress dominates the cost model.
- **H.264 only for live.** Browsers cannot decode H.265 over WebRTC and transcoding thousands of streams is not affordable. A device offering H.265 is refused, not silently transcoded.
- **The identifier is looked up, never derived.** The 1078 field holds twelve digits and an IMEI is fifteen. Guessing misroutes video between vehicles.

## Where the hard parts are

| Concern | Why it is hard | Where it lives |
|---|---|---|
| Silent codec corruption | A 2013-shaped header with the 2019 bit set decodes into a plausible-looking wrong position | `pkg/jt808/header.go` |
| Device identity | Three carriers, three widths, one of them too narrow for an IMEI | `pkg/jtid`, [`../02-protocol/jt1078/device-identity.md`](../02-protocol/jt1078/device-identity.md) |
| Command correlation | 16-bit serials that wrap | `internal/command` |
| Memory under hostile input | Every length field is attacker-controlled across 100k connections | reassembler, framer, relay — all bounded |
| Egress cost | The single largest line item, by an order of magnitude | [`../03-capacity/egress-economics.md`](../03-capacity/egress-economics.md) |
| Reconnect storms | Losing one instance sends its whole share of the fleet back at once | accept limiter, jittered drain |
