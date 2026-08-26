# Geofencing: areas and routes

`0x0200`'s alarm bitfield reports entering an area, leaving one, and deviating
from a route. Those bits mean nothing until the platform has defined an area or
a route, which is what these messages do.

| Message | Does |
|---|---|
| `0x8600` / `0x8601` | set / delete circular areas |
| `0x8602` / `0x8603` | set / delete rectangular areas |
| `0x8604` / `0x8605` | set / delete polygon areas |
| `0x8606` / `0x8607` | set / delete routes |
| `0x8608` → `0x0608` | read back what the terminal holds |

## The trap that costs you a geofence

**Coordinates are unsigned; the sign lives in the attribute bits.** This is the
same hazard as the position status bitfield and it fails the same way — silently.

| Bit | Means |
|---|---|
| 6 | latitude is south |
| 7 | longitude is west |

A geofence set for Sydney without bit 6 lands in the North Pacific. Nothing
errors: the coordinates are valid, the area is created, and the terminal simply
never enters it. The API derives these bits from the sign of the coordinates
given to it, which is why `set-geofence` takes signed degrees and not raw values.

India is entirely north and east, so on this fleet both bits stay clear — which
means the mistake will not be caught by testing here and will appear the first
time the platform is used somewhere else.

## Attribute bits

| Bit | Meaning |
|---|---|
| 0 | the area is only active in a time window |
| 1 | the area carries a speed limit |
| 2, 3 | alarm the driver / the platform on entry |
| 4, 5 | alarm the driver / the platform on exit |
| 6, 7 | southern latitude / western longitude |
| 8 | forbid opening the door inside the area |
| 14 | stop communicating inside the area |
| 15 | collect detailed GNSS inside the area |

Bits 0 and 1 change the wire format: each adds fields to every area in the
message. A decoder that ignores them reads the next area's identifier out of the
middle of this one's speed limit.

## What differs between 2013 and 2019

2019 adds two things to every area: a night-time speed limit (present only when
the speed-limit bit is set) and an area name.

This codec decodes both **defensively** — it takes them only when bytes remain
rather than requiring them. That is a deliberate deviation from a strict reading
of the standard. Vendors implement the 2019 trailer inconsistently, and the
alternative is refusing a batch of geofences that would otherwise work. The
consequence to be aware of: a terminal that omits the trailer produces an area
with an empty name and no night limit rather than a decode error, so the absence
is not distinguishable from a name that was never set.

## Polygons are shaped differently

`0x8604` carries exactly one area and has no policy byte or area count, unlike
its circular and rectangular neighbours. Its vertex list sits between the speed
trailer and the name trailer, so the name is not at a fixed offset from the
start.

Setting a polygon always replaces the one with that identifier.

## Reading back what a terminal holds

`0x8608` asks, `0x0608` answers. The answer's payload is "the same as in the
corresponding setting message", which is almost true: it omits the policy byte
and the count that a set message carries.

[`QueryAreaOrRouteResp`](../../../pkg/jt808/body_8608_query_area.go) therefore
keeps its payload as bytes and decodes it through the real set-message decoders
via `Areas()`, rather than growing three near-copies of decoders that already
exist. There is one implementation of each item format, and the readback cannot
disagree with the message that created the data.

A platform that sets geofences and never reads them back is trusting that every
set succeeded on every device, which across a fleet is never true.

## Routes

A route is a chain of inflection points. Two consecutive points define a
section, so a route needs at least two points to mean anything.

Rules are **per section**, not per route: travel-time thresholds and speed
limits belong to the leg, because a route through a town and out onto a highway
has different limits on different parts of it. A route has no speed-limit bit of
its own for that reason.

Both travel-time thresholds raise an alarm. Too slow suggests a diversion; too
fast suggests the route was not actually driven.

## Deleting

An empty identifier list means "delete every one of this shape". The platform
has no copy of what it removed unless it kept one, so the codec marks that case
destructive and the API requires confirmation for it.
