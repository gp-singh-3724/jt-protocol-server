# Provisioning

A terminal that is not provisioned is refused at registration. That is the
platform's only real device-level defence — JT/T 808's own authentication is an
auth code in clear text over a transport with no TLS — so what fills this table
decides which vehicles exist.

## Two sources, and which to use

| Source | Flag | Use it for |
|---|---|---|
| **Postgres** | `jt gateway -postgres <dsn>` | Any deployment |
| **JSON file** | `jt gateway -devices <path>` | A bench bring-up against one device |

Postgres takes precedence when both are given.

**Use the database in anything real.** It is where every other part of the
platform adds a device — the API, the worker, an operator with `psql` — and a
gateway reading a file cannot see any of them. It would refuse every vehicle
added since it started, and picking them up would mean restarting it, which
drops every live session on that instance.

The file exists because standing up Postgres to admit a single terminal on a
bench is not worth it.

## Adding a device

```sql
INSERT INTO devices (imei, tenant_id, wire_id, variant, sim_1078)
VALUES ('861234567890123', 'default', '861234567890123', 'front-cabin', NULL);
```

| Column | Means |
|---|---|
| `imei` | The canonical identity. Everything else keys on it |
| `wire_id` | What the terminal actually puts in the JT/T 808 header, which is not always the IMEI |
| `tenant_id` | Defaults to `default`, seeded by the migration |
| `variant` | `front`, `front-rear` or `front-cabin` |
| `sim_1078` | The twelve-digit media identifier — **leave it null until the vendor confirms what the terminal sends** |

Until `sim_1078` is recorded the relay cannot resolve the device and every video
stream is refused, which the console shows as "no 1078 id — live view
unavailable" rather than letting somebody press a button that can only fail. See
[device identity](../02-protocol/jt1078/device-identity.md) for why this is
recorded rather than derived.

## Tenants

The migration seeds a `default` tenant, so a fresh database accepts devices
immediately. Devices carry a foreign key to tenants, and without that seed no
device could be inserted at all.

Snapshot ingest is **off** per tenant until asked for
(`snapshot_images_per_hour` defaults to 0), because every uploaded image costs
money and a feature that bills by accident is worse than one that is missing.

## What the terminal sees

Registration returns an auth code, which the terminal presents on `0x0102` for
the rest of its life. Rotating it (`SetAuthCode`) invalidates the terminal's
stored copy — it will re-register on its next connection, which is the intended
recovery path and also a way to disconnect a device you no longer trust.

Setting `disabled` refuses the device at its next registration without deleting
its history.
