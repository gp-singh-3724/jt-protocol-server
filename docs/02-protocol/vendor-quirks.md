# Vendor quirks

Firmware deviations from the specification, and what the codec does about each.

**This registry is empty, and that is a statement rather than an omission.** No device has been observed yet. Adding a speculative entry would make the decoder lenient in a direction nobody has verified, and a lenient decoder is precisely how silent corruption reaches the database.

## The rule for adding one

A quirk may only be added together with:

1. **The capture that proves it.** A real frame from a real device, promoted into `pkg/jt808/testdata/capture/` with its provenance: model, firmware version, capture date, and who confirmed the decode against the physical unit.
2. **A test asserting the quirk applies to that profile and no other.** Without this, quirks accumulate into general leniency.

The profile table lives in `internal/device/profile.go` and is data, not code — adding a vendor is a table entry, not a new type.

## What to expect

Documented here in advance so that an unexplained symptom has somewhere to be recognised. None of these have been observed on this fleet.

| Symptom | Likely cause | Handling |
|---|---|---|
| `VersionMismatchError` from one model | 2019 version bit set on a 2013-shaped header | `Options.TrustLengthOverVersionBit`, per profile |
| Mojibake in plate or model strings | GB2312 rather than GBK, or UTF-8 | `Options.Encoding` |
| Positions consistently offset by a few hundred metres in China-adjacent regions | GCJ-02 coordinates | `Profile.CoordinatesAreGCJ02`; convert to WGS-84 on ingest |
| Timestamps eight hours out | Device clock left in Beijing time | Already handled: device time is data, server time is truth |
| Reassembly timeouts on one model | Terminal ignores `0x8003` retransmission requests | `Profile.IgnoresRetransmitRequest`; only the TTL reclaims |
| Attachment filenames with trailing garbage | `0xFF` padding in the fixed-width field | Already handled byte-wise in `pkg/jtsatl` |
| `ErrInvalidBCD` on a device identifier | ASCII digits where BCD was specified | Needs a profile flag; none written, no capture |

## How to find them

The nightly conformance job replays the previous day's wire log through the decoder in strict mode and reports anomalies grouped by vendor and firmware. When a fleet takes an over-the-air update, that report spikes within a day — which is how a quirk gets noticed before a customer notices it.

That job does not exist yet. The wire log it would read does: `jt gateway -wire-log`.
