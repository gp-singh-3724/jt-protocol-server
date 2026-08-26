# Running the whole thing locally

```sh
make dev      # backing services in containers
make demo     # every component, plus 50 simulated vehicles
```

Then open <http://127.0.0.1:8081>.

## The split, and why

`make dev` runs the backing services in containers. `make run` runs the Go
components **natively** against them. The split is deliberate: a solo developer
edits Go far more often than infrastructure, and rebuilding a container image
on every change is a tax paid all day for a fidelity nobody needed.

`make images` runs everything in containers, for when the images themselves are
what is under test.

| Target | Does |
|---|---|
| `make dev` | Postgres, Redis, Kafka, ClickHouse, MinIO; waits for health |
| `make run` | every component locally, via `jt stack` |
| `make demo` | the same plus a simulated fleet (`FLEET=50`) |
| `make sim` | drive a fleet at an already-running gateway |
| `make e2e` | a fleet through the whole platform, with assertions |
| `make load` | a load scenario (`SCENARIO=smoke\|load\|soak\|ramp`) |
| `make dev-down` | stop the services, keep the data |
| `make dev-reset` | stop the services, delete every volume and `var/` |

## What `jt stack` does

It starts each component as a **child process**, in dependency order, each gated
on its own readiness check, with output prefixed by component and shutdown in
reverse order.

Child processes rather than goroutines in one process, because one process
would be a different program from the one that ships: components would share a
metrics registry and a flag namespace they do not share in production, a panic
in one would take the rest with it, and "the gateway is wedged" could not be
answered by looking at a process list.

| Component | Serves | Admin |
|---|---|---|
| worker | — | 9101 |
| gateway | 7611 (JT/T 808) | 9102 |
| media | 7800 (JT/T 1078), 8090 (WHEP) | 9103 |
| api | 8080 | 9104 |
| console | 8081 | 9105 |

Readiness is probed on the **admin** port, not the service port. Probing the
gateway's device listener would record a connection no device made, and a
counter that includes the health check is a counter you cannot reason from.

## Without a container runtime

Every backend is optional. An empty address means "run without it", and each
component says at startup what it is missing and what that costs:

```sh
jt stack -redis= -brokers= -only gateway,media,console
```

That is a working protocol bring-up — a device can connect, register,
authenticate and report, and the console will show it — on a machine with no
containers at all. What it cannot do is persist anything or route a command
from the API, and the startup warnings say exactly that.

## Ports worth knowing

ClickHouse takes 9000 for its native protocol, which is also MinIO's default,
so **MinIO is on 9010** here and its console on 9011. Kafka advertises two
listeners — `kafka:29092` for containers and `127.0.0.1:9092` for the host —
because the same broker is reached both ways and a single advertised listener
breaks whichever side it was not written for.

## Scratch state

`var/` holds generated provisioning, the wire log, snapshots and load reports.
It is git-ignored and `make dev-reset` deletes it.
