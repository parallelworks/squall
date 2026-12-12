package iam

import (
	"cmp"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	keyUserManaged   = "USER_MANAGED"
	keySystemManaged = "SYSTEM_MANAGED"
	// neverExpires is the validBeforeTime the API gives a key that does not expire.
	neverExpires = "9999-12-31T23:59:59Z"
)

// Key is a service account key, in the API's JSON shape. The server keeps no
// key material.
type Key struct {
	// Name is projects/{project}/serviceAccounts/{email}/keys/{id}.
	Name string `json:"name"`
	// ValidAfterTime and ValidBeforeTime are RFC 3339 times.
	ValidAfterTime  string `json:"validAfterTime"`
	ValidBeforeTime string `json:"validBeforeTime"`
	// KeyAlgorithm is KEY_ALG_RSA_2048 or KEY_ALG_RSA_1024.
	KeyAlgorithm string `json:"keyAlgorithm"`
	// KeyOrigin is GOOGLE_PROVIDED or USER_PROVIDED.
	KeyOrigin string `json:"keyOrigin"`
	// KeyType is USER_MANAGED or SYSTEM_MANAGED.
	KeyType  string `json:"keyType"`
	Disabled bool   `json:"disabled,omitzero"`
}

// PutKey adds a key with ID id, 40 hexadecimal digits, to the live account
// with email or unique ID account, or one with an ID the server picks if id
// is empty. KeyType defaults to USER_MANAGED, KeyOrigin to GOOGLE_PROVIDED,
// KeyAlgorithm to KEY_ALG_RSA_2048, ValidAfterTime to the server's clock and
// ValidBeforeTime to 9999-12-31T23:59:59Z, which the API gives a key that
// does not expire; the server sets Name. It refuses other values, times that
// are not RFC 3339, and an ID the account's keys hold.
func (s *Server) PutKey(account, id string, k Key) (Key, error) {
	k.KeyType = cmp.Or(k.KeyType, keyUserManaged)
	k.KeyOrigin = cmp.Or(k.KeyOrigin, "GOOGLE_PROVIDED")
	k.KeyAlgorithm = cmp.Or(k.KeyAlgorithm, "KEY_ALG_RSA_2048")
	k.ValidBeforeTime = cmp.Or(k.ValidBeforeTime, neverExpires)
	if k.KeyType != keyUserManaged && k.KeyType != keySystemManaged {
		return Key{}, fmt.Errorf("key type %q is not USER_MANAGED or SYSTEM_MANAGED", k.KeyType)
	}
	if k.KeyOrigin != "GOOGLE_PROVIDED" && k.KeyOrigin != "USER_PROVIDED" {
		return Key{}, fmt.Errorf("key origin %q is not GOOGLE_PROVIDED or USER_PROVIDED", k.KeyOrigin)
	}
	if k.KeyAlgorithm != "KEY_ALG_RSA_2048" && k.KeyAlgorithm != "KEY_ALG_RSA_1024" {
		return Key{}, fmt.Errorf("key algorithm %q is not KEY_ALG_RSA_2048 or KEY_ALG_RSA_1024", k.KeyAlgorithm)
	}
	if id != "" && (len(id) != 40 || strings.ContainsFunc(id, func(c rune) bool { return (c < '0' || c > '9') && (c < 'a' || c > 'f') })) {
		return Key{}, fmt.Errorf("key ID %q is not 40 lowercase hexadecimal digits", id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if k.ValidAfterTime == "" {
		k.ValidAfterTime = s.now().UTC().Truncate(time.Second).Format(time.RFC3339)
	}
	for _, t := range []string{k.ValidAfterTime, k.ValidBeforeTime} {
		if _, err := time.Parse(time.RFC3339, t); err != nil {
			return Key{}, fmt.Errorf("key time %q is not RFC 3339", t)
		}
	}
	a := s.live(account)
	if a == nil {
		return Key{}, fmt.Errorf("no service account %s", account)
	}
	if id == "" {
		id = s.newKeyID()
	}
	if _, ok := a.keys[id]; ok {
		return Key{}, fmt.Errorf("service account %s has a key %s", account, id)
	}
	k.Name = a.Name + "/keys/" + id
	a.keys[id] = &k
	return k, nil
}

// newKeyID returns a key ID shaped like the API's. The caller holds s.mu.
func (s *Server) newKeyID() string {
	s.nextKey++
	n := binary.BigEndian.AppendUint64(nil, s.nextKey)
	h := fnv.New128a()
	_, _ = h.Write(n)
	return hex.EncodeToString(append(h.Sum(nil), n[4:]...))
}

// Keys returns the keys of the live account with email or unique ID account,
// ordered by name.
func (s *Server) Keys(account string) []Key {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.live(account)
	if a == nil {
		return nil
	}
	return a.sortedKeys(nil)
}

// sortedKeys returns the account's keys of the given types, or all of them, ordered by name.
func (a *account) sortedKeys(types []string) []Key {
	var out []Key
	for _, id := range slices.Sorted(maps.Keys(a.keys)) {
		if k := a.keys[id]; len(types) == 0 || slices.Contains(types, k.KeyType) {
			out = append(out, *k)
		}
	}
	return out
}

func (s *Server) listKeys(c *call) (any, *apiError) {
	types := c.URL.Query()["keyTypes"]
	for i, t := range types {
		if t != keyUserManaged && t != keySystemManaged {
			return nil, invalid("Invalid value for keyTypes: %q. It must be USER_MANAGED or SYSTEM_MANAGED.", t)
		}
		if slices.Contains(types[:i], t) {
			return nil, invalid("Invalid value for keyTypes: %s is given twice.", t)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.find(c)
	if err != nil {
		return nil, err
	}
	return struct {
		Keys []Key `json:"keys,omitzero"`
	}{a.sortedKeys(types)}, nil
}

// findKey resolves the call's key. The caller holds s.mu.
func (s *Server) findKey(c *call) (*account, *Key, *apiError) {
	a, err := s.find(c)
	if err != nil {
		return nil, nil, err
	}
	k, ok := a.keys[c.key]
	if !ok {
		return nil, nil, notFound("Service account key %s does not exist.", c.keyName())
	}
	return a, k, nil
}

func (s *Server) getKey(c *call) (any, *apiError) {
	switch t := c.URL.Query().Get("publicKeyType"); t {
	case "", "TYPE_NONE":
	case "TYPE_X509_PEM_FILE", "TYPE_RAW_PUBLIC_KEY":
		return nil, invalid("squall: publicKeyType=%s is not supported; the server keeps no key material", t)
	default:
		return nil, invalid("Invalid value for publicKeyType: %q.", t)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, k, err := s.findKey(c)
	if err != nil {
		return nil, err
	}
	return *k, nil
}

func (s *Server) deleteKey(c *call) (any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, k, err := s.findKey(c)
	if err != nil {
		return nil, err
	}
	if k.KeyType == keySystemManaged {
		return nil, failedPrecondition("Service account key %s is system-managed and cannot be deleted.", c.keyName())
	}
	delete(a.keys, c.key)
	return struct{}{}, nil
}
