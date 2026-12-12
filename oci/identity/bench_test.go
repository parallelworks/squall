package identity_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/parallelworks/squall/internal/oci"
	"github.com/parallelworks/squall/oci/identity"
)

// The request is signed once: the stand-in verifies each signature but, like
// OCI within its clock skew, takes the same Date again.
func BenchmarkListTagNamespaces(b *testing.B) {
	s := newServer()
	for i := range 1000 {
		s.AddTagNamespace(identity.TagNamespace{Name: fmt.Sprintf("ns-%04d", i), Tags: []string{"k"}})
	}
	signed := httptest.NewRequest(http.MethodGet, "/20160918/tagNamespaces?limit=100&compartmentId="+s.Tenancy(), nil)
	if err := oci.Sign(signed, oci.KeyID(s.Tenancy(), user, oci.Fingerprint(&key().PublicKey)), key()); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, signed.Clone(b.Context()))
		if rec.Code != http.StatusOK {
			b.Fatalf("list = %d %s", rec.Code, rec.Body)
		}
	}
}
