# Security model

What this platform authenticates, what it does not, and where the gap is
deliberate.

## The short version

| Surface | Authenticates | How |
|---|---|---|
| Gateway (`:7611`) | Yes | JT/T 808 registration and auth code, against provisioning |
| Media relay (`:7800`) | Yes | JT/T 1078 identity, against the same provisioning |
| API (`:8080`) | **No** | Trusts an upstream proxy's asserted identity header |
| Console (`:8081`) | **No** | Same |
| Admin (`:9090`) | **No** | Must not be reachable outside the private network |

The API and the console have no authentication of their own, on purpose, and
both say so at startup. Building a second identity system — users, sessions,
password resets, MFA, recovery — is weeks of work whose failure modes are worse
than the thing it replaces. An identity-aware proxy in front is a
configuration, and it is a configuration whose failure mode is "nobody can log
in" rather than "everybody can".

**This is only safe if the proxy is actually there.** Exposing the API or the
console directly puts fleet control on the open internet. Nothing in the code
can detect that mistake; the warning at startup is the whole of the defence.

## Asserted identity

The API reads the caller's identity from a header the proxy sets:

| Header | Set by |
|---|---|
| `Cf-Access-Authenticated-User-Email` | Cloudflare Access |
| `X-Forwarded-User` | oauth2-proxy, most ingress controllers |
| `Tailscale-User-Login` | Tailscale serve |

The console forwards these unchanged when it proxies, so the audit trail records
the person who issued a command rather than recording the console.

A header is only as trustworthy as the thing that cannot bypass it. The proxy
must strip these headers from inbound requests before setting them — otherwise
any client can name itself. Check this explicitly when configuring the proxy;
it is the single failure that turns the model from "delegated" into "absent".

## Device identity

A terminal is trusted because it registered and was issued an auth code, which
it presents on `0x0102`. That is what the standard offers and it is weak: the
code travels in clear text, the transport has no TLS, and a device identifier is
guessable. Treat any device-asserted claim as a hint rather than a fact.

The platform's defences against a hostile device are therefore about blast
radius, not authentication:

- Unprovisioned identities are refused at registration. See
  [provisioning](provisioning.md) for what fills that table and why the
  database, not a file, should be the source in a deployment.
- Every handler runs under panic recovery (invariant 8), so one malformed frame cannot take
  down the 12,500 sessions sharing its process.
- Every queue is bounded, so a device that floods sheds rather than exhausts.
- Sub-package reassembly has a per-device and a global byte budget, so a device
  sending packet 1 of 100 and stopping cannot consume the process.

## Personal data

India's DPDP Act treats vehicle location tied to an identifiable person as
personal data, and a dashcam fleet produces it continuously.

- **Never log IMEI, phone number or GPS coordinates at info level.** Invariant
  14, enforced by review rather than by a linter.
- **No metric label may contain a device identifier, IMEI, IP or session id.**
  Invariant 13. Per-device truth belongs in ClickHouse, which is access
  controlled; a metrics store is usually not.
- Hex dumps are debug-only and rate-limited. The wire log samples and is
  written to a path an operator chooses deliberately.
- `pprof` is off unless asked for. A heap profile is a copy of memory contents,
  which here means positions and identifiers.

## Ports that must not be public

`:9090` (admin) exposes readiness, counters and — if enabled — profiling. It has
no authentication and is not intended to have any. Bind it to a private
interface or a private subnet. The same applies to Redis, Kafka, ClickHouse and
Postgres, none of which are exposed with credentials worth the name in the
local compose file.
