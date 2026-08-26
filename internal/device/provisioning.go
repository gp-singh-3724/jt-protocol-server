// Package device holds the provisioning whitelist and the vendor quirk
// profiles selected from it.
package device

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Record is one provisioned device.
type Record struct {
	// IMEI is the identity the requirement documents designate as canonical.
	IMEI jtid.IMEI
	// WireID is the identifier the terminal puts in its message headers, which
	// is not always the IMEI.
	WireID jtid.DeviceID808
	// SIM1078 is what this model puts in a JT/T 1078 media header. It is
	// recorded at provisioning rather than derived, because what a terminal
	// places there is vendor-dependent — see
	// docs/02-protocol/jt1078/device-identity.md.
	SIM1078 jtid.SIM1078
	// Profile names the vendor quirk profile.
	Profile string
	// AuthCode is the credential issued at registration. Empty until the
	// device first registers.
	AuthCode string
	// Disabled turns a device away without removing its record.
	Disabled bool
}

// Store is an in-memory provisioning whitelist.
//
// A terminal absent from the store is refused. JT/T 808 offers no transport
// security and terminals cannot do TLS, so this whitelist plus duplicate-identity
// detection is the primary control available. It is a mitigation, not a
// solution — see docs/04-operations/security.md.
type Store struct {
	mu       sync.RWMutex
	byWire   map[jtid.DeviceID808]*Record
	byIMEI   map[jtid.IMEI]*Record
	profiles map[string]Profile
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{
		byWire:   make(map[jtid.DeviceID808]*Record),
		byIMEI:   make(map[jtid.IMEI]*Record),
		profiles: DefaultProfiles(),
	}
}

// Add provisions a device.
func (s *Store) Add(r Record) error {
	if r.IMEI == "" {
		return errors.New("device: record needs an IMEI")
	}
	if r.WireID == "" {
		r.WireID = jtid.DeviceID808(r.IMEI)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := r
	s.byWire[r.WireID] = &rec
	s.byIMEI[r.IMEI] = &rec
	return nil
}

// Len reports how many devices are provisioned.
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.byIMEI)
}

// CheckCollisions verifies that the 12-digit projection separates every
// provisioned device.
//
// Run this at startup as well as in test. A collision means media streams would
// be misrouted between vehicles, which is a correctness failure with legal
// exposure in a safety product, so it must surface as a refusal to start rather
// than as a support ticket.
func (s *Store) CheckCollisions() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := make([]jtid.CanonicalID, 0, len(s.byIMEI))
	for imei := range s.byIMEI {
		ids = append(ids, jtid.CanonicalID(imei))
	}
	return jtid.CheckInjective(ids)
}

// Register implements [gateway.Provisioner].
func (s *Store) Register(_ context.Context, req gateway.RegistrationRequest) (gateway.RegistrationResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.byWire[req.WireID]
	if !ok {
		return gateway.RegistrationResult{Result: jt808.RegisterNoSuchTerminal}, nil
	}
	if rec.Disabled {
		return gateway.RegistrationResult{Result: jt808.RegisterNoSuchTerminal}, nil
	}

	// The credential is regenerated on each registration. A terminal that
	// re-registers has usually been factory reset, and rotating here means a
	// captured code stops working once the device next registers.
	code, err := newAuthCode()
	if err != nil {
		return gateway.RegistrationResult{}, err
	}
	rec.AuthCode = code
	if p := matchProfile(s.profiles, req.Manufacturer, req.Model); p != "" {
		rec.Profile = p
	}
	return gateway.RegistrationResult{Result: jt808.RegisterOK, AuthCode: code}, nil
}

// Authenticate implements [gateway.Provisioner].
func (s *Store) Authenticate(_ context.Context, req gateway.AuthRequest) (gateway.AuthResult, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rec, ok := s.byWire[req.WireID]
	if !ok || rec.Disabled {
		return gateway.AuthResult{}, nil
	}
	if rec.AuthCode == "" || rec.AuthCode != req.AuthCode {
		return gateway.AuthResult{}, nil
	}

	// The 2019 revision carries an IMEI in the authentication message. Where a
	// terminal supplies one it must match provisioning: a device presenting a
	// valid credential with somebody else's identity is the spoofing case this
	// check exists for.
	if req.IMEI != "" && jtid.IMEI(req.IMEI) != rec.IMEI {
		return gateway.AuthResult{}, nil
	}

	return gateway.AuthResult{OK: true, Device: jtid.CanonicalID(rec.IMEI)}, nil
}

// Profile returns the quirk profile for a device.
func (s *Store) Profile(wire jtid.DeviceID808) Profile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.byWire[wire]
	if !ok {
		return s.profiles["default"]
	}
	if p, ok := s.profiles[rec.Profile]; ok {
		return p
	}
	return s.profiles["default"]
}

// Registry1078 builds the media-identifier lookup from provisioning data.
func (s *Store) Registry1078() (*jtid.Registry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	mapping := make(map[jtid.SIM1078]jtid.CanonicalID, len(s.byIMEI))
	for _, rec := range s.byIMEI {
		if rec.SIM1078 == "" {
			continue
		}
		mapping[rec.SIM1078] = jtid.CanonicalID(rec.IMEI)
	}
	return jtid.NewRegistry(mapping)
}

func newAuthCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func matchProfile(profiles map[string]Profile, manufacturer, model string) string {
	key := strings.ToUpper(strings.TrimSpace(manufacturer))
	for name, p := range profiles {
		if strings.EqualFold(p.Manufacturer, key) &&
			(p.Model == "" || strings.EqualFold(p.Model, model)) {
			return name
		}
	}
	return ""
}
