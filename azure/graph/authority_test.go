package graph_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/azure/graph"
	"github.com/parallelworks/squall/fault"
)

const (
	tenantID = "00000000-0000-0000-0000-000000000001"
	clientID = "00001111-aaaa-2222-bbbb-3333cccc4444"
	secret   = "A1bC2dE3fH4iJ5kL6mN7oP8qR9sT0u"
)

var app = graph.Application{ClientID: clientID, Secret: secret}

func grant() url.Values {
	return url.Values{
		"grant_type": {"client_credentials"}, "client_id": {clientID}, "client_secret": {secret},
		"scope": {"https://graph.microsoft.com/.default openid offline_access profile"},
	}
}

// post sends a token request straight to the authority, with header's pairs as headers.
func post(tb testing.TB, s *graph.Server, tenant string, form url.Values, header ...string) *httptest.ResponseRecorder {
	tb.Helper()
	req := httptest.NewRequestWithContext(tb.Context(), http.MethodPost, "/"+tenant+"/oauth2/v2.0/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	s.Authority().ServeHTTP(rec, req)
	return rec
}

type tokenResponse struct {
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	ExtExpiresIn int    `json:"ext_expires_in"`
	AccessToken  string `json:"access_token"`
}

// tokenOf returns the access token rec answered with.
func tokenOf(tb testing.TB, rec *httptest.ResponseRecorder) string {
	tb.Helper()
	var tok tokenResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tok); rec.Code != http.StatusOK || err != nil {
		tb.Fatalf("token = %d %s", rec.Code, rec.Body)
	}
	return tok.AccessToken
}

func issue(t *testing.T, s *graph.Server) string {
	t.Helper()
	return tokenOf(t, post(t, s, tenantID, grant()))
}

// segment decodes one of a JWT's segments.
func segment(t *testing.T, token string, i int) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token %q has %d segments", token, len(parts))
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[i])
	var out map[string]any
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		t.Fatalf("segment %d of %q: %v", i, token, err)
	}
	return out
}

func roles(t *testing.T, token string) []string {
	t.Helper()
	raw, ok := segment(t, token, 1)["roles"].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.(string))
	}
	return out
}

func TestToken(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	policy := access.Allow("User.ReadWrite.All", "Application.Read.All")
	s := graph.New(graph.WithPolicy(policy), graph.WithClock(func() time.Time { return now }), graph.WithApplication(app))
	rec := post(t, s, tenantID, grant())
	var tok tokenResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tok); err != nil || rec.Code != http.StatusOK || tok.TokenType != "Bearer" || tok.ExpiresIn != 3599 || tok.ExtExpiresIn != 3599 {
		t.Fatalf("token = %d %s", rec.Code, rec.Body)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store, no-cache" {
		t.Errorf("Cache-Control = %q", cc)
	}
	if header := segment(t, tok.AccessToken, 0); header["typ"] != "JWT" || header["alg"] != "HS256" {
		t.Errorf("header = %v", header)
	}
	claims := segment(t, tok.AccessToken, 1)
	oid, _ := claims["oid"].(string)
	for k, want := range map[string]any{
		"aud": "https://graph.microsoft.com", "iss": "https://sts.windows.net/" + tenantID + "/", "idp": "https://sts.windows.net/" + tenantID + "/",
		"tid": tenantID, "appid": clientID, "appidacr": "1", "idtyp": "app", "sub": oid, "ver": "1.0",
		"iat": float64(now.Unix()), "nbf": float64(now.Unix()), "exp": float64(now.Unix() + 3599),
	} {
		if claims[k] != want {
			t.Errorf("claim %s = %v, want %v", k, claims[k], want)
		}
	}
	if len(oid) != 36 || claims["uti"] == "" {
		t.Errorf("oid %q, uti %v", oid, claims["uti"])
	}
	if got := roles(t, tok.AccessToken); !slices.Equal(got, []string{"User.ReadWrite.All", "Application.Read.All"}) {
		t.Errorf("roles = %v", got)
	}
	if used, denials := policy.Used(), policy.Denials(); len(used) != 0 || len(denials) != 0 {
		t.Errorf("a token request used %v and was denied %v", used, denials)
	}
	if other := issue(t, s); other == tok.AccessToken {
		t.Error("two tokens are the same")
	}
}

func TestTokenRoles(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy *access.Policy
		want   []string
	}{
		{"no policy", nil, []string{
			"Directory.Read.All", "Directory.ReadWrite.All", "Domain.Read.All", "Domain.ReadWrite.All", "Organization.Read.All",
			"Organization.ReadWrite.All", "User.Create", "User.DeleteRestore.All", "User.Read.All", "User.ReadWrite.All",
		}},
		{"nothing granted", access.Allow(), nil},
		{"by name and wildcard", access.Allow("Mail.Send", "User.*", "user.read.all"), []string{
			"Mail.Send", "user.read.all", "User.Create", "User.DeleteRestore.All", "User.ReadWrite.All",
		}},
	} {
		opts := []graph.Option{graph.WithApplication(app)}
		if tc.policy != nil {
			opts = append(opts, graph.WithPolicy(tc.policy))
		}
		token := issue(t, graph.New(opts...))
		if got := roles(t, token); !slices.Equal(got, tc.want) {
			t.Errorf("%s: roles = %v, want %v", tc.name, got, tc.want)
		}
		if _, ok := segment(t, token, 1)["roles"]; ok != (tc.want != nil) {
			t.Errorf("%s: roles claim present = %v", tc.name, ok)
		}
	}
}

func TestTokenByDomainAndBasicAuth(t *testing.T) {
	s := graph.New(graph.WithApplication(graph.Application{ClientID: clientID, Secret: "a+b/c=", ObjectID: "aaaabbbb-0000-cccc-1111-dddd2222eeee"}),
		graph.WithDomains(graph.Domain{ID: "contoso.onmicrosoft.com", IsDefault: true, IsVerified: true}, graph.Domain{ID: "pending.contoso.com"}))
	form := url.Values{"grant_type": {"client_credentials"}, "scope": {"00000003-0000-0000-c000-000000000000/.default"}}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(clientID)+":"+url.QueryEscape("a+b/c=")))
	rec := post(t, s, "CONTOSO.onmicrosoft.com", form, "Authorization", basic)
	var tok tokenResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tok); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("token by domain with Basic authentication = %d %s", rec.Code, rec.Body)
	}
	if claims := segment(t, tok.AccessToken, 1); claims["tid"] != tenantID || claims["oid"] != "aaaabbbb-0000-cccc-1111-dddd2222eeee" ||
		claims["aud"] != "00000003-0000-0000-c000-000000000000" {
		t.Errorf("claims = %v", claims)
	}
	form.Set("client_secret", "a+b/c=")
	if rec := post(t, s, tenantID, form, "Authorization", basic); rec.Code != http.StatusBadRequest {
		t.Errorf("a secret in the body and the header = %d %s", rec.Code, rec.Body)
	}
	if rec := post(t, s, "pending.contoso.com", grant()); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "AADSTS90002") {
		t.Errorf("an unverified domain = %d %s", rec.Code, rec.Body)
	}
}

type oauthError struct {
	Error         string `json:"error"`
	Description   string `json:"error_description"`
	Codes         []int  `json:"error_codes"`
	Timestamp     string `json:"timestamp"`
	TraceID       string `json:"trace_id"`
	CorrelationID string `json:"correlation_id"`
	URI           string `json:"error_uri"`
}

func TestTokenErrors(t *testing.T) {
	s := graph.New(graph.WithApplication(app), graph.WithClock(func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }))
	with := func(k, v string) url.Values {
		f := grant()
		if v == "" {
			f.Del(k)
		} else {
			f.Set(k, v)
		}
		return f
	}
	for _, tc := range []struct {
		name, tenant string
		form         url.Values
		status       int
		code         string
		aadsts       int
		description  string
	}{
		{"no grant type", tenantID, with("grant_type", ""), 400, "invalid_request", 900144, "The request body must contain the following parameter: 'grant_type'."},
		{"another grant", "no-such-tenant", with("grant_type", "password"), 400, "unsupported_grant_type", 70003, "The app requested an unsupported grant type 'password'."},
		{"no client", tenantID, with("client_id", ""), 400, "invalid_request", 900144, "The request body must contain the following parameter: 'client_id'."},
		{"no secret", tenantID, with("client_secret", ""), 401, "invalid_client", 7000216, "'client_assertion', 'client_secret' or 'request' is required"},
		{"no scope", tenantID, with("scope", ""), 400, "invalid_request", 90014, "The required field 'scope' is missing from the credential."},
		{
			"delegated scope", "no-such-tenant", with("scope", "https://graph.microsoft.com/User.Read.All"), 400, "invalid_scope", 1002012,
			"The provided value for scope https://graph.microsoft.com/User.Read.All is not valid. Client credential flows must have a scope value with /.default",
		},
		{"only OpenID scopes", tenantID, with("scope", "openid profile"), 400, "invalid_scope", 1002012, "The provided value for scope openid profile is not valid."},
		{
			"two resources", tenantID, with("scope", "https://graph.microsoft.com/.default https://management.azure.com/.default"), 400, "invalid_scope", 70011,
			"The provided request must include a 'scope' input parameter. The provided value for the input parameter 'scope' is not valid. " +
				"The scope https://graph.microsoft.com/.default https://management.azure.com/.default is not valid.",
		},
		{
			"email scope", tenantID, with("scope", "https://graph.microsoft.com/.default email"), 400, "invalid_scope", 70011,
			"The provided request must include a 'scope' input parameter. The provided value for the input parameter 'scope' is not valid. " +
				"The scope https://graph.microsoft.com/.default email is not valid.",
		},
		{"unknown tenant", "no-such-tenant.onmicrosoft.com", grant(), 400, "invalid_request", 90002, "Tenant 'no-such-tenant.onmicrosoft.com' not found."},
		{
			"unknown client", tenantID, with("client_id", "11112222-bbbb-3333-cccc-4444dddd5555"), 400, "unauthorized_client", 700016,
			"Application with identifier '11112222-bbbb-3333-cccc-4444dddd5555' was not found in the directory 'Squall'.",
		},
		{
			"wrong secret", tenantID, with("client_secret", "wrong"), 401, "invalid_client", 7000215,
			"Invalid client secret provided. Ensure the secret being sent in the request is the client secret value, not the client secret ID, for a secret added to app '" + clientID + "'.",
		},
		{
			"another resource", tenantID, with("scope", "https://management.azure.com/.default"), 400, "invalid_resource", 500011,
			"The resource principal named https://management.azure.com was not found in the tenant named " + tenantID + ".",
		},
		{"a certificate", tenantID, with("client_assertion", "x"), 400, "invalid_request", 0, "squall: client assertions are not supported"},
		{"an unknown parameter", tenantID, with("resource", "https://graph.microsoft.com"), 400, "invalid_request", 0, "squall: the parameter resource is not supported"},
		{"the common tenant", "common", grant(), 400, "invalid_request", 0, "squall: the tenant common is not served"},
	} {
		rec := post(t, s, tc.tenant, tc.form, "client-request-id", "aaaa0000-bb11-2222-33cc-444444dddddd")
		var e oauthError
		if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
			t.Fatalf("%s: %v in %s", tc.name, err, rec.Body)
		}
		prefix := tc.description
		if tc.aadsts != 0 {
			prefix = "AADSTS" + strconv.Itoa(tc.aadsts) + ": " + prefix
		}
		if rec.Code != tc.status || e.Error != tc.code || !strings.HasPrefix(e.Description, prefix) {
			t.Errorf("%s = %d %s %q, want %d %s %q", tc.name, rec.Code, e.Error, e.Description, tc.status, tc.code, prefix)
		}
		wantCodes := []int{}
		if tc.aadsts != 0 {
			wantCodes = []int{tc.aadsts}
		}
		if !slices.Equal(e.Codes, wantCodes) || e.Timestamp != "2026-01-02 03:04:05Z" || e.CorrelationID != "aaaa0000-bb11-2222-33cc-444444dddddd" ||
			e.TraceID == "" || e.TraceID != rec.Header().Get("x-ms-request-id") ||
			!strings.HasSuffix(e.Description, " Trace ID: "+e.TraceID+" Correlation ID: "+e.CorrelationID+" Timestamp: 2026-01-02 03:04:05Z") {
			t.Errorf("%s: error body %+v", tc.name, e)
		}
	}
	if rec := post(t, s, tenantID, with("client_secret", "wrong")); !strings.Contains(rec.Body.String(), `"error_uri":"https://login.microsoftonline.com/error?code=7000215"`) {
		t.Errorf("a wrong secret's error = %s", rec.Body)
	}
}

func TestOpenIDConfiguration(t *testing.T) {
	s := graph.New(graph.WithDomains(graph.Domain{ID: "contoso.onmicrosoft.com", IsDefault: true, IsVerified: true}))
	srv := httptest.NewTLSServer(s.Authority())
	t.Cleanup(srv.Close)
	get := func(tenant string) (int, map[string]any) {
		resp, err := srv.Client().Get(srv.URL + "/" + tenant + "/v2.0/.well-known/openid-configuration")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, out
	}
	for _, tenant := range []string{tenantID, "contoso.onmicrosoft.com"} {
		code, doc := get(tenant)
		if code != http.StatusOK || doc["issuer"] != srv.URL+"/"+tenantID+"/v2.0" || doc["token_endpoint"] != srv.URL+"/"+tenantID+"/oauth2/v2.0/token" ||
			doc["authorization_endpoint"] != srv.URL+"/"+tenantID+"/oauth2/v2.0/authorize" {
			t.Errorf("metadata of %s = %d %v", tenant, code, doc)
		}
	}
	if code, doc := get("fabrikam.onmicrosoft.com"); code != http.StatusBadRequest || doc["error"] != "invalid_tenant" ||
		!strings.HasPrefix(doc["error_description"].(string), "AADSTS90002: Tenant 'fabrikam.onmicrosoft.com' not found.") {
		t.Errorf("metadata of an unknown tenant = %d %v", code, doc)
	}
	resp, err := srv.Client().Get(srv.URL + "/" + tenantID + "/oauth2/v2.0/token")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET of the token endpoint = %d", resp.StatusCode)
	}
}

func TestTokenCheck(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s := graph.New(graph.WithApplication(app), graph.WithTokenCheck(), graph.WithClock(func() time.Time { return now }))
	call := func(token string) (int, string) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1.0/organization", http.NoBody)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		var e struct {
			Error struct{ Code, Message string }
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		return rec.Code, e.Error.Message
	}
	token := issue(t, s)
	if code, msg := call(token); code != http.StatusOK {
		t.Fatalf("a token the authority issued = %d %s", code, msg)
	}
	parts := strings.Split(token, ".")
	noApp := base64.RawURLEncoding.EncodeToString([]byte(`{"aud":"https://graph.microsoft.com"}`))
	for _, tc := range []struct{ name, token, message string }{
		{"not a JWT", "token", "Protocol 'Bearer' failed to validate because The token could not be read."},
		{"no appid", parts[0] + "." + noApp + "." + parts[2], "NoAppIdInToken"},
		{"another server's", issue(t, graph.New(graph.WithApplication(app))), "Signing key is invalid."},
		{"altered", parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"appid":"`+clientID+`","exp":9999999999}`)) + "." + parts[2], "Signing key is invalid."},
	} {
		if code, msg := call(tc.token); code != http.StatusUnauthorized || msg != tc.message {
			t.Errorf("%s = %d %q", tc.name, code, msg)
		}
	}
	now = now.Add(3599 * time.Second)
	if code, msg := call(token); code != http.StatusUnauthorized || msg != "Lifetime validation failed, the token is expired." {
		t.Errorf("an expired token = %d %q", code, msg)
	}
	if code, _ := call(issue(t, s)); code != http.StatusOK {
		t.Errorf("a new token = %d", code)
	}

	unchecked := graph.New()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1.0/organization", http.NoBody)
	req.Header.Set("Authorization", "Bearer token")
	rec := httptest.NewRecorder()
	unchecked.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("any token without WithTokenCheck = %d %s", rec.Code, rec.Body)
	}
}

func TestTokenFaults(t *testing.T) {
	faults := fault.New().Add(
		fault.Rule{Method: "entra.token", Resource: clientID, Nth: 1, Fault: fault.Unavailable()},
		fault.Rule{Method: "entra.token", Resource: clientID, Nth: 2, Fault: fault.LoseResponse()},
	)
	s := graph.New(graph.WithApplication(app), graph.WithFaults(faults))
	rec := post(t, s, tenantID, grant())
	var e oauthError
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || rec.Code != http.StatusServiceUnavailable || e.Error != "temporarily_unavailable" || len(e.Codes) != 0 {
		t.Fatalf("an unavailable token request = %d %s", rec.Code, rec.Body)
	}
	srv := httptest.NewTLSServer(s.Authority())
	t.Cleanup(srv.Close)
	resp, err := srv.Client().PostForm(srv.URL+"/"+tenantID+"/oauth2/v2.0/token", grant())
	if err == nil {
		resp.Body.Close()
		t.Fatalf("a lost token response = %d", resp.StatusCode)
	}
	if rec := post(t, s, tenantID, grant()); rec.Code != http.StatusOK {
		t.Fatalf("a token after the faults = %d %s", rec.Code, rec.Body)
	}
}

func TestApplicationsAreChecked(t *testing.T) {
	for _, tc := range []struct {
		name string
		app  graph.Application
	}{
		{"a client ID that is not a GUID", graph.Application{ClientID: "client", Secret: secret}},
		{"no secret", graph.Application{ClientID: clientID}},
		{"an object ID that is not a GUID", graph.Application{ClientID: clientID, Secret: secret, ObjectID: "sp"}},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("New with %s did not panic", tc.name)
				}
			}()
			graph.New(graph.WithApplication(tc.app))
		}()
	}
}
