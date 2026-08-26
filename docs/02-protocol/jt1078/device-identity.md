# Device identity across JT808, JT1078 and the IMEI

⚠ **This is the sharpest known correctness hazard in the system.** Read before touching the 1078 parser or anything that routes a media stream to a device.

## The problem

The requirement documents mandate a **15-digit IMEI as the sole device identifier** across the ecosystem. The two protocols disagree about how many digits they can carry:

| Carrier | Field width | Digits | Holds a 15-digit IMEI? |
|---|---|---|---|
| JT/T 808-2019 header | BCD[10] | 20 | Yes, zero-padded |
| JT/T 808-2013 header | BCD[6] | 12 | **No** |
| JT/T 1078 media header | BCD[6] | 12 | **No** |

Fifteen digits do not fit in twelve. Every media stream therefore carries something *other than* the full IMEI, and we must map it back to a device.

## Why naive truncation is dangerous

An IMEI decomposes as:

```
  8 6 1 2 3 4   5 6 7 8 9 0 1 2 3
  └─── TAC ───┘ └── serial ──┘ └┘ check
  (8 digits: vendor + model)
```

Taking the **last 12 digits** discards the leading three digits of the **TAC** — the part that identifies vendor and model. Two devices from *different ODMs* can then collide onto one media identity.

This project uses three dashcam variants, plausibly from different ODMs. A collision means **video from vehicle A served to a viewer who asked for vehicle B**. In a safety product used for incident evidence, that is a correctness failure with legal exposure, not a cosmetic bug.

## What we do about it

**Distinct types, so the compiler prevents the mistake:**

```go
type DeviceID808 [10]byte // BCD, 20 digits
type SIM1078    [6]byte   // BCD, 12 digits
```

Never both `string`. The mix-up then becomes a compile error and needs no test.

**One canonicalisation point.** A single `Canonicalize()` maps IMEI, `DeviceID808` and `SIM1078` onto one `CanonicalDeviceID`. Everything downstream — Kafka keys, the session registry, ClickHouse — uses only the canonical form. Table tests cover: leading zeros, `F`-padding (vendors differ on left vs right), a 15-digit IMEI, 12-digit truncation, and non-digit BCD nibbles.

**Injectivity is verified, not assumed.** A test asserts the 12-digit projection is injective across the real provisioned IMEI list in `testdata/`. The same check runs at service startup and exports a `device_id_collisions` gauge. Onboarding a fourth ODM whose TAC collides fails a test rather than a customer.

## Open question for the vendor

⚠ **We do not yet know what the devices actually put in the 1078 SIM field.** Observed possibilities across implementations of this protocol:

1. The last 12 digits of the IMEI.
2. The JT808 terminal phone number (which may be unrelated to the IMEI).
3. The SIM's MSISDN.
4. A vendor-assigned serial with no relationship to either.

**Get a packet capture from each ODM and confirm before writing the parser.** If any vendor uses option 2 or 3, the mapping needs a provisioning-time lookup table rather than a derivation — a materially different design.

Until this is answered, treat `SIM1078 → CanonicalDeviceID` as a lookup through a registry populated at provisioning, not as an arithmetic truncation. The lookup is correct under all four possibilities; truncation is correct under only one.
