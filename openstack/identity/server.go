// Package identity is a stand-in for the OpenStack Identity API (Keystone
// v3), for testing code that authenticates to OpenStack through gophercloud
// and finds its services in the catalog.
//
// [Server] is an [http.Handler] that keeps domains, projects and users the
// test seeds, and the tokens it issues, in memory and answers the REST calls
// gophercloud makes. Serve it with [net/http/httptest] and authenticate with
// openstack.AuthenticatedClient, giving it srv.URL+"/v3" as the identity
// endpoint. The token's catalog points at the endpoints [WithEndpoint] and
// [Server.AddEndpoint] add, such as a compute stand-in's, and the compute and
// network stand-ins take the server with their WithIdentity option so that
// they accept only the tokens it issued; serve it first, then add their
// endpoints once they are served. A [fault.Injector] makes chosen calls fail, including
// after they took effect.
//
// It covers:
//
//   - version discovery: GET / and GET /v3;
//   - tokens: create with the password method, validate (GET and HEAD),
//     revoke (DELETE);
//   - regions: list, get.
//
// Other methods, such as those that manage users, projects and roles,
// answer 404. Where it differs from Keystone:
//
//   - Domains, projects and users are seeded with [WithDomain], [WithProject]
//     and [WithUser]; the domain default, named Default, always exists. A user
//     holds the member and reader roles on each project it lists, and no
//     role elsewhere. Passwords are compared as given.
//   - Tokens take the password method only; another answers 401, "Attempted
//     to authenticate with an unsupported method.", as Keystone answers for a
//     method it is not configured with. A token is scoped to a project, named
//     by ID or by name and domain, or unscoped, with no catalog, when the
//     request names no scope; Keystone would scope it to the user's default
//     project, which users here do not have. Domain, system and trust scopes
//     answer 400. A wrong password, an unknown user or project, or a project
//     the user has no role on answers 401 with Keystone's message, "The
//     request you have made requires authentication.".
//   - Tokens expire after an hour, or the lifetime [WithTokenLifetime] sets,
//     on the server's clock, and [Server.RevokeTokens] revokes every token
//     issued so far, so tests can make a client authenticate again.
//     Application credentials, trusts, receipts and multi-factor rules are
//     not modeled.
//   - The catalog lists the identity service at the origin the request came
//     to, followed by /v3, and each endpoint [WithEndpoint] adds, with the
//     same URL for the public, internal and admin interfaces. The regions are
//     RegionOne and those the endpoints name, with no parents or
//     descriptions.
//   - Query parameters the stand-in does not take, such as allow_expired,
//     answer 400, where Keystone ignores those it does not know.
//
// Fault method names are "identity.tokens.create", "identity.tokens.validate"
// (GET and HEAD), "identity.tokens.revoke", "identity.regions.list" and
// "identity.regions.get". A call's resource is its path below /v3/, such as
// "auth/tokens" or "regions/RegionOne". No call starts asynchronous work, so
// [fault.FailOperation] rejects the call.
//
// [WithPolicy] grants the caller a set of Keystone policy rules and refuses a
// call that needs one it lacks with 403 Forbidden: identity:validate_token,
// or identity:check_token for a HEAD, identity:revoke_token,
// identity:list_regions and identity:get_region.
// Creating a token needs none. A call other than creating a token without a
// valid X-Auth-Token answers 401 before the policy is asked.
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
package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	osapi "github.com/parallelworks/squall/internal/openstack"
)

const service = 1

const (
	kindRequest = iota + 1
	kindToken
	kindAudit
	kindRole
	kindEndpoint
	kindService
)

const (
	defaultDomain   = "default"
	defaultRegion   = "RegionOne"
	defaultLifetime = time.Hour
	maxTokens       = 100_000
)

// Domain is an identity domain.
type Domain struct {
	ID   string
	Name string
}

// Project is a project, or tenant, that tokens are scoped to.
type Project struct {
	// ID defaults to one derived from DomainID and Name.
	ID   string
	Name string
	// DomainID defaults to default.
	DomainID string
}

// User is a user that authenticates with a password.
type User struct {
	// ID defaults to one derived from DomainID and Name.
	ID   string
	Name string
	// DomainID defaults to default.
	DomainID string
	Password string
	// Projects are the IDs or names of the projects the user holds the
	// member and reader roles on.
	Projects []string
}

// Token is what a token the server issued grants.
type Token struct {
	ID           string
	UserID       string
	UserName     string
	UserDomainID string
	// ProjectID, ProjectName and ProjectDomainID are empty for an unscoped
	// token.
	ProjectID       string
	ProjectName     string
	ProjectDomainID string
	Roles           []string
	IssuedAt        time.Time
	ExpiresAt       time.Time
}

type endpoint struct {
	serviceType, region, url string
}

// Server is a stand-in for Keystone v3, safe for concurrent use. Create one
// with [New].
type Server struct {
	mux       *http.ServeMux
	faults    *fault.Injector
	policy    *access.Policy
	now       func() time.Time
	lifetime  time.Duration
	domains   map[string]Domain
	projects  map[string]Project
	users     map[string]User
	endpoints []endpoint

	mu       sync.Mutex
	nextID   uint64
	requests uint64
	tokens   map[string]*Token
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithPolicy makes the server refuse calls that need a policy rule p lacks,
// and records what each call needed. Without it every call is allowed.
func WithPolicy(p *access.Policy) Option {
	return func(s *Server) { s.policy = p }
}

// WithClock sets the clock tokens are issued and expire by. The default is
// time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// WithTokenLifetime sets how long a token lasts. The default is an hour, as
// Keystone's is.
func WithTokenLifetime(d time.Duration) Option {
	return func(s *Server) { s.lifetime = d }
}

// WithDomain adds a domain.
func WithDomain(d Domain) Option {
	return func(s *Server) { s.domains[d.ID] = d }
}

// WithProject adds a project.
func WithProject(p Project) Option {
	return func(s *Server) {
		if p.DomainID == "" {
			p.DomainID = defaultDomain
		}
		if p.ID == "" {
			p.ID = derivedID("project", p.DomainID, p.Name)
		}
		s.projects[p.ID] = p
	}
}

// WithUser adds a user.
func WithUser(u User) Option {
	return func(s *Server) {
		if u.DomainID == "" {
			u.DomainID = defaultDomain
		}
		if u.ID == "" {
			u.ID = derivedID("user", u.DomainID, u.Name)
		}
		u.Projects = slices.Clone(u.Projects)
		s.users[u.ID] = u
	}
}

// WithEndpoint adds url as the endpoint of serviceType, such as compute or
// network, in region to the catalog. An empty region is RegionOne.
func WithEndpoint(serviceType, region, url string) Option {
	return func(s *Server) {
		if region == "" {
			region = defaultRegion
		}
		s.endpoints = append(s.endpoints, endpoint{serviceType, region, url})
	}
}

// New returns a server holding the domains, projects and users its options
// seed.
func New(opts ...Option) *Server {
	s := &Server{
		mux:      http.NewServeMux(),
		now:      time.Now,
		lifetime: defaultLifetime,
		domains:  map[string]Domain{defaultDomain: {ID: defaultDomain, Name: "Default"}},
		projects: map[string]Project{},
		users:    map[string]User{},
		tokens:   map[string]*Token{},
	}
	for _, opt := range opts {
		opt(s)
	}
	s.registerRoutes()
	return s
}

// ServeHTTP answers a Keystone REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests++
	n := s.requests
	s.mu.Unlock()
	w.Header().Set("X-Openstack-Request-Id", requestID(n))
	s.mux.ServeHTTP(w, r)
}

// AddEndpoint adds url as the endpoint of serviceType in region to the
// catalog, as [WithEndpoint] does, for a stand-in served after s, such as one
// that checks tokens with it.
func (s *Server) AddEndpoint(serviceType, region, url string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	WithEndpoint(serviceType, region, url)(s)
}

// Validate returns what the token id grants, and whether it is one the server
// issued that has not expired or been revoked.
func (s *Server) Validate(id string) (Token, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.valid(id)
	if !ok {
		return Token{}, false
	}
	return t.clone(), true
}

// RevokeTokens revokes every token issued so far, as an expiry or a password
// change would, so the next call with one answers 401.
func (s *Server) RevokeTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.tokens)
}

// valid returns the live token id. The caller holds s.mu.
func (s *Server) valid(id string) (*Token, bool) {
	t, ok := s.tokens[id]
	if !ok || id == "" {
		return nil, false
	}
	if !s.now().Before(t.ExpiresAt) {
		delete(s.tokens, id)
		return nil, false
	}
	return t, true
}

func (t *Token) clone() Token {
	out := *t
	out.Roles = slices.Clone(t.Roles)
	return out
}

func derivedID(kind, domain, name string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + domain + "\x00" + name))
	return hex.EncodeToString(sum[:16])
}

func requestID(n uint64) string {
	return "req-" + osapi.UUID(service, kindRequest, n)
}
