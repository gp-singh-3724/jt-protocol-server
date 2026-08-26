package device

import "github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"

// Profile carries the deviations a particular vendor's firmware exhibits.
//
// This is data, not an interface per vendor. Adding a vendor is a table entry
// plus a fixture, not a new type. Escalate to an interface only if a quirk ever
// needs a genuinely different algorithm rather than a different parameter.
//
// A quirk may only be added together with the capture that proves the device
// does it, and a test asserting the quirk applies to that profile and not to
// others. Without that discipline quirks decay into general decoder leniency,
// and a lenient decoder is precisely how silent corruption happens.
type Profile struct {
	// Name identifies the profile.
	Name string
	// Manufacturer is matched against the 0x0100 manufacturer field.
	Manufacturer string
	// Model narrows the match; empty matches any model from this manufacturer.
	Model string

	// ForceVersion pins the protocol revision for firmware whose version bit
	// cannot be trusted at all.
	ForceVersion jt808.Version
	// TrustLengthOverVersionBit accepts a frame whose version bit disagrees
	// with its length, decoding with whichever revision reconciles.
	TrustLengthOverVersionBit bool
	// Encoding overrides the text encoding for vendors that emit something
	// other than GBK.
	Encoding jt808.Encoding
	// CoordinatesAreGCJ02 marks a device as emitting offset-encrypted
	// coordinates, which must be converted to WGS-84 before use outside China.
	// Devices sold into India routinely ship with this enabled.
	CoordinatesAreGCJ02 bool
	// IgnoresRetransmitRequest records firmware that never honours 0x8003.
	// Nothing branches on it today; it exists so that an unexplained
	// reassembly timeout rate has a documented cause.
	IgnoresRetransmitRequest bool
}

// Options renders the profile as codec options.
func (p Profile) Options() jt808.Options {
	return jt808.Options{
		Version:                   p.ForceVersion,
		Encoding:                  p.Encoding,
		TrustLengthOverVersionBit: p.TrustLengthOverVersionBit,
	}
}

// DefaultProfiles returns the built-in profile table.
//
// Only the default is present until real hardware has been observed. Adding a
// vendor entry before a capture exists would be guessing, and a guessed quirk
// is worse than none: it makes a decoder lenient in a direction nobody has
// verified.
func DefaultProfiles() map[string]Profile {
	return map[string]Profile{
		"default": {
			Name:         "default",
			ForceVersion: jt808.VersionAuto,
			Encoding:     jt808.EncodingGBK,
		},
	}
}
