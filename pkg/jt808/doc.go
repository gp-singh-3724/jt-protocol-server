// Package jt808 implements the JT/T 808-2019 wire protocol used between
// vehicle terminals and the platform, with fallback support for the 2013
// revision that older firmware still speaks.
//
// # Purity
//
// This package performs no I/O, takes no context, logs nothing, and imports
// nothing from the rest of the module. Every exported function is total: it
// maps bytes to values and errors, and nothing else. This is what makes the
// package exhaustively fuzzable, and it is enforced by depguard rather than by
// convention — see invariant 1 in CLAUDE.md.
//
// # Buffer ownership
//
// Decoders never retain the input slice. Any field that outlives the call is
// copied. Encoders append to a caller-owned buffer and never retain it. Callers
// may reuse or overwrite input and output buffers freely once a call returns.
//
// # Byte order and encodings
//
// All multi-byte integers are big-endian. Phone numbers and timestamps are BCD.
// Text is GBK (some vendors emit GB2312); conversion happens at this boundary
// so that everything above the codec is UTF-8. Coordinates are degrees scaled
// by 1e6 and carried unsigned — the hemisphere lives in the status bitfield,
// not in the coordinate.
//
// # Framing
//
// The wire format is
//
//	7E <escaped(header || body || checksum)> 7E
//
// Escaping replaces 7E with 7D 02 and 7D with 7D 01, applied to everything
// between the delimiters. The checksum is an XOR over the *unescaped* header
// and body, and is itself escaped on the way out. Performing these two steps in
// the wrong order is the most common defect in implementations of this
// protocol, so the two concerns are deliberately split here: [Framer] does
// delimiting only, and [DecodeFrame] does unescaping and checksum verification.
//
// See docs/02-protocol/jt808/ for the transcribed byte layouts.
package jt808
