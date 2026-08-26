// Package jtsatl implements the T/JSATL12 active-safety extension — the
// "苏标" (Su-biao) profile that carries ADAS and driver-monitoring alarms and
// the file attachments that evidence them.
//
// # This package is built to specification and has not met hardware
//
// Every layout here is transcribed from the standard. None of it has been
// validated against a device, because the requirement documents mandate
// driver-monitoring alerts without naming the protocol that carries them.
// T/JSATL12 is the overwhelmingly likely answer — it is what Chinese ODMs ship
// for ADAS and DSM — but "likely" is not "confirmed".
//
// Two things must happen before this reaches a fleet:
//
//  1. Obtain a packet capture from each ODM and promote it into
//     pkg/jt808/testdata/capture/. The fixtures here are generated specimens
//     and can only pin current behaviour, not validate it.
//  2. Confirm the attachment server's framing. Several implementations differ
//     in whether the file-transfer packet repeats the JT/T 1078 frame marker
//     and in how they pad the fixed-width filename field.
//
// Until then, treat a decode failure from this package as a question about the
// specification rather than a bug in the device.
//
// # Structure
//
// The extension has two halves, mirroring JT/T 1078:
//
//   - Alarms travel as TLV extensions inside an ordinary 0x0200 location
//     report, tags 0x64 (ADAS), 0x65 (DSM), 0x66 (tyre pressure) and 0x67
//     (blind spot). Decoding one is [DecodeADAS] or [DecodeDSM].
//   - Attachments travel on a separate connection to a separate server, set up
//     by 0x9208 and described by 0x1210, 0x1211 and 0x1212.
//
// The link between the two is the sixteen-byte [AlarmIdentifier], which the
// alarm carries and every attachment repeats. Without it an uploaded image
// cannot be attached to the event it evidences.
//
// # Purity
//
// Like the other pkg/ codecs this package performs no I/O and retains no input
// slice. See invariant 1.
package jtsatl
