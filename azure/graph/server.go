// Package graph is a stand-in for the Microsoft Graph API, for testing code
// that calls it through the official Microsoft Graph SDK for Go.
//
// [Server] is an [http.Handler] that keeps a directory's users in memory and
// answers the v1.0 REST calls the SDK makes, at /v1.0 under the server's URL.
// Serve it with [net/http/httptest] and point a client at it by setting its
// request adapter's base URL to the server's URL with /v1.0 added, with an
// authentication provider that sends any bearer token, or one that gets its
// tokens with azidentity from [Server.Authority]. A [fault.Injector]
// makes chosen calls fail, including after they took effect, so tests can
// check that code which retries converges.
//
// It covers the organization (list, as [WithOrganization] sets it), domains
// (list, as [WithDomains] sets them), users (create, get by ID or user
// principal name, and delete) and deleted users (permanently delete), and
// [Server.Authority] issues Graph tokens to the applications
// [WithApplication] registers. Other calls answer 404. Where it differs from
// Microsoft Graph:
//
//   - The bearer token is not checked unless [WithTokenCheck] is given; a
//     call without one fails with 401 InvalidAuthenticationToken and the
//     message Graph answers, "Access token is empty.". Query parameters such as
//     $select and $filter are not supported and fail with 400. Request
//     bodies may be gzip-encoded, as the SDK sends them by default.
//   - A new user needs accountEnabled, displayName, mailNickname,
//     passwordProfile with a password, and userPrincipalName, which Graph
//     documents as required. Its user principal name must be alias@domain for
//     a verified domain of the directory's, with an alias of the characters
//     Microsoft Entra allows (A-Z, a-z, 0-9 and ' . - _ ! # ^ ~), and no other
//     user may hold it; its password must be 8 to 256 characters, of at least
//     three of lower case letters, upper case letters, digits and symbols. A
//     user that breaks one of those rules fails with 400 and the message
//     Microsoft Entra documents for it; the code, Request_BadRequest, is
//     inferred, as is the answer to a user missing a required property.
//     Members other than those, @odata.type and the user's other basic
//     profile properties fail with 400.
//   - Users show the properties Graph returns by default. Deleting one keeps
//     it among the deleted users, as Microsoft Entra keeps a deleted user for
//     30 days, which [Server.DeletedUsers] lists; a deleted user is not
//     served, and its user principal name is free again, where Microsoft
//     Entra may hold it until the user is gone for good. Request headers such
//     as Prefer and ConsistencyLevel are ignored.
//   - DELETE /directory/deletedItems/{id} permanently deletes a deleted user,
//     answering 204 as Graph documents, which [Server.PurgedUsers] then lists
//     instead of [Server.DeletedUsers]. An ID that is not a deleted user's,
//     including a user that is not deleted, fails with 404
//     Request_ResourceNotFound, the status and code recorded for the call; the
//     message is the one Graph answers for a missing user, which for this
//     call is inferred. Deleted users are not purged on their own after 30
//     days, and other deleted object types are not served.
//   - A directory's initial domain, which domains and the organization's
//     verified domains show with isInitial, is its onmicrosoft.com domain, as
//     Microsoft Entra documents, whichever domain is the default; that it is
//     the first such domain [WithDomains] sets is inferred.
//   - The organization is the one [WithOrganization] describes, with the
//     verified domains [WithDomains] sets. A tenant lists exactly one
//     organization, as Graph lists it. Its countryLetterCode and
//     defaultUsageLocation may be null, as Graph allows, for a tenant set up
//     without them; country, state and city are always null. It shows the members Graph's
//     example of the call shows, with empty plans and notification lists;
//     each verified domain's capabilities, "Email, OfficeCommunicationsOnline"
//     as in that example, and type Managed are inferred.
//
// [WithPolicy] grants the caller a set of Microsoft Graph application
// permissions and refuses a call that needs one it lacks with 403
// Authorization_RequestDenied, before any fault. Each call needs one of the
// permissions Graph documents for it: listing domains Domain.Read.All,
// Domain.ReadWrite.All or Directory.Read.All; creating a user User.Create,
// User.ReadWrite.All or Directory.ReadWrite.All; reading one User.Read.All,
// User.ReadWrite.All, Directory.Read.All or Directory.ReadWrite.All; and
// deleting one User.ReadWrite.All; permanently deleting a deleted user
// User.DeleteRestore.All, the only permission Graph lists for it
// (Directory.ReadWrite.All is documented as not allowing user deletion); and
// reading the organization Organization.Read.All, Directory.Read.All,
// Organization.ReadWrite.All or Directory.ReadWrite.All.
//
// [Server.Authority] stands in for the Microsoft Entra authority host,
// login.microsoftonline.com. It serves the OAuth 2.0 client credentials grant
// with a client secret, POST /{tenant}/oauth2/v2.0/token, and the tenant's
// OpenID Connect metadata, GET /{tenant}/v2.0/.well-known/openid-configuration,
// which MSAL reads first; other calls answer 404. azidentity takes only an
// https authority, so serve it with [net/http/httptest.NewTLSServer] and give
// azidentity.NewClientSecretCredential a cloud configuration whose
// ActiveDirectoryAuthorityHost is the server's URL, the server's client as its
// transport, and DisableInstanceDiscovery, without which MSAL asks
// login.microsoftonline.com about the host. Where it differs from Microsoft
// Entra ID:
//
//   - The tenant is the organization [WithOrganization] describes, named by
//     its ID or a verified domain. The metadata names the issuer and the
//     token and authorization endpoints under the tenant's ID, as Microsoft
//     Entra does, and the two ways to send a secret; it lists no signing keys,
//     and the authorization endpoint is not served. Another tenant fails with
//     400 AADSTS90002, invalid_tenant from the metadata and invalid_request
//     from the token endpoint; common, organizations and consumers are not
//     served (400).
//   - A token request is checked in the order Microsoft Entra checks it, with
//     its statuses, codes and messages: a missing grant_type or client_id
//     fails with 400 invalid_request AADSTS900144, a grant other than
//     client_credentials with 400 unsupported_grant_type AADSTS70003, a
//     missing secret with 401 invalid_client AADSTS7000216, a missing scope
//     with 400 invalid_request AADSTS90014, a scope that is not a resource's
//     /.default with 400 invalid_scope AADSTS1002012, and scopes for more than
//     one resource with 400 invalid_scope AADSTS70011 (openid, profile and
//     offline_access, which MSAL adds, are ignored). Then an unknown tenant
//     fails, an unknown client with 400 unauthorized_client AADSTS700016
//     naming the organization's display name as the directory, a wrong secret
//     with 401 invalid_client AADSTS7000215, and a resource other than
//     Microsoft Graph (https://graph.microsoft.com or its app ID) with 400
//     invalid_resource AADSTS500011, even one Microsoft Entra issues tokens
//     for, such as Azure Resource Manager. The order of those last three is
//     inferred.
//   - Errors have the body Microsoft documents: error, error_description,
//     error_codes, timestamp, trace_id, which the x-ms-request-id header
//     repeats, correlation_id, the client-request-id the client sent or else a
//     new one, and error_uri for the codes Microsoft Entra links to its error
//     lookup. Timestamps are on the server's clock.
//   - The secret may be sent in the body or with HTTP Basic authentication,
//     as Microsoft documents. Certificates and federated credentials
//     (client_assertion), query parameters, and form parameters other than
//     grant_type, client_id, client_secret, scope and claims fail with 400.
//     claims, the client capabilities azidentity sends for continuous access
//     evaluation, changes nothing.
//   - A token is a JWT with the claims of a v1.0 app-only token for Graph:
//     aud (https://graph.microsoft.com, or Graph's app ID when the scope named
//     it so), iss and idp (https://sts.windows.net/{tenant ID}/), iat, nbf,
//     exp, appid, appidacr (1, for a client secret), idtyp (app), oid and sub
//     (the application's ObjectID), roles, tid, uti and ver (1.0); that Graph
//     gets v1.0 tokens is inferred. It lasts 3599 seconds on the server's
//     clock, the expires_in of Microsoft's example, which expires_in and
//     ext_expires_in report.
//   - roles are the Graph application permissions [WithPolicy] grants, so a
//     client that reads them sees what the server lets it do: each
//     permission granted by name, in order, then each permission a call here
//     needs that a wildcard grant covers, which without a policy is all of
//     them. A token with none has no roles claim, as Microsoft Entra leaves it
//     out. Every application gets the same roles, and getting a token needs no
//     permission, so the policy records nothing for it.
//   - Microsoft signs Graph's tokens with RS256 in a format only Graph can
//     validate, and tells clients to treat access tokens as opaque. squall
//     signs them with HS256 and a key each server makes at random, so they
//     parse as JWTs but only the server that issued them can verify them.
//
// [WithTokenCheck] makes Graph calls accept only tokens the server's
// authority issued, and refuse others with 401 InvalidAuthenticationToken and
// Graph's messages: "Protocol 'Bearer' failed to validate because The token
// could not be read." for one that is not a JWT, NoAppIdInToken for one
// without appid, "Signing key is invalid." for one the authority did not sign,
// and "Lifetime validation failed, the token is expired." for one past its exp
// on the server's clock. The message for one before its nbf is inferred.
//
// Fault method names are "graph." and the operation, such as
// "graph.users.create", "graph.users.get", "graph.users.delete" and
// "graph.domains.list", "graph.deletedItems.delete" and
// "graph.organization.list". A call's resource is its path after /v1.0, such as
// "/users" or "/users/{id}". Graph has no long-running operations, so
// [fault.ModeFailOperation] fails a call as [fault.ModeReject] does. A
// fault's Reason is the error code, except that the fault package's generic
// reasons become the status's name, such as ServiceUnavailable. A token
// request's method name is "entra.token" and its resource the client ID; a
// rejected one fails with the fault's status and, as its error, the fault's
// Reason, or temporarily_unavailable for 429 and 503, server_error for
// another 5xx and invalid_request otherwise, with no AADSTS code.
//
// A lost response breaks the connection before the response header is
// complete, whatever the method, so the client gets an error rather than an
// answer even if it ignores the body. Over HTTP/2 it resets the stream.
// Middleware that wraps the ResponseWriter must let [http.ResponseController]
// reach the connection with an Unwrap method; otherwise the connection closes
// with nothing written, and the client may silently retry an idempotent call
// on a reused connection, applying it twice. Given a ResponseWriter with no
// connection to break, such as the [net/http/httptest.ResponseRecorder] an
// in-process transport uses, ServeHTTP panics with [http.ErrAbortHandler]
// after the call took effect; the transport should recover it and return a
// transport error.
package graph

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	version = "/v1.0"
	maxBody = 1 << 20
)

// Domain is a domain of the directory's.
type Domain struct {
	// ID is the domain's name, such as contoso.com.
	ID                    string
	IsDefault, IsVerified bool
}

// User is a snapshot of a user the server holds.
type User struct {
	ID, UserPrincipalName, DisplayName, MailNickname string
	AccountEnabled                                   bool
	Created                                          time.Time
	// Deleted is when the user was deleted, or zero.
	Deleted time.Time
	// Purged is when the deleted user was permanently deleted, or zero.
	Purged time.Time
}

// Organization is the directory's tenant, as GET /organization lists it.
type Organization struct {
	// ID is the tenant ID.
	ID, DisplayName string
	// CountryLetterCode is the tenant's country, such as US.
	CountryLetterCode string
	// DefaultUsageLocation is the usage location new users get, such as US.
	DefaultUsageLocation string
	// NoCountry leaves the tenant without a country, so countryLetterCode is
	// null, as Graph shows a tenant that never set one.
	NoCountry bool
	// NoDefaultUsageLocation leaves the tenant without a default usage
	// location, so defaultUsageLocation is null.
	NoDefaultUsageLocation bool
}

// Server is a stand-in for Microsoft Graph. Create one with [New]. It is
// safe for concurrent use.
type Server struct {
	faults      *fault.Injector
	policy      *access.Policy
	now         func() time.Time
	apps        map[string]Application
	checkTokens bool
	// key signs the tokens the authority issues.
	key      []byte
	requests atomic.Uint64

	mu      sync.Mutex
	seq     uint64
	org     Organization
	created time.Time
	domains []Domain
	users   map[string]*User
	deleted []*User
	purged  []*User
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithPolicy makes the server refuse calls that need a permission p lacks,
// as Microsoft Graph refuses them, and records what each call needed.
// Without it every call is allowed.
func WithPolicy(p *access.Policy) Option {
	return func(s *Server) { s.policy = p }
}

// WithClock sets the clock for creation and deletion times. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// WithDomains sets the directory's domains. The default is one verified,
// default domain, squall.onmicrosoft.com.
func WithDomains(domains ...Domain) Option {
	return func(s *Server) { s.domains = slices.Clone(domains) }
}

// WithOrganization sets the directory's organization. A field left empty
// keeps its default: the tenant ID 00000000-0000-0000-0000-000000000001, the
// display name Squall, and US as the country and default usage location;
// NoCountry and NoDefaultUsageLocation leave those out instead.
func WithOrganization(org Organization) Option {
	return func(s *Server) {
		s.org = Organization{
			ID: cmp.Or(org.ID, s.org.ID), DisplayName: cmp.Or(org.DisplayName, s.org.DisplayName),
			CountryLetterCode:    cmp.Or(org.CountryLetterCode, s.org.CountryLetterCode),
			DefaultUsageLocation: cmp.Or(org.DefaultUsageLocation, s.org.DefaultUsageLocation),
			NoCountry:            org.NoCountry, NoDefaultUsageLocation: org.NoDefaultUsageLocation,
		}
	}
}

// New returns a directory with no users.
func New(opts ...Option) *Server {
	s := &Server{
		now:     time.Now,
		apps:    map[string]Application{},
		key:     []byte(rand.Text()),
		users:   map[string]*User{},
		domains: []Domain{{ID: "squall.onmicrosoft.com", IsDefault: true, IsVerified: true}},
		org: Organization{
			ID: "00000000-0000-0000-0000-000000000001", DisplayName: "Squall", CountryLetterCode: "US", DefaultUsageLocation: "US",
		},
	}
	for _, opt := range opts {
		opt(s)
	}
	s.checkApplications()
	s.created = s.now()
	return s
}

type route struct {
	method, pattern, name string
	// needs is the permissions the call needs one of.
	needs string
	h     func(c *call) (*reply, *apiError)
}

func (s *Server) routes() []route {
	return []route{
		{"GET", "/domains", "domains.list", "Domain.Read.All|Domain.ReadWrite.All|Directory.Read.All", s.listDomains},
		{"POST", "/users", "users.create", "User.Create|User.ReadWrite.All|Directory.ReadWrite.All", s.createUser},
		{"GET", "/users/{id}", "users.get", "User.Read.All|User.ReadWrite.All|Directory.Read.All|Directory.ReadWrite.All", s.getUser},
		{"DELETE", "/users/{id}", "users.delete", "User.ReadWrite.All", s.deleteUser},
		{"DELETE", "/directory/deletedItems/{id}", "deletedItems.delete", "User.DeleteRestore.All", s.purgeUser},
		{"GET", "/organization", "organization.list", "Organization.Read.All|Directory.Read.All|Organization.ReadWrite.All|Directory.ReadWrite.All", s.listOrganization},
	}
}

type call struct {
	r    *http.Request
	path string
	id   string
}

type reply struct {
	status int
	body   any
}

// match finds the route for method and path, with the value of its {id}.
func (s *Server) match(method, path string) (*route, string) {
	for _, rt := range s.routes() {
		if rt.method != method {
			continue
		}
		prefix, wild := strings.CutSuffix(rt.pattern, "/{id}")
		if !wild && strings.EqualFold(path, prefix) {
			return &rt, ""
		}
		if id, ok := strings.CutPrefix(path, prefix+"/"); wild && ok && id != "" && !strings.Contains(id, "/") {
			return &rt, id
		}
	}
	return nil, ""
}

// ServeHTTP answers a Microsoft Graph REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		writeError(w, &apiError{Status: http.StatusUnauthorized, Code: "InvalidAuthenticationToken", Message: "Access token is empty."})
		return
	}
	if s.checkTokens {
		if msg := s.checkToken(token); msg != "" {
			writeError(w, &apiError{Status: http.StatusUnauthorized, Code: "InvalidAuthenticationToken", Message: msg})
			return
		}
	}
	path, ok := strings.CutPrefix(r.URL.Path, version)
	rt, id := s.match(r.Method, path)
	if !ok || rt == nil {
		writeError(w, &apiError{Status: http.StatusNotFound, Code: "NotFound", Message: fmt.Sprintf("squall: %s %s is not served", r.Method, r.URL.Path)})
		return
	}
	if len(r.URL.Query()) > 0 {
		writeError(w, badRequest("squall: query parameters are not supported"))
		return
	}
	if s.policy.Check(access.Call{Method: "graph." + rt.name, Resource: path, Needs: []string{rt.needs}}) != nil {
		writeError(w, &apiError{Status: http.StatusForbidden, Code: "Authorization_RequestDenied", Message: "Insufficient privileges to complete the operation."})
		return
	}
	f, _ := s.faults.Decide(fault.Call{Method: "graph." + rt.name, Resource: path})
	reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation
	stub.Serve(w, r, f, reject, "application/json", func() { writeError(w, faultError(f)) }, func() (func(), bool) {
		rep, err := rt.h(&call{r: r, path: path, id: id})
		if err != nil {
			return func() { writeError(w, err) }, false
		}
		return func() { writeJSON(w, rep.status, rep.body) }, true
	})
}

func (s *Server) listDomains(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value := make([]map[string]any, 0, len(s.domains))
	initial := s.initialDomain()
	for _, d := range s.domains {
		value = append(value, map[string]any{
			"id": d.ID, "isDefault": d.IsDefault, "isVerified": d.IsVerified, "isInitial": d.ID == initial, "isRoot": true,
			"isAdminManaged": true, "authenticationType": "Managed", "availabilityStatus": nil, "supportedServices": []string{},
		})
	}
	return &reply{status: http.StatusOK, body: map[string]any{"@odata.context": context(c, "domains"), "value": value}}, nil
}

// initialDomain returns the directory's initial domain, its first
// onmicrosoft.com domain, or "" when it has none. The caller holds s.mu.
func (s *Server) initialDomain() string {
	for _, d := range s.domains {
		if strings.HasSuffix(strings.ToLower(d.ID), ".onmicrosoft.com") {
			return d.ID
		}
	}
	return ""
}

// userMembers are the user members a create may set: those it needs, and the
// basic profile properties.
var userMembers = []string{
	"@odata.type", "accountEnabled", "displayName", "mailNickname", "passwordProfile", "userPrincipalName",
	"givenName", "surname", "jobTitle", "mail", "mobilePhone", "officeLocation", "preferredLanguage", "businessPhones", "usageLocation",
}

func (s *Server) createUser(c *call) (*reply, *apiError) {
	body, err := readBody(c.r)
	if err != nil {
		return nil, badRequest("squall: reading the request body: %v", err)
	}
	var in map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&in); err != nil || in == nil {
		return nil, badRequest("squall: the request body must be a JSON object")
	}
	for _, k := range slices.Sorted(maps.Keys(in)) {
		if !slices.Contains(userMembers, k) {
			return nil, badRequest("squall: the user member %s is not supported", k)
		}
	}
	enabled, enabledSet := in["accountEnabled"].(bool)
	profile, _ := in["passwordProfile"].(map[string]any)
	display, nickname, upn := str(in, "displayName"), str(in, "mailNickname"), str(in, "userPrincipalName")
	password := str(profile, "password")
	for _, need := range []struct {
		name    string
		missing bool
	}{
		{"accountEnabled", !enabledSet},
		{"displayName", display == ""},
		{"mailNickname", nickname == ""},
		{"passwordProfile", password == ""},
		{"userPrincipalName", upn == ""},
	} {
		if need.missing {
			return nil, requestBadRequest("Invalid value specified for property '%s' of resource 'User'.", need.name)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkPrincipalName(upn); err != nil {
		return nil, err
	}
	if !complexPassword(password) {
		return nil, requestBadRequest("The specified password does not comply with password complexity requirements. Please provide a different password.")
	}
	s.seq++
	u := &User{
		ID: fmt.Sprintf("%08x-0000-4000-8000-%012x", s.seq>>48, s.seq&(1<<48-1)), UserPrincipalName: upn, DisplayName: display,
		MailNickname: nickname, AccountEnabled: enabled, Created: s.now(),
	}
	s.users[u.ID] = u
	out := render(u)
	out["@odata.context"] = context(c, "users/$entity")
	return &reply{status: http.StatusCreated, body: out}, nil
}

// readBody reads r's body, decompressing it when the SDK sent it with gzip,
// as it does by default.
func readBody(r *http.Request) ([]byte, error) {
	var body io.Reader = r.Body
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
		z, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil, err
		}
		defer z.Close()
		body = z
	}
	return io.ReadAll(io.LimitReader(body, maxBody))
}

// checkPrincipalName checks upn as Microsoft Entra checks a new user's. The caller holds s.mu.
func (s *Server) checkPrincipalName(upn string) *apiError {
	alias, domain, ok := strings.Cut(upn, "@")
	if !ok || alias == "" || strings.ContainsFunc(alias, func(r rune) bool { return !principalNameRune(r) }) {
		return requestBadRequest("Property userPrincipalName is invalid.")
	}
	if !slices.ContainsFunc(s.domains, func(d Domain) bool { return d.IsVerified && strings.EqualFold(d.ID, domain) }) {
		return requestBadRequest("The domain portion of the userPrincipalName property is invalid. You must use one of the verified domain names in your organization.")
	}
	for _, u := range s.users {
		if strings.EqualFold(u.UserPrincipalName, upn) {
			return requestBadRequest("Another object with the same value for property userPrincipalName already exists.")
		}
	}
	return nil
}

func principalNameRune(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("'.-_!#^~", r)
}

// complexPassword reports whether p meets Microsoft Entra's password policy
// for cloud users: 8 to 256 characters, of at least three of lower case
// letters, upper case letters, digits and the symbols it allows.
func complexPassword(p string) bool {
	if len(p) < 8 || len(p) > 256 {
		return false
	}
	const symbols = "@#$%^&*-_!+=[]{}|\\:',.?/`~\"();<> "
	var lower, upper, digit, symbol int
	for _, r := range p {
		switch {
		case 'a' <= r && r <= 'z':
			lower = 1
		case 'A' <= r && r <= 'Z':
			upper = 1
		case '0' <= r && r <= '9':
			digit = 1
		case strings.ContainsRune(symbols, r):
			symbol = 1
		default:
			return false
		}
	}
	return lower+upper+digit+symbol >= 3
}

// user finds a user by ID or user principal name. The caller holds s.mu.
func (s *Server) user(ref string) (*User, *apiError) {
	if u := s.users[strings.ToLower(ref)]; u != nil {
		return u, nil
	}
	for _, u := range s.users {
		if strings.EqualFold(u.UserPrincipalName, ref) {
			return u, nil
		}
	}
	return nil, notFound(ref)
}

func notFound(ref string) *apiError {
	return &apiError{
		Status: http.StatusNotFound, Code: "Request_ResourceNotFound",
		Message: fmt.Sprintf("Resource '%s' does not exist or one of its queried reference-property objects are not present.", ref),
	}
}

func (s *Server) getUser(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.user(c.id)
	if err != nil {
		return nil, err
	}
	out := render(u)
	out["@odata.context"] = context(c, "users/$entity")
	return &reply{status: http.StatusOK, body: out}, nil
}

func (s *Server) deleteUser(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, err := s.user(c.id)
	if err != nil {
		return nil, err
	}
	delete(s.users, u.ID)
	u.Deleted = s.now()
	s.deleted = append(s.deleted, u)
	return &reply{status: http.StatusNoContent}, nil
}

// purgeUser permanently deletes a deleted user.
func (s *Server) purgeUser(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.deleted, func(u *User) bool { return strings.EqualFold(u.ID, c.id) })
	if i < 0 {
		return nil, notFound(c.id)
	}
	u := s.deleted[i]
	s.deleted = slices.Delete(s.deleted, i, i+1)
	u.Purged = s.now()
	s.purged = append(s.purged, u)
	return &reply{status: http.StatusNoContent}, nil
}

func (s *Server) listOrganization(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	domains := []map[string]any{}
	initial := s.initialDomain()
	for _, d := range s.domains {
		if d.IsVerified {
			domains = append(domains, map[string]any{
				"capabilities": "Email, OfficeCommunicationsOnline", "isDefault": d.IsDefault, "isInitial": d.ID == initial, "name": d.ID, "type": "Managed",
			})
		}
	}
	var country, usageLocation any = s.org.CountryLetterCode, s.org.DefaultUsageLocation
	if s.org.NoCountry {
		country = nil
	}
	if s.org.NoDefaultUsageLocation {
		usageLocation = nil
	}
	org := map[string]any{
		"id": s.org.ID, "deletedDateTime": nil, "businessPhones": []string{}, "city": nil, "country": nil,
		"countryLetterCode": country, "createdDateTime": s.created.UTC().Format(time.RFC3339),
		"defaultUsageLocation": usageLocation, "displayName": s.org.DisplayName,
		"isMultipleDataLocationsForServicesEnabled": nil, "marketingNotificationEmails": []string{}, "onPremisesLastSyncDateTime": nil,
		"onPremisesSyncEnabled": nil, "postalCode": nil, "preferredLanguage": "en", "securityComplianceNotificationMails": []string{},
		"securityComplianceNotificationPhones": []string{}, "state": nil, "street": nil, "technicalNotificationMails": []string{},
		"tenantType": "AAD", "assignedPlans": []any{}, "provisionedPlans": []any{}, "verifiedDomains": domains,
	}
	return &reply{status: http.StatusOK, body: map[string]any{"@odata.context": context(c, "organization"), "value": []any{org}}}, nil
}

// render shows the properties Graph returns for a user by default.
func render(u *User) map[string]any {
	return map[string]any{
		"id": u.ID, "businessPhones": []string{}, "displayName": u.DisplayName, "givenName": nil, "jobTitle": nil, "mail": nil,
		"mobilePhone": nil, "officeLocation": nil, "preferredLanguage": nil, "surname": nil, "userPrincipalName": u.UserPrincipalName,
	}
}

func context(c *call, what string) string {
	return scheme(c.r) + "://" + c.r.Host + version + "/$metadata#" + what
}

func scheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

// Users returns the users the directory holds, ordered by ID.
func (s *Server) Users() []User {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []User
	for _, u := range s.users {
		out = append(out, *u)
	}
	slices.SortFunc(out, func(a, b User) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// DeletedUsers returns the users deleted from the directory, in the order they were deleted.
func (s *Server) DeletedUsers() []User {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]User, 0, len(s.deleted))
	for _, u := range s.deleted {
		out = append(out, *u)
	}
	return out
}

// PurgedUsers returns the deleted users that were permanently deleted, in the order they were purged.
func (s *Server) PurgedUsers() []User {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]User, 0, len(s.purged))
	for _, u := range s.purged {
		out = append(out, *u)
	}
	return out
}

func str(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

// apiError is an error in the shape Microsoft Graph answers with.
type apiError struct {
	Status        int
	Code, Message string
}

func badRequest(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Code: "BadRequest", Message: fmt.Sprintf(format, args...)}
}

func requestBadRequest(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Code: "Request_BadRequest", Message: fmt.Sprintf(format, args...)}
}

func faultError(f fault.Fault) *apiError {
	status := cmp.Or(f.Status, http.StatusServiceUnavailable)
	code := f.Reason
	if code == "" || code == "backendError" || code == "rateLimitExceeded" {
		code = cmp.Or(strings.ReplaceAll(http.StatusText(status), " ", ""), "InternalServerError")
	}
	return &apiError{Status: status, Code: code, Message: f.ErrorMessage()}
}

func writeError(w http.ResponseWriter, e *apiError) {
	writeJSON(w, e.Status, map[string]any{"error": map[string]any{
		"code": e.Code, "message": e.Message,
		"innerError": map[string]any{"date": time.Now().UTC().Format("2006-01-02T15:04:05")},
	}})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	if body == nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// The status is already sent, so a client that went away is all an error here can mean.
	_ = json.NewEncoder(w).Encode(body)
}
