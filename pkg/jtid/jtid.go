// Package jtid holds the device identifiers shared across the JT/T protocol
// family and the single place they are reconciled.
//
// The protocols disagree about how many digits a device identifier has:
//
//	JT/T 808-2019 header   BCD[10]  20 digits
//	JT/T 808-2013 header   BCD[6]   12 digits
//	JT/T 1078 media header BCD[6]   12 digits
//
// An IMEI is 15 digits, which the 1078 field cannot hold. Truncating to the
// last 12 discards the leading TAC digits that identify vendor and model, so
// devices from different manufacturers can collide onto one media identity —
// which would serve one vehicle's video to a viewer who asked for another.
//
// The types here are deliberately distinct rather than all being strings, so
// that the compiler rejects the mix-up without needing a test. See
// docs/02-protocol/jt1078/device-identity.md.
package jtid

import (
	"errors"
	"fmt"
	"strings"
)

// Identifier errors.
var (
	// ErrNotDigits means an identifier contained something other than 0-9.
	ErrNotDigits = errors.New("jtid: identifier contains a non-digit")
	// ErrEmpty means an identifier was blank after trimming.
	ErrEmpty = errors.New("jtid: empty identifier")
)

// Digit widths for each carrier.
const (
	// WidthDeviceID808 is the digit count of a JT/T 808-2019 header identifier.
	WidthDeviceID808 = 20
	// WidthDeviceID808Legacy is the digit count of a 2013 header identifier.
	WidthDeviceID808Legacy = 12
	// WidthSIM1078 is the digit count of a JT/T 1078 media header identifier.
	WidthSIM1078 = 12
	// WidthIMEI is the digit count of an IMEI.
	WidthIMEI = 15
)

// DeviceID808 is the terminal identifier carried in a JT/T 808 header, held as
// its decimal digits with leading zero padding removed.
type DeviceID808 string

// SIM1078 is the 12-digit identifier carried in a JT/T 1078 media header.
//
// It is a *different* identifier from [DeviceID808], not a narrower one. What a
// terminal puts here is vendor-dependent — the truncated IMEI, the 808 terminal
// phone number, the SIM MSISDN, or a vendor serial — which is why mapping it to
// a device is a registry lookup rather than arithmetic.
type SIM1078 string

// IMEI is the 15-digit equipment identity the requirement documents designate
// as the sole device identifier.
type IMEI string

// CanonicalID is the one identifier everything above the codec uses: Kafka
// partition keys, the session registry, ClickHouse, and the API. Every carrier
// identifier is resolved to this exactly once, at the codec boundary.
type CanonicalID string

// String implements fmt.Stringer.
func (d DeviceID808) String() string { return string(d) }

// String implements fmt.Stringer.
func (s SIM1078) String() string { return string(s) }

// String implements fmt.Stringer.
func (i IMEI) String() string { return string(i) }

// String implements fmt.Stringer.
func (c CanonicalID) String() string { return string(c) }

// ParseDeviceID808 validates digits from an 808 header and strips the leading
// zeros used to pad the fixed-width field.
func ParseDeviceID808(digits string) (DeviceID808, error) {
	s, err := normalise(digits)
	if err != nil {
		return "", fmt.Errorf("device id %q: %w", digits, err)
	}
	return DeviceID808(s), nil
}

// ParseSIM1078 validates digits from a 1078 media header.
func ParseSIM1078(digits string) (SIM1078, error) {
	s, err := normalise(digits)
	if err != nil {
		return "", fmt.Errorf("sim1078 %q: %w", digits, err)
	}
	return SIM1078(s), nil
}

// ParseIMEI validates a 15-digit equipment identity. The check digit is not
// verified: fleets contain devices whose IMEI was mis-transcribed at
// provisioning, and rejecting them here would strand real hardware.
func ParseIMEI(digits string) (IMEI, error) {
	s, err := normalise(digits)
	if err != nil {
		return "", fmt.Errorf("imei %q: %w", digits, err)
	}
	if len(s) > WidthIMEI {
		return "", fmt.Errorf("imei %q: %d digits, want at most %d", digits, len(s), WidthIMEI)
	}
	return IMEI(s), nil
}

// normalise validates that s is all digits and removes leading zeros, keeping
// at least one digit.
func normalise(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ErrEmpty
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return "", ErrNotDigits
		}
	}
	trimmed := strings.TrimLeft(s, "0")
	if trimmed == "" {
		return "", ErrEmpty
	}
	return trimmed, nil
}

// Canonical derives the canonical identifier from an 808 header identifier.
//
// This direction is lossless: the 2019 header is wide enough for any IMEI, so
// the digits are the identity. The 1078 direction is not lossless and is served
// by [Registry] instead.
func Canonical(d DeviceID808) CanonicalID { return CanonicalID(d) }

// CanonicalFromIMEI derives the canonical identifier from an IMEI.
func CanonicalFromIMEI(i IMEI) CanonicalID { return CanonicalID(i) }

// Truncate12 returns the last 12 digits of an identifier — the projection a
// terminal applies when it squeezes an IMEI into a 1078 media header.
//
// This is NOT a safe way to recover a device from a media stream. It discards
// the leading TAC digits, so two devices from different manufacturers can share
// a result. It exists so that [Registry] can build the reverse mapping and so
// that [CheckInjective] can prove, for a specific fleet, that no collision
// exists. Do not use it to route a stream.
func Truncate12(digits string) string {
	if len(digits) <= WidthSIM1078 {
		return digits
	}
	return digits[len(digits)-WidthSIM1078:]
}

// Collision reports two provisioned identities that project onto one SIM1078.
type Collision struct {
	Projection string
	A, B       CanonicalID
}

func (c Collision) Error() string {
	return fmt.Sprintf("jtid: %s and %s both project to SIM1078 %s", c.A, c.B, c.Projection)
}

// CheckInjective reports whether the 12-digit projection separates every
// identity in the fleet.
//
// Run this over the provisioned IMEI list in test, and again at service
// startup. A collision here means media streams would be misrouted between
// vehicles, so it must fail a build rather than surface as a support ticket.
func CheckInjective(ids []CanonicalID) error {
	seen := make(map[string]CanonicalID, len(ids))
	var errs []error
	for _, id := range ids {
		p := Truncate12(string(id))
		if prev, dup := seen[p]; dup && prev != id {
			errs = append(errs, Collision{Projection: p, A: prev, B: id})
			continue
		}
		seen[p] = id
	}
	return errors.Join(errs...)
}

// Registry resolves a 1078 media identifier to a canonical device identity.
//
// It is a lookup rather than a derivation because what a terminal puts in that
// field is vendor-dependent, and a lookup is correct under every variant we
// have seen while truncation is correct under only one. Populate it from the
// provisioning database at startup.
//
// A Registry is immutable once built and therefore safe for concurrent reads.
type Registry struct {
	bySIM map[SIM1078]CanonicalID
}

// NewRegistry builds a registry from a provisioning mapping. It reports an
// error if two devices claim the same 1078 identifier, since that is
// unresolvable at stream time.
func NewRegistry(mapping map[SIM1078]CanonicalID) (*Registry, error) {
	byID := make(map[CanonicalID]SIM1078, len(mapping))
	var errs []error
	for sim, id := range mapping {
		if prev, dup := byID[id]; dup {
			errs = append(errs, fmt.Errorf("jtid: device %s claims both SIM1078 %s and %s", id, prev, sim))
		}
		byID[id] = sim
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	m := make(map[SIM1078]CanonicalID, len(mapping))
	for k, v := range mapping {
		m[k] = v
	}
	return &Registry{bySIM: m}, nil
}

// Lookup resolves a media identifier. The second result is false for a device
// that has not been provisioned, which must be treated as a rejected stream
// rather than guessed at.
func (r *Registry) Lookup(s SIM1078) (CanonicalID, bool) {
	id, ok := r.bySIM[s]
	return id, ok
}

// Len reports the number of provisioned mappings.
func (r *Registry) Len() int { return len(r.bySIM) }
