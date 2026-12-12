package oci

import (
	"crypto"
	"crypto/md5" //nolint:gosec // OCI's API key fingerprint is an MD5 digest.
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Fingerprint is OCI's fingerprint of an API signing key: the MD5 digest of
// its DER-encoded public key, as colon-separated hex.
func Fingerprint(pub *rsa.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		panic("squall: encoding a public key: " + err.Error())
	}
	sum := md5.Sum(der) //nolint:gosec // OCI's API key fingerprint is an MD5 digest.
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02x", b)
	}
	return strings.Join(parts, ":")
}

// KeyID is the keyId a request signed with a user's API key names.
func KeyID(tenancy, user, fingerprint string) string {
	return tenancy + "/" + user + "/" + fingerprint
}

// Principal is who signed a request.
type Principal struct {
	Tenancy     string
	User        string
	Fingerprint string
}

// Keys finds the public key of a keyId.
type Keys interface {
	PublicKey(keyID string) (*rsa.PublicKey, bool)
}

// Signature is a request's Authorization: Signature header.
type Signature struct {
	KeyID     string
	Algorithm string
	Headers   []string
	Value     []byte
}

// ParseSignature reads an Authorization header in the form of the HTTP
// signatures draft that OCI requests are signed with.
func ParseSignature(header string) (Signature, error) {
	rest, ok := strings.CutPrefix(header, "Signature ")
	if !ok {
		return Signature{}, errors.New("the Authorization header is not a signature")
	}
	params := map[string]string{}
	for rest != "" {
		name, after, ok := strings.Cut(rest, "=")
		if !ok || !strings.HasPrefix(after, `"`) {
			return Signature{}, errors.New("the signature's parameters are malformed")
		}
		end := strings.IndexByte(after[1:], '"')
		if end < 0 {
			return Signature{}, errors.New("the signature's parameters are malformed")
		}
		params[strings.TrimSpace(name)] = after[1 : end+1]
		rest = strings.TrimPrefix(strings.TrimSpace(after[end+2:]), ",")
	}
	if v, ok := params["version"]; ok && v != "1" {
		return Signature{}, fmt.Errorf("signature version %q is not supported", v)
	}
	value, err := base64.StdEncoding.DecodeString(params["signature"])
	if err != nil || len(value) == 0 {
		return Signature{}, errors.New("the signature is not base64")
	}
	sig := Signature{KeyID: params["keyId"], Algorithm: params["algorithm"], Value: value, Headers: []string{"date"}}
	if h := params["headers"]; h != "" {
		sig.Headers = strings.Fields(strings.ToLower(h))
	}
	if sig.KeyID == "" || sig.Algorithm != "rsa-sha256" {
		return Signature{}, errors.New("the signature needs a keyId and the rsa-sha256 algorithm")
	}
	return sig, nil
}

// Principal is who sig's keyId names.
func (sig Signature) Principal() (Principal, bool) {
	parts := strings.Split(sig.KeyID, "/")
	if len(parts) != 3 || slices.Contains(parts, "") {
		return Principal{}, false
	}
	return Principal{Tenancy: parts[0], User: parts[1], Fingerprint: parts[2]}, true
}

// Verify checks that sig signs r, whose body is body, with key. The date,
// (request-target) and host must be signed, and unless bodyUnsigned, so must
// the body of a POST, PUT or PATCH, through x-content-sha256, content-length
// and content-type, as OCI requires.
func (sig Signature) Verify(r *http.Request, body []byte, key *rsa.PublicKey, bodyUnsigned bool) error {
	need := []string{"(request-target)", "host"}
	if !slices.Contains(sig.Headers, "x-date") {
		need = append(need, "date")
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		if !bodyUnsigned {
			need = append(need, "x-content-sha256", "content-length", "content-type")
		}
	}
	for _, h := range need {
		if !slices.Contains(sig.Headers, h) {
			return fmt.Errorf("the signature does not cover %s", h)
		}
	}
	if slices.Contains(sig.Headers, "x-content-sha256") {
		sum := sha256.Sum256(body)
		if r.Header.Get("x-content-sha256") != base64.StdEncoding.EncodeToString(sum[:]) {
			return errors.New("x-content-sha256 is not the body's digest")
		}
	}
	lines := make([]string, len(sig.Headers))
	for i, h := range sig.Headers {
		lines[i] = h + ": " + headerValue(r, h)
	}
	digest := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig.Value) == nil {
		return nil
	}
	if rsa.VerifyPSS(key, crypto.SHA256, digest[:], sig.Value, nil) == nil {
		return nil
	}
	return errors.New("the signature does not verify")
}

func headerValue(r *http.Request, h string) string {
	switch h {
	case "(request-target)":
		uri := r.RequestURI
		if uri == "" {
			uri = r.URL.RequestURI()
		}
		return strings.ToLower(r.Method) + " " + uri
	case "host":
		return r.Host
	case "content-length":
		if v := r.Header.Get(h); v != "" {
			return v
		}
		return strconv.FormatInt(max(r.ContentLength, 0), 10)
	}
	return r.Header.Get(h)
}
