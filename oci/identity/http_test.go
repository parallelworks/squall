package identity_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/internal/oci"
	"github.com/parallelworks/squall/oci/identity"
)

const user = "ocid1.user.oc1..alice"

var key = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

func newServer(opts ...identity.Option) *identity.Server {
	return identity.New(append([]identity.Option{identity.WithAPIKey(user, &key().PublicKey)}, opts...)...)
}

func do(tb testing.TB, s *identity.Server, method, path string, signed bool) (int, http.Header, any) {
	tb.Helper()
	r := httptest.NewRequest(method, path, nil)
	if signed {
		if err := oci.Sign(r, oci.KeyID(s.Tenancy(), user, oci.Fingerprint(&key().PublicKey)), key()); err != nil {
			tb.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	var out any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			tb.Fatalf("%s %s: %v in %q", method, path, err, rec.Body)
		}
	}
	return rec.Code, rec.Header(), out
}

func TestRequestsMustBeSigned(t *testing.T) {
	s := newServer()
	path := "/20160918/availabilityDomains?compartmentId=" + s.Tenancy()
	code, h, body := do(t, s, http.MethodGet, path, false)
	if code != http.StatusUnauthorized || body.(map[string]any)["code"] != "NotAuthenticated" || h.Get("opc-request-id") == "" {
		t.Fatalf("unsigned = %d %v %v", code, h, body)
	}
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if err := oci.Sign(r, oci.KeyID(s.Tenancy(), user, oci.Fingerprint(&key().PublicKey)), key()); err != nil {
		t.Fatal(err)
	}
	r.URL.RawQuery = "compartmentId=other"
	r.RequestURI = r.URL.RequestURI()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("a request changed after it was signed = %d, want 401", rec.Code)
	}
	if code, _, body := do(t, s, http.MethodGet, path, true); code != http.StatusOK || len(body.([]any)) != 3 {
		t.Fatalf("signed = %d %v", code, body)
	}
}

func TestTagNamespacesPageAndSearchSubcompartments(t *testing.T) {
	s := newServer()
	child := s.AddCompartment(identity.Compartment{Name: "child"})
	for _, name := range []string{"b", "a", "c"} {
		s.AddTagNamespace(identity.TagNamespace{Name: name, Tags: []string{"k"}})
	}
	s.AddTagNamespace(identity.TagNamespace{Name: "nested", CompartmentID: child.ID})

	var names []string
	page := ""
	for {
		code, h, body := do(t, s, http.MethodGet, "/20160918/tagNamespaces?limit=2&compartmentId="+s.Tenancy()+page, true)
		if code != http.StatusOK {
			t.Fatalf("list = %d %v", code, body)
		}
		for _, ns := range body.([]any) {
			names = append(names, ns.(map[string]any)["name"].(string))
		}
		if h.Get("opc-next-page") == "" {
			break
		}
		page = "&page=" + h.Get("opc-next-page")
	}
	if got := strings.Join(names, ","); got != "a,b,c" {
		t.Errorf("names = %s, want a,b,c", got)
	}
	_, _, body := do(t, s, http.MethodGet, "/20160918/tagNamespaces?includeSubcompartments=true&compartmentId="+s.Tenancy(), true)
	if n := len(body.([]any)); n != 4 {
		t.Errorf("with subcompartments = %d namespaces, want 4", n)
	}
}

func TestRequestsOCIRefuses(t *testing.T) {
	s := newServer(identity.WithPolicy(access.Allow("TAG_NAMESPACE_INSPECT")))
	ns := s.AddTagNamespace(identity.TagNamespace{Name: "ns"})
	for _, tc := range []struct {
		name, method, path string
		want               int
		code               string
	}{
		{"no compartment", http.MethodGet, "/20160918/availabilityDomains", http.StatusBadRequest, "MissingParameter"},
		{"a compartment that does not exist", http.MethodGet, "/20160918/availabilityDomains?compartmentId=ocid1.compartment.oc1..nope", http.StatusNotFound, "NotAuthorizedOrNotFound"},
		{"an unknown parameter", http.MethodGet, "/20160918/tagNamespaces?compartmentId=" + s.Tenancy() + "&name=x", http.StatusBadRequest, "InvalidParameter"},
		{"a page token that is not one", http.MethodGet, "/20160918/tagNamespaces?compartmentId=" + s.Tenancy() + "&page=nope", http.StatusBadRequest, "InvalidParameter"},
		{"a get the policy refuses", http.MethodGet, "/20160918/tagNamespaces/" + ns.ID, http.StatusNotFound, "NotAuthorizedOrNotFound"},
		{"users", http.MethodGet, "/20160918/users?compartmentId=" + s.Tenancy(), http.StatusNotFound, "NotFound"},
	} {
		code, _, body := do(t, s, tc.method, tc.path, true)
		if code != tc.want || body.(map[string]any)["code"] != tc.code {
			t.Errorf("%s = %d %v, want %d %s", tc.name, code, body, tc.want, tc.code)
		}
	}
}

func TestDefinedTagExists(t *testing.T) {
	s := newServer(identity.WithTagNamespace(identity.TagNamespace{Name: "ops", Tags: []string{"owner"}}),
		identity.WithTagNamespace(identity.TagNamespace{Name: "old", Tags: []string{"owner"}, Retired: true}))
	for _, tc := range []struct {
		ns, key string
		want    bool
	}{{"ops", "owner", true}, {"ops", "team", false}, {"old", "owner", false}, {"nope", "owner", false}} {
		if got := s.DefinedTagExists(tc.ns, tc.key); got != tc.want {
			t.Errorf("DefinedTagExists(%s, %s) = %v, want %v", tc.ns, tc.key, got, tc.want)
		}
	}
}
