package identity_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/squall/openstack/identity"
)

func do(t *testing.T, s *identity.Server, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	return rec
}

const password = `{"auth":{"identity":{"methods":["password"],"password":{"user":{"name":"alice","domain":{"name":"Default"},"password":"pw"}}}%s}}`

func newServer() *identity.Server {
	return identity.New(
		identity.WithProject(identity.Project{ID: "p1", Name: "demo"}),
		identity.WithUser(identity.User{Name: "alice", Password: "pw", Projects: []string{"p1"}}),
	)
}

func TestRequestsKeystoneRefuses(t *testing.T) {
	s := newServer()
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"no auth", `{}`, http.StatusBadRequest},
		{"no identity", `{"auth":{}}`, http.StatusBadRequest},
		{"no domain for a user by name", `{"auth":{"identity":{"methods":["password"],"password":{"user":{"name":"alice","password":"pw"}}}}}`, http.StatusBadRequest},
		{"the token method", `{"auth":{"identity":{"methods":["token"],"token":{"id":"x"}}}}`, http.StatusUnauthorized},
		{"a domain scope", strings.Replace(password, "%s", `,"scope":{"domain":{"name":"Default"}}`, 1), http.StatusBadRequest},
		{"a project by name with no domain", strings.Replace(password, "%s", `,"scope":{"project":{"name":"demo"}}`, 1), http.StatusBadRequest},
		{"an unknown field", strings.Replace(password, "%s", `,"x":1`, 1), http.StatusBadRequest},
	} {
		if rec := do(t, s, http.MethodPost, "/v3/auth/tokens", tc.body); rec.Code != tc.want {
			t.Errorf("%s = %d %s, want %d", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
	if rec := do(t, s, http.MethodGet, "/v3/regions", ""); rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("regions without a token = %d %v", rec.Code, rec.Header())
	}
	if rec := do(t, s, http.MethodGet, "/v3/users", ""); rec.Code != http.StatusNotFound {
		t.Errorf("users = %d, want 404", rec.Code)
	}
}

func TestTokensCanBeValidatedAndRevoked(t *testing.T) {
	s := newServer()
	if rec := do(t, s, http.MethodGet, "/", ""); rec.Code != http.StatusMultipleChoices {
		t.Fatalf("version discovery = %d", rec.Code)
	}
	rec := do(t, s, http.MethodPost, "/v3/auth/tokens?nocatalog", strings.Replace(password, "%s", `,"scope":{"project":{"id":"p1"}}`, 1))
	token := rec.Header().Get("X-Subject-Token")
	var body struct {
		Token struct {
			Project struct{ ID string }
			Roles   []struct{ Name string }
			Catalog []any
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusCreated || token == "" ||
		body.Token.Project.ID != "p1" || len(body.Token.Roles) != 2 || body.Token.Catalog != nil {
		t.Fatalf("create = %d %s, %v", rec.Code, rec.Body, err)
	}
	if rec := do(t, s, http.MethodHead, "/v3/auth/tokens", "", "X-Auth-Token", token, "X-Subject-Token", token); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodDelete, "/v3/auth/tokens", "", "X-Auth-Token", token, "X-Subject-Token", token); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body)
	}
	if _, ok := s.Validate(token); ok {
		t.Fatal("a revoked token is still valid")
	}
}
