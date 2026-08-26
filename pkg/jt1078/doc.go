// Package jt1078 implements the JT/T 1078-2016 audio/video transport.
//
// # Two halves
//
// JT/T 1078 splits into signalling and media, and conflating them causes most
// of the confusion around this protocol. The signalling messages — 0x9101 to
// start a stream, 0x9102 to control it, 0x9201 for playback — are ordinary
// JT/T 808 messages and live in package jt808. This package implements only the
// other half: the media stream, which arrives on a separate TCP connection in
// its own framing and is not JT/T 808 at all.
//
// # The variable-length header
//
// The media header is not a fixed size, which is the single most common source
// of misparsing:
//
//	video       30 bytes  timestamp + both interval fields
//	audio       26 bytes  timestamp, no interval fields
//	transparent 18 bytes  neither
//
// Audio frames omit the two interval fields that video frames carry, and
// transparent frames also omit the timestamp. Code that assumes 30 bytes will
// read four bytes of payload as intervals on every audio packet.
//
// # Purity
//
// Like the other pkg/ codecs this package performs no I/O and retains no input
// slice. See invariant 1.
//
// # Device identity
//
// The header identifies the terminal with BCD[6] — twelve digits — while
// JT/T 808-2019 uses twenty and an IMEI is fifteen. These are different
// identifiers, not narrower ones, and resolving between them is a provisioning
// lookup rather than arithmetic. See docs/02-protocol/jt1078/device-identity.md.
package jt1078
