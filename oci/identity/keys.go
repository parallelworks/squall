package identity

import (
	"crypto/rsa"

	"github.com/parallelworks/squall/internal/oci"
)

// AddAPIKey registers pub as an API signing key of user in the tenancy, and
// returns its fingerprint. Requests signed with the matching private key
// under the keyId tenancy/user/fingerprint authenticate as user.
func (s *Server) AddAPIKey(user string, pub *rsa.PublicKey) string {
	fp := oci.Fingerprint(pub)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys[oci.KeyID(s.tenancy, user, fp)] = pub
	return fp
}

// DeleteAPIKey removes user's key with fingerprint, so requests signed with
// it answer 401.
func (s *Server) DeleteAPIKey(user, fingerprint string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.keys, oci.KeyID(s.tenancy, user, fingerprint))
}

// PublicKey returns the key registered under keyID, in the form
// tenancy/user/fingerprint that a signed request's keyId takes.
func (s *Server) PublicKey(keyID string) (*rsa.PublicKey, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.keys[keyID]
	return k, ok
}
