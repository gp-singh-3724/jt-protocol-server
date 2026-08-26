# TCP gateway

Terminates JT/T 808 connections, decodes frames, executes what the session machine decides.

## Shape

```mermaid
flowchart LR
    sock{{"net.Conn"}}
    read(["read loop"])
    fsm(["session machine"])
    exec(["executor"])
    write(["write loop"])

    sock -->|"4 KB reads"| read
    read -->|"framer → decode → reassemble"| fsm
    fsm -->|"[]Action"| exec
    exec -->|"bounded, 32 frames"| write
    write --> sock
```

Three goroutines, strict ownership:

| Goroutine | Owns | Never does |
|---|---|---|
| read loop | framer, reassembler, read side | step the machine, write |
| session loop | the machine — the only stepper | block on a remote system |
| write loop | the write side | anything else |

**Exactly one goroutine writes to the socket, ever.** Concurrent writes interleave frames and corrupt the stream in ways that present as device faults. No lock makes it acceptable; the single-writer rule is the design.

## Why the machine is pure

`Step(Event) []Action` returns actions as *values* — `Send`, `Publish`, `Register`, `SetTimer`, `Close`. It holds no socket and no clock.

That is what makes registration, authentication, heartbeat expiry, duplicate login, drain and malformed-frame policy testable as a table, in microseconds, with no goroutines and no sleeps. Having the machine call the Kafka producer directly would look simpler and would convert the entire suite into timing-dependent tests.

## Bounds

At 12,500 connections per instance, every per-connection number is a fleet-level number.

| Structure | Bound | On full |
|---|---|---|
| read buffer | 4 KB | — a 64 KB buffer would be 800 MB per instance |
| write queue | 32 frames | command fails fast; best-effort push dropped and counted |
| event queue | 16 events | reader blocks, which is correct backpressure |
| frame buffer | `MaxFrameSize` | discard, resync at the next delimiter |
| reassembly | per-message, per-session, **and global** | typed error, counted |

The global reassembly budget is the one that matters. Per-session limits multiplied by 100,000 sessions still reach hundreds of gigabytes.

## Provisioning runs off the session loop

A registration or authentication lookup is I/O. The machine emits `ResolveRegistration`, the executor runs the lookup in a goroutine, and the answer returns as an event. Blocking would stall every other event for that connection behind a database round trip.

A lookup *failure* closes the connection rather than rejecting the device. Refusing outright would turn a database blip into a fleet-wide outage as every device reconnected and was told it does not exist.

## Shutdown

Order matters and is not expressible as deferred calls:

1. Deregister from the load balancer.
2. Stop accepting; keep existing connections.
3. Grace window for in-flight commands.
4. Close in **jittered waves** — 12,500 sockets closing together is a self-inflicted thundering herd.
5. Remove registry entries **actively**; leaving them to expire misroutes commands for the length of the TTL.
6. Flush the publisher. This must complete or every deploy loses in-flight events.

## Self-registered identity

Each instance generates its own identifier at boot and the registry maps devices to it. No orchestrator assigns anything, so the same binary runs unchanged on ECS, Kubernetes, or a bare VM — which is what keeps the deployment decision reversible.
