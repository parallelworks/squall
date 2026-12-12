// Package identity is a stand-in for the Oracle Cloud Infrastructure Identity
// and Access Management API, for testing code that signs its requests with
// an API key, finds availability domains and tag namespaces through the
// official OCI Go SDK.
//
// [Server] is an [http.Handler] that holds a tenancy, its compartments, the
// API keys its users sign requests with, its availability domains and tag
// namespaces, and answers the REST calls the SDK's IdentityClient makes
// under /20160918. The other OCI stand-ins take it with WithIdentity, so a
// request to any of them must be signed with a key registered here, act in a
// compartment that exists here, and carry only defined tags whose
// namespaces and keys exist here.
//
// It covers:
//
//   - availability domains: list;
//   - tag namespaces: get, list (with includeSubcompartments and pages);
//   - tag definitions: list.
//
// Other methods, such as users, groups, policies, compartments and customer
// secret keys, answer 404; the test sets up what they would manage with
// [WithCompartment], [WithAPIKey] and [WithTagNamespace]. Where it differs
// from OCI:
//
//   - Requests must be signed as OCI requires: the Authorization header holds
//     a signature over the date, (request-target) and host, and for a POST,
//     PUT or PATCH over x-content-sha256, content-length and content-type,
//     made with an RSA key registered for the keyId's tenancy, user and
//     fingerprint. Any other request, to an operation the server serves or
//     not, answers 401 NotAuthenticated. The Date header is not checked
//     against the server's clock, where OCI refuses one more than five
//     minutes off.
//   - One tenancy, [WithTenancy], is served, in one region, [WithRegion],
//     us-ashburn-1 by default, whose availability domains are three named as
//     OCI names them, such as Sqll:US-ASHBURN-AD-1 to -3 in us-ashburn-1,
//     unless [WithAvailabilityDomains] names others. The tenancy is the root
//     compartment; [WithCompartment] adds others below it. A list in a
//     compartment that does not exist answers 404 NotAuthorizedOrNotFound.
//     The home region is not modeled.
//   - Tag namespaces and their tag definitions are those [WithTagNamespace]
//     adds; they cannot be created through the API. A defined tag that names
//     a namespace or key that does not exist, or one that is retired, makes
//     another stand-in's create or update answer 400
//     RelatedResourceNotAuthorizedOrNotFound, as OCI answers.
//   - Tag namespaces list sorted by name, at most 1000 to a page.
//
// Fault method names are "identity.availabilityDomains.list",
// "identity.tagNamespaces.get", "identity.tagNamespaces.list" and
// "identity.tags.list". A call's resource is its path below /20160918/, such
// as "tagNamespaces/{id}". No call starts asynchronous work, so
// [fault.FailOperation] rejects the call.
//
// [WithPolicy] grants the caller a set of OCI permissions and refuses a call
// that needs one it lacks with 404 NotAuthorizedOrNotFound, as OCI does:
// TAG_NAMESPACE_INSPECT to list tag namespaces and tag definitions, and
// TAG_NAMESPACE_READ to get a tag namespace. Listing availability domains
// needs none.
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
	"crypto/rsa"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/oci"
)

const service = 1

// Server is a stand-in for OCI Identity, safe for concurrent use. Create one
// with [New].
type Server struct {
	svc     *oci.Service
	faults  *fault.Injector
	policy  *access.Policy
	now     func() time.Time
	region  string
	tenancy string
	ads     []string

	seed []func()

	mu           sync.Mutex
	nextID       uint64
	keys         map[string]*rsa.PublicKey
	compartments map[string]Compartment
	namespaces   map[string]*namespace
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithPolicy makes the server refuse calls that need a permission p lacks,
// and records what each call needed. Without it every call is allowed.
func WithPolicy(p *access.Policy) Option {
	return func(s *Server) { s.policy = p }
}

// WithClock sets the clock for creation times. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// WithTenancy sets the tenancy's OCID.
func WithTenancy(ocid string) Option {
	return func(s *Server) { s.tenancy = ocid }
}

// WithRegion sets the region the server answers for. The default is
// us-ashburn-1.
func WithRegion(name string) Option {
	return func(s *Server) { s.region = name }
}

// WithAvailabilityDomains sets the region's availability domains by their
// full names, such as "Uocm:US-ASHBURN-AD-1".
func WithAvailabilityDomains(names ...string) Option {
	return func(s *Server) { s.ads = slices.Clone(names) }
}

// WithCompartment adds a compartment.
func WithCompartment(c Compartment) Option {
	return func(s *Server) { s.seed = append(s.seed, func() { s.AddCompartment(c) }) }
}

// WithAPIKey registers pub as an API signing key of user in the tenancy.
func WithAPIKey(user string, pub *rsa.PublicKey) Option {
	return func(s *Server) { s.seed = append(s.seed, func() { s.AddAPIKey(user, pub) }) }
}

// WithTagNamespace adds a tag namespace.
func WithTagNamespace(ns TagNamespace) Option {
	return func(s *Server) { s.seed = append(s.seed, func() { s.AddTagNamespace(ns) }) }
}

// New returns a server with a tenancy and no compartments, keys or tag
// namespaces.
func New(opts ...Option) *Server {
	s := &Server{
		now:          time.Now,
		region:       oci.DefaultRegion,
		tenancy:      oci.ID("tenancy", service, "", 1),
		keys:         map[string]*rsa.PublicKey{},
		compartments: map[string]Compartment{},
		namespaces:   map[string]*namespace{},
		nextID:       1,
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.ads == nil {
		s.ads = oci.DefaultADs(s.region)
	}
	for _, seed := range s.seed {
		seed()
	}
	s.seed = nil
	s.svc = oci.NewService("/20160918/", s.faults, s, s.now)
	s.registerRoutes()
	return s
}

// ServeHTTP answers an Identity REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.svc.ServeHTTP(w, r) }

// Tenancy returns the tenancy's OCID, which is also its root compartment.
func (s *Server) Tenancy() string { return s.tenancy }

// Region returns the region the server answers for.
func (s *Server) Region() string { return s.region }

// Host is the hostname the SDK's IdentityClient calls in the server's region
// after SetRegion, such as identity.us-ashburn-1.oci.oraclecloud.com, for a
// test that routes OCI hostnames to the stand-ins.
func (s *Server) Host() string { return "identity." + s.region + ".oci.oraclecloud.com" }

// AvailabilityDomains returns the names of the region's availability
// domains.
func (s *Server) AvailabilityDomains() []string { return slices.Clone(s.ads) }

func (s *Server) registerRoutes() {
	s.svc.Handle(
		oci.Route{Pattern: "GET /20160918/availabilityDomains", Method: "identity.availabilityDomains.list", Handle: s.listAvailabilityDomains},
		oci.Route{Pattern: "GET /20160918/tagNamespaces", Method: "identity.tagNamespaces.list", Handle: s.listTagNamespaces},
		oci.Route{Pattern: "GET /20160918/tagNamespaces/{id}", Method: "identity.tagNamespaces.get", Handle: s.getTagNamespace},
		oci.Route{Pattern: "GET /20160918/tagNamespaces/{id}/tags", Method: "identity.tags.list", Handle: s.listTags},
	)
}

// newID returns a fresh global OCID of kind. The caller holds s.mu.
func (s *Server) newID(kind string) string {
	s.nextID++
	return oci.ID(kind, service, "", s.nextID)
}
