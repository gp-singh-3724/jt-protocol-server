# Over-the-air upgrade

Mandatory on every variant in the requirement documents, and the one command in
this platform that can permanently break a vehicle.

## The path

```
POST /api/v1/firmware?version=2.4.0&manufacturer=IKIO   (body: the image)
  → { "firmware_id": "<sha256>", ... }

POST /api/v1/devices/{imei}/commands
  { "type": "upgrade", "args": { "firmware_id": "<sha256>" }, "confirm": true }
```

The platform sends `0x8108`, sub-packaged. The terminal writes flash, reboots,
and reports `0x0108` when it is done — which may be minutes later and is
therefore treated as device state rather than as a command reply. The command
completes if it is still in flight; the published event records the outcome
either way.

Confirm the result by asking: `query-attributes` returns the firmware version
the terminal is actually running.

## Why the digest is the identity

An image is stored under the SHA-256 of its contents.

- Uploading the same image twice is the same object, so a retried upload cannot
  fill the bucket with copies.
- Two different images can never collide on a name. Vendors reuse version
  strings; a version is metadata, not identity.
- The digest is verified again before the bytes reach a device. A corrupted
  image bricks a truck, and the check costs nothing.

The manufacturer is required at upload because **a terminal refuses a package
whose manufacturer is not its own**. Uploading without one produces a command
that can only fail.

## What this costs on a fleet

The image travels to the device in sub-packages over 4G. Model this before a
rollout rather than after:

| Image | Per device at ~200 kbps effective | Across 10,000 devices, 50 at a time |
|---|---|---|
| 4 MB | ~3 minutes | ~10 hours |
| 16 MB | ~11 minutes | ~37 hours |

The 16 MB upload cap exists because of that table, not because of storage.

The upgrade also competes with live video and stored-media uploads on the same
uplink. `0x9207` pauses a file upload; there is no equivalent for an upgrade in
progress, so schedule rollouts against the hours when live view is least used.

## Rules for a rollout

1. **Never retry automatically.** A terminal part-way through writing flash and
   interrupted may not come back. The dispatcher treats `0x8108` as at-most-once
   and waits for `0x0108` rather than for a general response.
2. **Stage it.** Ten devices, then a hundred, then the fleet. A bad image found
   at ten is an inconvenience; found at ten thousand it is a recovery operation
   involving physical access.
3. **Check the reported version afterwards**, not the command result. A terminal
   can acknowledge an upgrade and fail to install it.
4. **Watch for devices that do not come back.** A device that was online, took
   an upgrade, and has not reconnected within a few minutes is the signal that
   matters. The fleet view's last-seen column is where that shows.

## Recovering a device that will not come back

If the device still connects, `set-server` and a re-upgrade are available.

If it does not, the only remaining path is out of band: `jt smsgw` renders the
SMS commands, and no carrier transport is configured — see
[the security model](security.md) for why that gap is deliberate rather than
forgotten. Beyond that it is physical access and a TF card, which every variant
supports as an upgrade path for exactly this reason.
