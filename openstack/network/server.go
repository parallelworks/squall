// Package network is a stand-in for the OpenStack Networking API (Neutron
// v2.0), for testing code that manages networks, ports and floating IPs
// through gophercloud.
//
// [Server] is an [http.Handler] that keeps networks, subnets, ports and
// floating IPs in memory and answers the REST calls gophercloud makes. Serve
// it with [net/http/httptest] and list srv.URL as the network endpoint in an
// [identity.Server]'s catalog, or point a gophercloud.ServiceClient at it
// with ResourceBase srv.URL+"/v2.0/". A [fault.Injector] makes chosen calls
// fail, including after they took effect, so tests can check that code which
// retries converges. A compute stand-in attaches its servers to the ports it
// makes here.
//
// It covers:
//
//   - version discovery: GET /;
//   - networks: create, get, list, delete;
//   - subnets: create, get, list, delete;
//   - ports: create, get, list, delete;
//   - floating IPs: create, get, list, update (associate and disassociate),
//     delete.
//
// Other methods, such as updates of networks, subnets and ports, bulk
// creates, routers and security groups, answer 404. Where it differs from
// Neutron:
//
//   - [WithIdentity] makes the server accept only tokens an
//     [identity.Server] issued and scoped to a project, and answer others
//     with 401; each call acts in the token's project. Without it, tokens are
//     not checked and every call acts in the project [WithProject] names,
//     demo by default. Admin roles are not modeled: Neutron's default policy
//     is not applied, so any project may create shared and external networks
//     or resources in another project unless [WithPolicy] says otherwise.
//   - A project sees its own resources, and networks that are shared or
//     external and the subnets of shared networks. It may make ports on its
//     own and shared networks, and floating IPs from any external network.
//     Gets of a resource it cannot see answer 404, as Neutron does.
//   - Subnets are IPv4 only, with a CIDR; subnet pools answer 400. A subnet's
//     gateway is the first address in its CIDR unless the request names
//     another or null, and its allocation pool the rest of the CIDR unless
//     the request names pools. Neutron's checks of CIDRs, gateways and pools
//     are modeled, with its messages. DHCP ports are not made, so the first
//     port takes the first free address, where Neutron's DHCP port would
//     usually take it.
//   - Addresses are allocated lowest first, where Neutron picks among free
//     addresses. MAC addresses are fa:16:3e: followed by a counter.
//   - Security groups are not modeled: resources have none, and a port that
//     names any answers 400. Tags, revision checks with If-Match, extensions
//     such as port bindings and DNS, and the fields query parameter are not
//     modeled; a request that uses them answers 400.
//   - A port bound to a device, such as a compute server, is ACTIVE; another
//     is DOWN. Deleting a port, or the server it is bound to, disassociates
//     its floating IPs, which stay allocated, as Neutron leaves them.
//   - Routers are not modeled: a floating IP may be associated with a port on
//     any network without a router to the external network, and its
//     router_id is null.
//   - Quotas default to Neutron's: 100 networks, 100 subnets, 500 ports and 50
//     floating IPs per project. [WithQuota] changes them. A create over quota
//     answers 409 OverQuota.
//   - Lists take equality filters on the resource's plain fields, repeated to
//     match any of several values; ports take fixed_ips filters on ip_address,
//     ip_address_substr and subnet_id. They are sorted by sort_key id, name,
//     created_at or updated_at, id by default, and paged with limit and
//     marker, with a next link when a page is full, as Neutron links. Another
//     parameter answers 400.
//   - Request fields Neutron does not know answer 400, "Unrecognized
//     attribute(s)", as Neutron does, as do those the stand-in does not
//     model. Error messages are Neutron's for the cases quoted here, and the
//     stand-in's own otherwise.
//
// Fault method names are "network.{resource}.{action}", such as
// "network.networks.create" or "network.floatingips.update", where the
// action is create, get, list, update or delete. A call's resource is its
// path below /v2.0/, such as "networks" or "ports/{id}". No call starts
// asynchronous work, so [fault.FailOperation] rejects the call.
//
// [WithPolicy] grants the caller a set of Neutron policy rules, such as
// create_network and get_port, and refuses a call that needs one it lacks:
// a create, update or delete with 403 PolicyNotAuthorized, a get with 404, as
// Neutron hides what the caller may not see, and a list by leaving the
// resource out. Fields that Neutron guards with rules of their own add them:
// create_network:shared when it is true, create_network:router:external,
// create_port:fixed_ips, create_port:mac_address, create_port:device_owner,
// create_port:allowed_address_pairs and
// create_floatingip:floating_ip_address. Ports a compute stand-in makes are
// not checked against the policy.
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
package network

import (
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	osapi "github.com/parallelworks/squall/internal/openstack"
	"github.com/parallelworks/squall/internal/stub"
	"github.com/parallelworks/squall/openstack/identity"
)

const service = 3

const (
	kindRequest = iota + 1
	kindNetwork
	kindSubnet
	kindPort
	kindFloatingIP
)

const defaultProject = "demo"

// Server is a stand-in for Neutron, safe for concurrent use. Create one with
// [New].
type Server struct {
	mux      *http.ServeMux
	faults   *fault.Injector
	policy   *access.Policy
	identity *identity.Server
	project  string
	now      func() time.Time
	quotas   map[string]int

	mu          sync.Mutex
	nextID      uint64
	requests    uint64
	macs        uint32
	networks    map[string]*Network
	subnets     map[string]*Subnet
	ports       map[string]*Port
	floatingIPs map[string]*FloatingIP
	// used maps each subnet's allocated addresses to the port or floating IP
	// holding them.
	used map[string]map[netip.Addr]string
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

// WithQuota sets how many of resource, one of network, subnet, port and
// floatingip, a project may hold. A negative limit is no limit.
func WithQuota(resource string, limit int) Option {
	if !slices.Contains([]string{"network", "subnet", "port", "floatingip"}, resource) {
		panic(fmt.Sprintf("squall: no quota on %q", resource))
	}
	return func(s *Server) { s.quotas[resource] = limit }
}

// New returns an empty server.
func New(opts ...Option) *Server {
	s := &Server{
		mux:         http.NewServeMux(),
		project:     defaultProject,
		now:         time.Now,
		quotas:      map[string]int{"network": 100, "subnet": 100, "port": 500, "floatingip": 50},
		networks:    map[string]*Network{},
		subnets:     map[string]*Subnet{},
		ports:       map[string]*Port{},
		floatingIPs: map[string]*FloatingIP{},
		used:        map[string]map[netip.Addr]string{},
	}
	for _, opt := range opts {
		opt(s)
	}
	s.registerRoutes()
	return s
}

// ServeHTTP answers a Neutron REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests++
	n := s.requests
	s.mu.Unlock()
	w.Header().Set("X-Openstack-Request-Id", "req-"+osapi.UUID(service, kindRequest, n))
	s.mux.ServeHTTP(w, r)
}

// call is one authenticated request.
type call struct {
	r       *http.Request
	project string
	// method is the fault method name, such as network.ports.create.
	method string
}

type handler func(c *call) (int, any, *apiError)

// rule is the policy rule a call to method needs: get_network for
// network.networks.list, say.
func rule(method string) string {
	parts := strings.Split(method, ".")
	resource, action := strings.TrimSuffix(parts[1], "s"), parts[2]
	if action == "list" {
		action = "get"
	}
	return action + "_" + resource
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		osapi.WriteJSON(w, http.StatusOK, map[string]any{"versions": []any{map[string]any{
			"id": "v2.0", "status": "CURRENT",
			"links": []osapi.Link{{Href: osapi.Origin(r) + "/v2.0/", Rel: "self"}},
		}}})
	})
	for _, res := range []struct {
		name                              string
		create, get, list, update, delete handler
	}{
		{"networks", s.createNetwork, s.getNetwork, s.listNetworks, nil, s.deleteNetwork},
		{"subnets", s.createSubnet, s.getSubnet, s.listSubnets, nil, s.deleteSubnet},
		{"ports", s.createPort, s.getPort, s.listPorts, nil, s.deletePort},
		{"floatingips", s.createFloatingIP, s.getFloatingIP, s.listFloatingIPs, s.updateFloatingIP, s.deleteFloatingIP},
	} {
		base := "/v2.0/" + res.name
		s.route("POST "+base, "network."+res.name+".create", res.create)
		s.route("GET "+base, "network."+res.name+".list", res.list)
		s.route("GET "+base+"/{id}", "network."+res.name+".get", res.get)
		if res.update != nil {
			s.route("PUT "+base+"/{id}", "network."+res.name+".update", res.update)
		}
		s.route("DELETE "+base+"/{id}", "network."+res.name+".delete", res.delete)
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, unimplemented(r))
	})
}

func (s *Server) route(pattern, method string, h handler) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		project, err := s.authenticate(r)
		if err != nil {
			writeError(w, err)
			return
		}
		c := &call{r: r, project: project, method: method}
		resource := strings.TrimPrefix(r.URL.Path, "/v2.0/")
		f, _ := s.faults.Decide(fault.Call{Method: method, Resource: resource})
		reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation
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
	})
}

func (s *Server) authenticate(r *http.Request) (string, *apiError) {
	if s.identity == nil {
		return s.project, nil
	}
	t, ok := s.identity.Validate(r.Header.Get("X-Auth-Token"))
	if !ok || t.ProjectID == "" {
		return "", unauthorized()
	}
	return t.ProjectID, nil
}

// allowed asks the policy whether c may act on resource with the rules it
// needs: the rule its method needs and extra.
func (s *Server) allowed(c *call, resource string, extra ...string) []string {
	return s.policy.Check(access.Call{Method: c.method, Resource: resource, Needs: append([]string{rule(c.method)}, extra...)})
}

// newID returns a fresh ID of kind. The caller holds s.mu.
func (s *Server) newID(kind uint16) string {
	s.nextID++
	return osapi.UUID(service, kind, s.nextID)
}

// stamp is the server's time as Neutron shows it, to the second. The caller
// holds s.mu.
func (s *Server) stamp() time.Time {
	return s.now().UTC().Truncate(time.Second)
}

// count returns how many of resource project holds. The caller holds s.mu.
func (s *Server) count(resource, project string) int {
	n := 0
	switch resource {
	case "network":
		for _, v := range s.networks {
			n += b2i(v.ProjectID == project)
		}
	case "subnet":
		for _, v := range s.subnets {
			n += b2i(v.ProjectID == project)
		}
	case "port":
		for _, v := range s.ports {
			n += b2i(v.ProjectID == project)
		}
	case "floatingip":
		for _, v := range s.floatingIPs {
			n += b2i(v.ProjectID == project)
		}
	}
	return n
}

// checkQuota fails a create of one more resource in project over its quota.
// The caller holds s.mu.
func (s *Server) checkQuota(resource, project string) *apiError {
	if limit := s.quotas[resource]; limit >= 0 && s.count(resource, project) >= limit {
		return overQuota(resource)
	}
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
