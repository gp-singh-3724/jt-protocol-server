# Documentation index

Start here. This index is organised by **task**, not by topic — find what you are doing and follow its reading path.

## Reading paths

| I am… | Read, in order |
|---|---|
| **New to the project** | [`00-orientation/roadmap.md`](00-orientation/roadmap.md) → [`01-architecture/invariants.md`](01-architecture/invariants.md) → [`02-protocol/jt808/GENERATED-message-index.md`](02-protocol/jt808/GENERATED-message-index.md) |
| **Wondering what is actually built** | [`00-orientation/roadmap.md`](00-orientation/roadmap.md) |
| **Adding a JT808 message** | [`../pkg/jt808/CLAUDE.md`](../pkg/jt808/CLAUDE.md) → [`02-protocol/jt808/`](02-protocol/jt808/) → [`05-development/testing-strategy.md`](05-development/testing-strategy.md) |
| **Debugging a misbehaving device** | [`02-protocol/vendor-quirks.md`](02-protocol/vendor-quirks.md) → [`02-protocol/translation-notes.md`](02-protocol/translation-notes.md) → [`02-protocol/captured-frames/`](02-protocol/captured-frames/) |
| **Working on the gateway** | [`01-architecture/components/tcp-gateway.md`](01-architecture/components/tcp-gateway.md) → [`01-architecture/invariants.md`](01-architecture/invariants.md) → [`../internal/gateway/CLAUDE.md`](../internal/gateway/CLAUDE.md) |
| **Setting up geofences** | [`02-protocol/jt808/geofencing.md`](02-protocol/jt808/geofencing.md) |
| **Rolling out firmware** | [`04-operations/firmware-upgrade.md`](04-operations/firmware-upgrade.md) |
| **Touching video** | [`02-protocol/jt1078/device-identity.md`](02-protocol/jt1078/device-identity.md) → [`01-architecture/components/media-relay.md`](01-architecture/components/media-relay.md) → [`03-capacity/egress-economics.md`](03-capacity/egress-economics.md) |
| **Asking "will this scale / what will it cost"** | [`03-capacity/GENERATED-capacity.md`](03-capacity/GENERATED-capacity.md) → [`03-capacity/GENERATED-cost.md`](03-capacity/GENERATED-cost.md) → [`03-capacity/scaling-playbook.md`](03-capacity/scaling-playbook.md) |
| **Wondering why something is the way it is** | [`adr/`](adr/) — grep for the topic |
| **Running it locally** | [`05-development/local-stack.md`](05-development/local-stack.md) |
| **Load or soak testing** | [`05-development/load-testing.md`](05-development/load-testing.md) → [`03-capacity/scaling-playbook.md`](03-capacity/scaling-playbook.md) |
| **Adding devices** | [`04-operations/provisioning.md`](04-operations/provisioning.md) |
| **Deploying it** | [`04-operations/deploying.md`](04-operations/deploying.md) → [`04-operations/health-and-readiness.md`](04-operations/health-and-readiness.md) → [`04-operations/security.md`](04-operations/security.md) |
| **On call** | [`04-operations/runbooks/`](04-operations/runbooks/) → [`04-operations/health-and-readiness.md`](04-operations/health-and-readiness.md) |

## Rules for these documents

1. **~350 lines per file.** Split rather than grow.
2. **One canonical location per fact.** Cross-link; never copy. A duplicated fact is a fact that will disagree with itself within a quarter.
3. **Anything the code also consumes has a machine-readable source of truth.** `pkg/jt808/messages.yaml`, `02-protocol/quirks.yaml`, and `03-capacity/assumptions.yaml` are the truth; the markdown tables beside them are generated, and CI fails when they are stale.
4. **`GENERATED-*` files are never edited by hand.**

## Diagram conventions

Diagrams are Mermaid, fenced inline in the document that explains them — so an explanation and its picture cannot drift apart, and both diff as text. The C4 *model* is used as vocabulary (context → container → component); its tooling is not.

| Shape | Means |
|---|---|
| `([rounded])` | a service we run |
| `[(cylinder)]` | a datastore |
| `{{hexagon}}` | an external system |
| `-->` solid edge | synchronous call |
| `-.->` dashed edge | asynchronous, via Kafka |

Cap any one diagram at ~15 nodes. Past that, split it into a parent and children.
