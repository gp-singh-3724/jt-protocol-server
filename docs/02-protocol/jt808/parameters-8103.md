# Terminal parameters (`0x8103` / `0x8104` / `0x0104`)

`0x8103` sets terminal parameters, `0x8104` queries them, `0x0104` is the
terminal's answer. All three carry the same list encoding.

## Encoding

```
off  len  field
  0    1  parameter count
  1    n  repeated: id (4 bytes, big-endian)
           length (1 byte)
           value (length bytes)
```

The **width of a value is determined by its identifier**, not by the wire. That
is why [`Param.Value`](../../../pkg/jt808/body_8103_set_params.go) stays as
bytes: the identifier space is open, vendors extend it above `0xF000`, and a
parameter this platform has never seen must round-trip intact rather than be
rejected or truncated. Interpret with `Uint32()` or `Text()` at the point of
use, where the identifier is known.

Text values are **GBK**, like every other string in this protocol.

## The identifiers that matter here

Named in [`body_8103_set_params.go`](../../../pkg/jt808/body_8103_set_params.go).
The standard's full table is long; these are the ones the platform sets or
reads.

| ID | Name | Type | Notes |
|---|---|---|---|
| `0x0001` | heartbeat interval | uint32, seconds | Interacts with `0x0002`; see below |
| `0x0002` | TCP response timeout | uint32, seconds | |
| `0x0003` | TCP retry count | uint32 | |
| `0x0010` | main server APN | GBK text | |
| `0x0013` | main server address | GBK text | Host or IP; **the SMS recovery path sets this too** |
| `0x0017` | backup server address | GBK text | |
| `0x0018` | TCP port | uint32 | |
| `0x0020` | reporting strategy | uint32 | 0 timed, 1 by distance, 2 both |
| `0x0021` | reporting scheme | uint32 | 0 by driving state, 1 by ACC state |
| `0x0027` | sleep reporting interval | uint32, seconds | |
| `0x0029` | default reporting interval | uint32, seconds | The one that sets telemetry volume — see [capacity](../../03-capacity/GENERATED-capacity.md) |
| `0x0055` | speed limit | uint32, km/h | |
| `0x0056` | overspeed duration | uint32, seconds | |
| `0x0075` | A/V channel configuration | bytes | JT/T 1078 addition |
| `0x0076` | A/V format configuration | bytes | JT/T 1078 addition |
| `0x0077` | A/V alarm configuration | bytes | JT/T 1078 addition |

## Traps

**Heartbeat and timeout are coupled.** A heartbeat interval longer than the
platform's idle timeout drops the session on a device that is behaving
perfectly. Setting `0x0001` without checking the gateway's idle timeout is a
way to disconnect a fleet.

**`0x0029` multiplies by the fleet size.** It is the single parameter with the
largest effect on telemetry volume, storage cost and Kafka throughput. Changing
it from 30s to 10s triples all three. Model it before rolling it out.

**Setting the server address is irreversible from the platform's side.** Once
`0x0013` points a device elsewhere, no further `0x8103` can reach it — the
device is talking to the new address. Recovery is the SMS path (`jt smsgw
-command change-server-ip`), which is why that path exists and why it is worth
keeping working even though it is out of band.

**Vendors extend above `0xF000` and disagree with each other.** Unknown
identifiers are preserved, never rejected. When a vendor's meaning is
established, record it in [`vendor-quirks.md`](../vendor-quirks.md) with the
capture that proves it — not here, because this file is the standard's table.

**A terminal may silently ignore a parameter it does not implement.** `0x8103`
is acknowledged with a general response that says the message was received, not
that the parameter took effect. Read it back with `0x8104` if it matters.
