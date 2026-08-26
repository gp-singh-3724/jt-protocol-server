package pg

import (
	"crypto/rand"
	"encoding/hex"
)

// newAuthCode generates the credential issued at registration.
//
// This is a bearer token on a protocol with no transport security, so its only
// real protections are that it is unguessable and that it rotates on every
// registration. Sixteen hex characters is comfortably beyond brute force for a
// value that changes whenever a device reconnects after a reset.
func newAuthCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
