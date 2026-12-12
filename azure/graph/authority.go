package graph

import (
	"cmp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	graphResource = "https://graph.microsoft.com"
	graphAppID    = "00000003-0000-0000-c000-000000000000"
	tokenLifetime = 3599
)

// jwtHeader is every token's header, encoded.
var jwtHeader = base64.RawURLEncoding.EncodeToString([]byte(`{"typ":"JWT","alg":"HS256"}`))

// Application is a client application registered in the directory, which
// gets app-only tokens for Microsoft Graph from [Server.Authority] with the
// client credentials grant.
type Application struct {
	// ClientID is the application (client) ID, a GUID.
	ClientID string
	// Secret is the value of the application's client secret.
	Secret string
	// ObjectID is the object ID of the application's service principal in
	// the tenant, which its tokens carry as oid and sub. It defaults to one
	// derived from ClientID.
	ObjectID string
}

// WithApplication registers app in the directory, so that it can get tokens
// from [Server.Authority]. [New] panics if app's ClientID, or an ObjectID it
// sets, is not a GUID, or it has no Secret.
func WithApplication(app Application) Option {
	return func(s *Server) { s.apps[strings.ToLower(app.ClientID)] = app }
}

// WithTokenCheck makes the server accept only bearer tokens its
// [Server.Authority] issued that are valid on the server's clock, and refuse
// any other with 401 InvalidAuthenticationToken, as Graph refuses a token it
// cannot validate. Without it any bearer token is accepted.
func WithTokenCheck() Option {
	return func(s *Server) { s.checkTokens = true }
}

// checkApplications fills in the applications' defaults and panics on one
// that is not valid.
func (s *Server) checkApplications() {
	for _, k := range slices.Sorted(maps.Keys(s.apps)) {
		app := s.apps[k]
		switch {
		case !isGUID(app.ClientID):
			panic("squall: application " + app.ClientID + ": the client ID is not a GUID")
		case app.Secret == "":
			panic("squall: application " + app.ClientID + " has no secret")
		case app.ObjectID == "":
			sum := sha256.Sum256([]byte("servicePrincipal\x00" + k))
			b := hex.EncodeToString(sum[:16])
			app.ObjectID = b[:8] + "-" + b[8:12] + "-" + b[12:16] + "-" + b[16:20] + "-" + b[20:]
		case !isGUID(app.ObjectID):
			panic("squall: application " + app.ClientID + ": the object ID is not a GUID")
		}
		s.apps[k] = app
	}
}

func isGUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

// Authority returns the Microsoft Entra authority host for the directory,
// login.microsoftonline.com, as an [http.Handler] to serve with
// [net/http/httptest.NewTLSServer]. It issues Microsoft Graph tokens to the
// applications [WithApplication] registers, and serves the tenant's OpenID
// Connect metadata, which azidentity reads first.
func (s *Server) Authority() http.Handler { return http.HandlerFunc(s.serveAuthority) }

// trace identifies one authority request, as Entra's errors report it.
type trace struct {
	id, correlation string
	at              time.Time
}

// oauthError is an error in the shape Microsoft Entra answers token requests with.
type oauthError struct {
	status int
	code   string
	// aadsts is the AADSTS error code, or 0 for one squall makes.
	aadsts  int
	message string
}

// errorURIs are the codes for which Entra's errors link to its error lookup page.
var errorURIs = []int{7000215, 7000216, 90002, 90014, 900144, 500011}

func (s *Server) serveAuthority(w http.ResponseWriter, r *http.Request) {
	n := s.requests.Add(1)
	tr := trace{id: fmt.Sprintf("%08x-0000-4000-8000-%012x", n>>48, n&(1<<48-1)), at: s.now()}
	tr.correlation = r.Header.Get("client-request-id")
	if !isGUID(tr.correlation) {
		tr.correlation = fmt.Sprintf("%08x-0000-4000-9000-%012x", n>>48, n&(1<<48-1))
	}
	w.Header().Set("x-ms-request-id", tr.id)
	tenant, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case len(r.URL.Query()) > 0:
		writeOAuthError(w, tr, &oauthError{status: http.StatusBadRequest, code: "invalid_request", message: "squall: query parameters are not supported"})
	case r.Method == http.MethodGet && rest == "v2.0/.well-known/openid-configuration":
		s.openIDConfiguration(w, r, tr, tenant)
	case r.Method == http.MethodPost && rest == "oauth2/v2.0/token":
		s.token(w, r, tr, tenant)
	default:
		writeOAuthError(w, tr, &oauthError{status: http.StatusNotFound, code: "invalid_request", message: fmt.Sprintf("squall: %s %s is not served", r.Method, r.URL.Path)})
	}
}

func (s *Server) openIDConfiguration(w http.ResponseWriter, r *http.Request, tr trace, tenant string) {
	s.mu.Lock()
	tid, err := s.tenantID(tenant)
	s.mu.Unlock()
	if err != nil {
		if err.aadsts == 90002 {
			err.code = "invalid_tenant"
		}
		writeOAuthError(w, tr, err)
		return
	}
	base := scheme(r) + "://" + r.Host + "/" + tid
	writeJSON(w, http.StatusOK, map[string]any{
		"token_endpoint":                        base + "/oauth2/v2.0/token",
		"token_endpoint_auth_methods_supported": []string{"client_secret_post", "client_secret_basic"},
		"issuer":                                base + "/v2.0",
		"authorization_endpoint":                base + "/oauth2/v2.0/authorize",
	})
}

// tenantID returns the ID of the tenant named, by ID or a verified domain.
// The caller holds s.mu.
func (s *Server) tenantID(name string) (string, *oauthError) {
	switch strings.ToLower(name) {
	case "common", "organizations", "consumers":
		return "", &oauthError{status: http.StatusBadRequest, code: "invalid_request", message: "squall: the tenant " + name + " is not served; name the tenant by its ID or a verified domain"}
	}
	if strings.EqualFold(name, s.org.ID) || slices.ContainsFunc(s.domains, func(d Domain) bool { return d.IsVerified && strings.EqualFold(d.ID, name) }) {
		return s.org.ID, nil
	}
	return "", &oauthError{
		status: http.StatusBadRequest, code: "invalid_request", aadsts: 90002,
		message: fmt.Sprintf("Tenant '%s' not found. Check to make sure you have the correct tenant ID and are signing into the correct cloud. "+
			"Check with your subscription administrator, this may happen if there are no active subscriptions for the tenant.", name),
	}
}

// tokenRequest is a client credentials grant the server can read.
type tokenRequest struct {
	clientID, secret, resource string
}

// tokenParams are the form parameters a token request may send; claims, the
// client's capabilities, is accepted and ignored.
var tokenParams = []string{"grant_type", "client_id", "client_secret", "scope", "claims"}

// oidcScopes are the scopes MSAL adds to every request, which a client
// credentials grant ignores.
var oidcScopes = []string{"openid", "profile", "offline_access"}

func (s *Server) token(w http.ResponseWriter, r *http.Request, tr trace, tenant string) {
	w.Header().Set("Cache-Control", "no-store, no-cache")
	w.Header().Set("Pragma", "no-cache")
	req, err := readTokenRequest(w, r)
	if err != nil {
		writeOAuthError(w, tr, err)
		return
	}
	f, _ := s.faults.Decide(fault.Call{Method: "entra.token", Resource: req.clientID})
	reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation
	stub.Serve(w, r, f, reject, "application/json", func() { writeOAuthError(w, tr, tokenFaultError(f)) }, func() (func(), bool) {
		body, err := s.issue(tenant, req)
		if err != nil {
			return func() { writeOAuthError(w, tr, err) }, false
		}
		return func() { writeJSON(w, http.StatusOK, body) }, true
	})
}

// readTokenRequest reads a token request and checks what Entra checks before
// it looks up the tenant, in the order it checks them.
func readTokenRequest(w http.ResponseWriter, r *http.Request) (*tokenRequest, *oauthError) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		return nil, &oauthError{status: http.StatusBadRequest, code: "invalid_request", message: "squall: reading the request body: " + err.Error()}
	}
	form := r.PostForm
	for _, k := range slices.Sorted(maps.Keys(form)) {
		switch {
		case k == "client_assertion" || k == "client_assertion_type":
			return nil, &oauthError{status: http.StatusBadRequest, code: "invalid_request", message: "squall: client assertions are not supported"}
		case !slices.Contains(tokenParams, k):
			return nil, &oauthError{status: http.StatusBadRequest, code: "invalid_request", message: "squall: the parameter " + k + " is not supported"}
		case len(form[k]) > 1:
			return nil, &oauthError{status: http.StatusBadRequest, code: "invalid_request", message: "squall: the parameter " + k + " is given more than once"}
		}
	}
	grant := form.Get("grant_type")
	if grant == "" {
		return nil, missingParameter("grant_type")
	}
	if grant != "client_credentials" {
		return nil, &oauthError{status: http.StatusBadRequest, code: "unsupported_grant_type", aadsts: 70003, message: fmt.Sprintf("The app requested an unsupported grant type '%s'.", grant)}
	}
	req := &tokenRequest{clientID: form.Get("client_id"), secret: form.Get("client_secret")}
	if user, password, ok := r.BasicAuth(); ok {
		id, err1 := url.QueryUnescape(user)
		secret, err2 := url.QueryUnescape(password)
		switch {
		case err1 != nil || err2 != nil:
			return nil, &oauthError{status: http.StatusBadRequest, code: "invalid_request", message: "squall: the Authorization header's credentials are not form-encoded"}
		case form.Has("client_secret") || req.clientID != "" && req.clientID != id:
			return nil, &oauthError{status: http.StatusBadRequest, code: "invalid_request", message: "squall: the client authenticates both in the Authorization header and in the body"}
		}
		req.clientID, req.secret = id, secret
	}
	if req.clientID == "" {
		return nil, missingParameter("client_id")
	}
	if req.secret == "" {
		return nil, &oauthError{
			status: http.StatusUnauthorized, code: "invalid_client", aadsts: 7000216,
			message: "'client_assertion', 'client_secret' or 'request' is required for the 'client_credentials' grant type.",
		}
	}
	scope := form.Get("scope")
	if scope == "" {
		return nil, &oauthError{
			status: http.StatusBadRequest, code: "invalid_request", aadsts: 90014,
			message: "The required field 'scope' is missing from the credential. Ensure that you have all the necessary parameters for the login request.",
		}
	}
	var scopes []string
	for sc := range strings.FieldsSeq(scope) {
		if !slices.Contains(oidcScopes, sc) {
			scopes = append(scopes, sc)
		}
	}
	if len(scopes) > 1 {
		return nil, &oauthError{
			status: http.StatusBadRequest, code: "invalid_scope", aadsts: 70011,
			message: fmt.Sprintf("The provided request must include a 'scope' input parameter. The provided value for the input parameter 'scope' is not valid. The scope %s is not valid.", scope),
		}
	}
	var ok bool
	if len(scopes) == 1 {
		req.resource, ok = strings.CutSuffix(scopes[0], "/.default")
	}
	if !ok {
		return nil, &oauthError{
			status: http.StatusBadRequest, code: "invalid_scope", aadsts: 1002012,
			message: fmt.Sprintf("The provided value for scope %s is not valid. Client credential flows must have a scope value with /.default suffixed to the resource identifier (application ID URI).", scope),
		}
	}
	return req, nil
}

func missingParameter(name string) *oauthError {
	return &oauthError{status: http.StatusBadRequest, code: "invalid_request", aadsts: 900144, message: fmt.Sprintf("The request body must contain the following parameter: '%s'.", name)}
}

// claims are those of a v1.0 app-only access token for Microsoft Graph.
type claims struct {
	Aud      string   `json:"aud"`
	Iss      string   `json:"iss"`
	Iat      int64    `json:"iat"`
	Nbf      int64    `json:"nbf"`
	Exp      int64    `json:"exp"`
	AppID    string   `json:"appid"`
	AppIDACR string   `json:"appidacr"`
	IDP      string   `json:"idp"`
	IDType   string   `json:"idtyp"`
	OID      string   `json:"oid"`
	Roles    []string `json:"roles,omitempty"`
	Sub      string   `json:"sub"`
	TID      string   `json:"tid"`
	UTI      string   `json:"uti"`
	Ver      string   `json:"ver"`
}

// issue checks req against the directory and returns the token response.
func (s *Server) issue(tenant string, req *tokenRequest) (map[string]any, *oauthError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tid, err := s.tenantID(tenant)
	if err != nil {
		return nil, err
	}
	app, ok := s.apps[strings.ToLower(req.clientID)]
	if !ok {
		return nil, &oauthError{
			status: http.StatusBadRequest, code: "unauthorized_client", aadsts: 700016,
			message: fmt.Sprintf("Application with identifier '%s' was not found in the directory '%s'. This can happen if the application has not been installed "+
				"by the administrator of the tenant or consented to by any user in the tenant. You may have sent your authentication request to the wrong tenant.",
				req.clientID, s.org.DisplayName),
		}
	}
	if req.secret != app.Secret {
		return nil, &oauthError{
			status: http.StatusUnauthorized, code: "invalid_client", aadsts: 7000215,
			message: fmt.Sprintf("Invalid client secret provided. Ensure the secret being sent in the request is the client secret value, not the client secret ID, "+
				"for a secret added to app '%s'.", req.clientID),
		}
	}
	var aud string
	switch strings.ToLower(strings.TrimSuffix(req.resource, "/")) {
	case graphResource:
		aud = graphResource
	case graphAppID:
		aud = graphAppID
	default:
		return nil, &oauthError{
			status: http.StatusBadRequest, code: "invalid_resource", aadsts: 500011,
			message: fmt.Sprintf("The resource principal named %s was not found in the tenant named %s. This can happen if the application has not been installed "+
				"by the administrator of the tenant or consented to by any user in the tenant. You might have sent your authentication request to the wrong tenant.",
				req.resource, tid),
		}
	}
	now := s.now().Unix()
	issuer := "https://sts.windows.net/" + tid + "/"
	token := s.sign(claims{
		Aud: aud, Iss: issuer, Iat: now, Nbf: now, Exp: now + tokenLifetime, AppID: app.ClientID, AppIDACR: "1", IDP: issuer,
		IDType: "app", OID: app.ObjectID, Roles: s.roles(), Sub: app.ObjectID, TID: tid, UTI: rand.Text(), Ver: "1.0",
	})
	return map[string]any{"token_type": "Bearer", "expires_in": tokenLifetime, "ext_expires_in": tokenLifetime, "access_token": token}, nil
}

// roles returns the Graph application permissions the policy grants: those it
// grants by name, in order, and then those the server checks that a wildcard
// grant covers, which without a policy is all of them.
func (s *Server) roles() []string {
	var out []string
	add := func(p string) {
		if !slices.ContainsFunc(out, func(r string) bool { return strings.EqualFold(r, p) }) {
			out = append(out, p)
		}
	}
	for _, p := range s.policy.Permissions() {
		if !strings.Contains(p, "*") {
			add(p)
		}
	}
	var checked []string
	for _, rt := range s.routes() {
		checked = append(checked, strings.Split(rt.needs, "|")...)
	}
	slices.Sort(checked)
	for _, p := range slices.Compact(checked) {
		if s.policy.Grants(p) {
			add(p)
		}
	}
	return out
}

func (s *Server) sign(c claims) string {
	payload, _ := json.Marshal(c)
	unsigned := jwtHeader + "." + base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(unsigned))
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// checkToken returns why Graph refuses token, or "" if the server issued it
// and it is valid now, in the order Graph checks.
func (s *Server) checkToken(token string) string {
	parts := strings.Split(token, ".")
	var c claims
	header, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	if len(parts) != 3 || err1 != nil || !json.Valid(header) || decodeSegment(parts[1], &c) != nil {
		return "Protocol 'Bearer' failed to validate because The token could not be read."
	}
	if c.AppID == "" {
		return "NoAppIdInToken"
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if sig, err := base64.RawURLEncoding.DecodeString(parts[2]); err != nil || !hmac.Equal(sig, mac.Sum(nil)) {
		return "Signing key is invalid."
	}
	now := s.now().Unix()
	if now >= c.Exp {
		return "Lifetime validation failed, the token is expired."
	}
	if now < c.Nbf {
		return "Lifetime validation failed, the token is not yet valid."
	}
	return ""
}

func decodeSegment(seg string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// tokenFaultError is the error a rejected token request answers: the fault's
// Reason, or the OAuth error its status means.
func tokenFaultError(f fault.Fault) *oauthError {
	status := cmp.Or(f.Status, http.StatusServiceUnavailable)
	code := f.Reason
	if code == "" || code == "backendError" || code == "rateLimitExceeded" {
		switch {
		case status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable:
			code = "temporarily_unavailable"
		case status >= http.StatusInternalServerError:
			code = "server_error"
		default:
			code = "invalid_request"
		}
	}
	return &oauthError{status: status, code: code, message: f.ErrorMessage()}
}

func writeOAuthError(w http.ResponseWriter, tr trace, e *oauthError) {
	at := tr.at.UTC().Format("2006-01-02 15:04:05Z")
	body := struct {
		Error         string `json:"error"`
		Description   string `json:"error_description"`
		Codes         []int  `json:"error_codes"`
		Timestamp     string `json:"timestamp"`
		TraceID       string `json:"trace_id"`
		CorrelationID string `json:"correlation_id"`
		URI           string `json:"error_uri,omitzero"`
	}{Error: e.code, Description: e.message, Codes: []int{}, Timestamp: at, TraceID: tr.id, CorrelationID: tr.correlation}
	if e.aadsts != 0 {
		body.Description = "AADSTS" + strconv.Itoa(e.aadsts) + ": " + body.Description
		body.Codes = []int{e.aadsts}
	}
	if slices.Contains(errorURIs, e.aadsts) {
		body.URI = "https://login.microsoftonline.com/error?code=" + strconv.Itoa(e.aadsts)
	}
	body.Description += " Trace ID: " + tr.id + " Correlation ID: " + tr.correlation + " Timestamp: " + at
	writeJSON(w, e.status, body)
}
