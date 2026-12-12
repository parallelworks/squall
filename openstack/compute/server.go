// Package compute is a stand-in for the OpenStack Compute API (Nova v2.1),
// for testing code that boots and deletes servers through gophercloud.
//
// [Server] is an [http.Handler] that keeps servers, flavors and images in
// memory and answers the REST calls gophercloud makes. Serve it with
// [net/http/httptest] and list srv.URL+"/v2.1" as the compute endpoint in an
// [identity.Server]'s catalog, or point a gophercloud.ServiceClient's
// Endpoint at it. [WithNetwork] attaches servers to the ports of a
// [network.Server], so code that finds a server's port and gives it a
// floating IP can be tested end to end. A [fault.Injector] makes chosen calls
// fail, including after they took effect, and servers that end in ERROR, so
// tests can check that code which retries converges and cleans up.
//
// It covers:
//
//   - version discovery: GET / and GET /v2.1;
//   - servers: create, get, list (GET /servers and /servers/detail), delete,
//     and the os-start and os-stop actions;
//   - flavors: get, list (GET /flavors and /flavors/detail).
//
// Other methods and server actions, such as reboot, resize, metadata, tags,
// key pairs, volume attachments and the os-interface API, answer 404. Where
// it differs from Nova:
//
//   - Microversions 2.1 to 2.96 are served, from the X-OpenStack-Nova-API-
//     Version or OpenStack-API-Version header, 2.1 when neither is sent; a
//     version outside them answers 406, as Nova answers. Responses vary with
//     the version for the fields modeled here: locked from 2.9, description
//     from 2.19, tags from 2.26, an embedded flavor from 2.47, locked_reason
//     from 2.73 and pinned_availability_zone from 2.96. A create takes tags
//     from 2.52 and requires networks from 2.37, as Nova does. Endpoints with
//     the project ID in their path are not served.
//   - [WithIdentity] makes the server accept only tokens an
//     [identity.Server] issued and scoped to a project, and answer others
//     with 401; each call acts in the token's project and user. Without it,
//     tokens are not checked and every call acts in the project
//     [WithProject] names, demo by default. A project sees its own servers;
//     admin-only fields and the all_tenants filter are not served.
//   - Flavors are devstack's m1.tiny (1) to m1.xlarge (5) and those
//     [WithFlavor] adds; flavor management answers 404. Images are those
//     [WithImage] adds, with no image API: a create names one by ID or by a
//     URL ending in its ID, and one it does not hold answers 400. Booting
//     from a volume, block device mappings, personality files, key pairs,
//     scheduler hints, multiple create and security groups other than
//     default are not modeled; a create that uses them answers 400, as Nova
//     answers for a key pair that does not exist.
//   - Quotas default to Nova's: 10 instances, 20 cores and 51200 MB of RAM per
//     project. [WithQuota] changes them. A create over quota answers 403, as
//     Nova does, with its message.
//   - A server's networks are checked when it is created, as Nova checks
//     them: with [WithNetwork], a network that does not exist or that the
//     project cannot use, one with no subnet, a port that does not exist or
//     is bound, and a fixed IP that is not on the network or is taken answer
//     400 or 409 with Nova's messages, and a project at its port quota 403.
//     The server's ports are then made, or bound when the create names a
//     port; if that fails, as when the subnets have no free address, the
//     server ends in ERROR with Nova's fault message, "Build of instance
//     {id} aborted: Failed to allocate the network(s), not rescheduling.".
//     Deleting a server deletes the ports it made, which disassociates their
//     floating IPs and leaves those allocated, and unbinds the ports it was
//     given. Before 2.37 a create that names no networks uses the project's
//     only network, and answers 409 when it has several, as Nova does.
//     Without WithNetwork, networks are not checked and each one a server is
//     on gives it an address from 10.0.0.0/8, keyed by the network's ID.
//   - [WithSettleAfter] sets how many reads see a change in progress: a new
//     server in BUILD, with no addresses yet, a delete with task_state
//     deleting, a stop or start with task_state powering-off or powering-on.
//     Every get of the server and every list in its project is a read. The
//     default, 0, finishes each change before the call that makes it
//     returns. [Server.Settle] finishes every change in progress. A stop or
//     start of a server in the wrong state, or with a change in progress
//     other than a build, answers 409 with Nova's message; a delete is taken
//     in any state.
//   - Lists take the name and ip filters as regular expressions, as Nova
//     does, and the status, image, flavor, availability_zone, tags,
//     tags-any, not-tags and not-tags-any filters; they are sorted newest
//     first and paged with limit, at most 1000, and marker, with a next link
//     when a page is full, as Nova links. Another parameter answers 400.
//     Flavors take minDisk, minRam, is_public, sort_key, sort_dir, limit and
//     marker.
//   - Request fields Nova does not know answer 400, as Nova's schemas
//     refuse them. Error messages are Nova's for the cases quoted here, and
//     the stand-in's own otherwise.
//
// Fault method names are "compute.servers.create", "compute.servers.get",
// "compute.servers.list", "compute.servers.delete", "compute.servers.start",
// "compute.servers.stop", "compute.flavors.get" and "compute.flavors.list".
// A call's resource is its path below /v2.1/, such as "servers",
// "servers/detail" or "servers/{id}/action". [fault.FailOperation] accepts a
// create and leaves the new server in ERROR with a fault of the fault's
// status and message and no ports, as a failed build does; accepts a delete
// and leaves the server in ERROR rather than deleting it; and accepts a stop
// or start that then leaves the server as it was. It rejects a get or list.
//
// [WithPolicy] grants the caller a set of Nova policy rules and refuses a call
// that needs one it lacks with 403: os_compute_api:servers:create, with
// os_compute_api:servers:create:attach_network when the create names
// networks, os_compute_api:servers:show, os_compute_api:servers:index,
// os_compute_api:servers:detail, os_compute_api:servers:delete,
// os_compute_api:servers:start and os_compute_api:servers:stop. Flavors need
// none, as in Nova.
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
package compute

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	osapi "github.com/parallelworks/squall/internal/openstack"
	"github.com/parallelworks/squall/internal/stub"
	"github.com/parallelworks/squall/openstack/identity"
	"github.com/parallelworks/squall/openstack/network"
)

const service = 2

const (
	kindRequest = iota + 1
	kindInstance
)

const (
	defaultProject = "demo"
	defaultUser    = "demo"
	minVersion     = 1
	maxVersion     = 96
	maxLimit       = 1000
)

// Flavor is a flavor servers are made from.
type Flavor struct {
	ID   string
	Name string
	// RAM is in MiB, and Disk and Ephemeral in GiB.
	VCPUs     int
	RAM       int
	Disk      int
	Ephemeral int
	// Swap is in MiB.
	Swap        int
	IsPublic    bool
	Description string
	ExtraSpecs  map[string]string
}

// Image is an image servers boot from.
type Image struct {
	ID   string
	Name string
	// MinDisk is in GiB and MinRAM in MiB; a flavor with less answers 400.
	MinDisk int
	MinRAM  int
}

var defaultFlavors = []Flavor{
	{ID: "1", Name: "m1.tiny", VCPUs: 1, RAM: 512, Disk: 1, IsPublic: true},
	{ID: "2", Name: "m1.small", VCPUs: 1, RAM: 2048, Disk: 20, IsPublic: true},
	{ID: "3", Name: "m1.medium", VCPUs: 2, RAM: 4096, Disk: 40, IsPublic: true},
	{ID: "4", Name: "m1.large", VCPUs: 4, RAM: 8192, Disk: 80, IsPublic: true},
	{ID: "5", Name: "m1.xlarge", VCPUs: 8, RAM: 16384, Disk: 160, IsPublic: true},
}

// Server is a stand-in for Nova, safe for concurrent use. Create one with
// [New].
type Server struct {
	mux         *http.ServeMux
	faults      *fault.Injector
	policy      *access.Policy
	identity    *identity.Server
	network     *network.Server
	project     string
	now         func() time.Time
	settleAfter int
	quotas      map[string]int
	flavors     map[string]Flavor
	images      map[string]Image

	mu        sync.Mutex
	nextID    uint64
	requests  uint64
	fakeAddrs uint32
	instances map[string]*instance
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

// WithIdentity makes the server accept only tokens id issued, and act in
// their projects.
func WithIdentity(id *identity.Server) Option {
	return func(s *Server) { s.identity = id }
}

// WithNetwork attaches servers to ports on n.
func WithNetwork(n *network.Server) Option {
	return func(s *Server) { s.network = n }
}

// WithProject sets the project calls act in when the server has no identity
// server to check tokens with. The default is demo.
func WithProject(id string) Option {
	return func(s *Server) { s.project = id }
}

// WithClock sets the clock for creation and update times. The default is
// time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// WithSettleAfter sets how many reads see a change in progress before it
// finishes. The default, 0, finishes every change before the call that makes
// it returns. A negative n finishes changes only on [Server.Settle].
func WithSettleAfter(n int) Option {
	return func(s *Server) { s.settleAfter = n }
}

// WithQuota sets how much of resource, one of instances, cores and ram (in
// MiB), a project may hold. A negative limit is no limit.
func WithQuota(resource string, limit int) Option {
	if !slices.Contains([]string{"instances", "cores", "ram"}, resource) {
		panic(fmt.Sprintf("squall: no quota on %q", resource))
	}
	return func(s *Server) { s.quotas[resource] = limit }
}

// WithFlavor adds f, or replaces the flavor with its ID.
func WithFlavor(f Flavor) Option {
	return func(s *Server) {
		f.ExtraSpecs = maps.Clone(f.ExtraSpecs)
		s.flavors[f.ID] = f
	}
}

// WithImage adds im.
func WithImage(im Image) Option {
	return func(s *Server) { s.images[im.ID] = im }
}

// New returns a server with devstack's flavors and no servers.
func New(opts ...Option) *Server {
	s := &Server{
		mux:       http.NewServeMux(),
		project:   defaultProject,
		now:       time.Now,
		quotas:    map[string]int{"instances": 10, "cores": 20, "ram": 51200},
		flavors:   map[string]Flavor{},
		images:    map[string]Image{},
		instances: map[string]*instance{},
	}
	for _, f := range defaultFlavors {
		s.flavors[f.ID] = f
	}
	for _, opt := range opts {
		opt(s)
	}
	s.registerRoutes()
	return s
}

// ServeHTTP answers a Nova REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests++
	n := s.requests
	s.mu.Unlock()
	id := "req-" + osapi.UUID(service, kindRequest, n)
	w.Header().Set("X-Openstack-Request-Id", id)
	w.Header().Set("X-Compute-Request-Id", id)
	s.mux.ServeHTTP(w, r)
}

// call is one authenticated request.
type call struct {
	r       *http.Request
	project string
	user    string
	// minor is the microversion's minor number: 52 for 2.52.
	minor  int
	method string
	// opFault is the error a create, delete, start or stop's work ends in, or
	// nil.
	opFault *apiError
}

type handler func(c *call) (int, any, *apiError)

const (
	methodCreate     = "compute.servers.create"
	methodGet        = "compute.servers.get"
	methodList       = "compute.servers.list"
	methodDelete     = "compute.servers.delete"
	methodStart      = "compute.servers.start"
	methodStop       = "compute.servers.stop"
	methodFlavorGet  = "compute.flavors.get"
	methodFlavorList = "compute.flavors.list"
)

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		osapi.WriteJSON(w, http.StatusOK, map[string]any{"versions": []any{version(r)}})
	})
	for _, p := range []string{"GET /v2.1", "GET /v2.1/{$}"} {
		s.mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			osapi.WriteJSON(w, http.StatusOK, map[string]any{"version": version(r)})
		})
	}
	s.route("POST /v2.1/servers", methodCreate, true, s.createServer)
	s.route("GET /v2.1/servers", methodList, false, s.listServers)
	s.route("GET /v2.1/servers/detail", methodList, false, s.listServers)
	s.route("GET /v2.1/servers/{id}", methodGet, false, s.getServer)
	s.route("DELETE /v2.1/servers/{id}", methodDelete, true, s.deleteServer)
	s.mux.HandleFunc("POST /v2.1/servers/{id}/action", s.action)
	s.route("GET /v2.1/flavors", methodFlavorList, false, s.listFlavors)
	s.route("GET /v2.1/flavors/detail", methodFlavorList, false, s.listFlavors)
	s.route("GET /v2.1/flavors/{id}", methodFlavorGet, false, s.getFlavor)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, unimplemented(r))
	})
}

func version(r *http.Request) map[string]any {
	return map[string]any{
		"id": "v2.1", "status": "CURRENT", "version": fmt.Sprintf("2.%d", maxVersion), "min_version": fmt.Sprintf("2.%d", minVersion),
		"updated": "2013-07-23T11:33:21Z",
		"links":   []osapi.Link{{Href: osapi.Origin(r) + "/v2.1/", Rel: "self"}},
		"media-types": []map[string]string{{
			"base": "application/json", "type": "application/vnd.openstack.compute+json;version=2.1",
		}},
	}
}

// action routes a server action by the key of its body.
func (s *Server) action(w http.ResponseWriter, r *http.Request) {
	body, err := osapi.Object(r)
	if err != nil {
		writeError(w, badRequest("%v", err))
		return
	}
	if len(body) != 1 {
		writeError(w, badRequest("Malformed request body"))
		return
	}
	switch name := slices.Collect(maps.Keys(body))[0]; name {
	case "os-start":
		s.serve(w, r, methodStart, true, s.startServer)
	case "os-stop":
		s.serve(w, r, methodStop, true, s.stopServer)
	default:
		writeError(w, notFound("squall: the server action %s is not implemented", name))
	}
}

func (s *Server) route(pattern, method string, startsWork bool, h handler) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		s.serve(w, r, method, startsWork, h)
	})
}

// serve runs one call to method; startsWork says whether it starts work that
// a fault.FailOperation fails, rather than rejecting it.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, method string, startsWork bool, h handler) {
	minor, verr := microversion(r)
	if verr != nil {
		writeError(w, verr)
		return
	}
	v := fmt.Sprintf("2.%d", minor)
	w.Header().Set("Openstack-Api-Version", "compute "+v)
	w.Header().Set("X-Openstack-Nova-Api-Version", v)
	w.Header().Set("Vary", "OpenStack-API-Version, X-OpenStack-Nova-API-Version")
	c := &call{r: r, minor: minor, method: method, project: s.project, user: defaultUser}
	if s.identity != nil {
		t, ok := s.identity.Validate(r.Header.Get("X-Auth-Token"))
		if !ok || t.ProjectID == "" {
			writeError(w, unauthorized())
			return
		}
		c.project, c.user = t.ProjectID, t.UserID
	}
	resource := strings.TrimPrefix(r.URL.Path, "/v2.1/")
	f, _ := s.faults.Decide(fault.Call{Method: method, Resource: resource})
	reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation && !startsWork
	if f.Mode == fault.ModeFailOperation {
		c.opFault = faultError(f)
	}
	stub.Serve(w, r, f, reject, "application/json", func() { writeError(w, faultError(f)) }, func() (func(), bool) {
		status, body, err := h(c)
		if err != nil {
			return func() { writeError(w, err) }, false
		}
		return func() {
			if body == nil {
				w.WriteHeader(status)
				return
			}
			osapi.WriteJSON(w, status, body)
		}, true
	})
}

// allowed asks the policy whether c may act on resource with rules.
func (s *Server) allowed(c *call, resource string, rules ...string) *apiError {
	if missing := s.policy.Check(access.Call{Method: c.method, Resource: resource, Needs: rules}); missing != nil {
		return policyDenied(missing)
	}
	return nil
}

// microversion returns the minor number of the microversion r asks for.
func microversion(r *http.Request) (int, *apiError) {
	v := r.Header.Get("X-OpenStack-Nova-API-Version")
	if h := r.Header.Get("OpenStack-API-Version"); h != "" {
		if svc, ver, ok := strings.Cut(strings.TrimSpace(h), " "); ok && svc == "compute" {
			v = strings.TrimSpace(ver)
		}
	}
	switch v {
	case "":
		return minVersion, nil
	case "latest":
		return maxVersion, nil
	}
	major, minor, ok := strings.Cut(v, ".")
	n, err := strconv.Atoi(minor)
	if !ok || err != nil || n < 0 || strings.HasPrefix(minor, "+") {
		return 0, badRequest("API Version String %s is of invalid format. Must be of format MajorNum.MinorNum.", v)
	}
	if major != "2" || n < minVersion || n > maxVersion {
		return 0, &apiError{Status: http.StatusNotAcceptable, Message: fmt.Sprintf(
			"Version %s is not supported by the API. Minimum is 2.%d and maximum is 2.%d.", v, minVersion, maxVersion)}
	}
	return n, nil
}

// newID returns a fresh ID of kind. The caller holds s.mu.
func (s *Server) newID(kind uint16) string {
	s.nextID++
	return osapi.UUID(service, kind, s.nextID)
}
