# Translation notes

Where the English rendering of these standards is ambiguous, and which reading this implementation took.

The requirement documents specify the "English version" of JT/T 1078. That is a translation of a Chinese national standard, not a separate protocol — but translations lose things, and where a clause admits two readings the choice made here is recorded so a future reader can see it was a choice.

**Nothing below has been settled by a capture.** Each entry is a reading, not a finding.

---

## JT/T 808 — body-properties bit 14

**Ambiguity.** The standard describes bit 14 as a version identifier but does not say what a receiver should do when it disagrees with the frame's actual shape.

**Reading taken.** The declared revision is cross-checked against the only independent evidence available: whether header plus declared body length accounts for the payload. A frame that fails that check is rejected with `VersionMismatchError` rather than decoded.

**Why.** The alternative is a message that decodes cleanly with every field after the identifier shifted five bytes, producing coordinates that look entirely real. Accepting a version bit on faith is how that reaches a database. Overriding requires an explicit per-profile flag.

---

## JT/T 808 — coordinate sign

**Ambiguity.** Coordinates are unsigned; the hemisphere lives in status bits 2 and 3. Several English renderings describe the coordinate as "latitude" without saying the sign is elsewhere.

**Reading taken.** `LatRaw`/`LonRaw` hold the wire value unsigned; `Latitude()` and `Longitude()` apply the sign from the status bitfield. There is no way to read a signed coordinate without going through those methods.

---

## JT/T 808 — BCD timestamps and time zone

**Ambiguity.** `BCD[6]` timestamps are `YYMMDDhhmmss`, specified in UTC+8. Whether a device sold outside China should use local time or Beijing time is not addressed.

**Reading taken.** The wire value is interpreted as UTC+8 and normalised to UTC. Device time is stored as `occurred_at` and never used for ordering; server receive time is `ingested_at` and is authoritative.

**Why.** Devices commonly leave their clock in Beijing time regardless of SIM region, so neither reading is reliably right. Making server time authoritative removes the question from the ordering path entirely.

---

## JT/T 1078 — media header length

**Ambiguity.** The header is described field by field with the interval fields marked as applying to video. Some renderings present a single 30-byte table with a footnote.

**Reading taken.** Three lengths: 30 bytes for video, 26 for audio, 18 for transparent data. Audio omits the two interval fields; transparent data omits the timestamp as well.

**Why.** Reading an audio packet with the video length consumes four payload bytes as intervals, on every audio packet. There is a regression test for exactly this.

---

## JT/T 1078 — device identifier width

**Ambiguity.** The media header carries the device as `BCD[6]`, twelve digits. JT/T 808-2019 uses twenty. Neither standard says how they relate, and the requirement documents mandate a fifteen-digit IMEI as the sole identifier.

**Reading taken.** They are treated as different identifiers, not narrower ones. A media identifier resolves to a device through a provisioning lookup.

**Why.** No derivation is correct under every vendor behaviour observed in the wild, and truncation collides across manufacturers. See [`jt1078/device-identity.md`](jt1078/device-identity.md). ⚠ **This is the highest-priority open question for the vendor.**

---

## T/JSATL12 — attachment filename padding

**Ambiguity.** The fixed 50-byte filename field's padding is unspecified.

**Reading taken.** NUL, space and `0xFF` are all trimmed, byte-wise.

**Why.** All three appear in implementations, and `0xFF` is not valid UTF-8 — a rune-based trim would silently leave it embedded in every filename.

---

## T/JSATL12 — upload completion

**Ambiguity.** `0x1212` announces a completed file, but nothing says a terminal must send it.

**Reading taken.** Completion is inferred from byte coverage against the announced size; `0x1212` is accepted but not required.

**Why.** A device that loses signal mid-upload sends nothing at all. Waiting for a message that may never arrive would leak the partial file until its TTL.
