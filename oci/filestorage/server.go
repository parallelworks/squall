// Package filestorage is a stand-in for the Oracle Cloud Infrastructure File
// Storage API, for testing code that creates file systems, mount targets and
// exports through the official OCI Go SDK's FileStorageClient.
//
// [Server] is an [http.Handler] that keeps file systems, mount targets with
// their export sets, and exports in memory and answers the REST calls the SDK
// makes under /20171215. Serve it with [net/http/httptest] and point the
// client at srv.URL. [WithNetwork] gives each mount target a private IP in its
// subnet on a [core.Server], so code that reads the address with the
// VirtualNetworkClient's GetPrivateIp can be tested end to end. A
// [fault.Injector] makes chosen calls fail, including after they took effect,
// so tests can check that code which retries converges and cleans up.
//
// It covers:
//
//   - file systems: create, get, list, delete;
//   - mount targets: create, with an export set, get, list, update, delete;
//   - exports: create, get, list, delete.
//
// Other methods, such as snapshots, clones, replication, quota rules, export
// sets, outbound connectors and file system updates, answer 404. Where it
// differs from OCI:
//
//   - [WithIdentity] makes the server accept only requests signed with an
//     API key an [identity.Server] holds, as OCI does, answer others with
//     401 NotAuthenticated, and refuse a compartment the identity server does
//     not hold with 404 NotAuthorizedOrNotFound. The signed Date header is
//     not checked against the server's clock, where OCI refuses one more
//     than five minutes off. Without it, signatures are not checked and any
//     compartment exists. Availability domains are the identity server's;
//     without one, three in the server's region, named as OCI names them,
//     such as Sqll:US-ASHBURN-AD-1 to -3 in us-ashburn-1. Another answers 400
//     InvalidParameter.
//   - With [WithNetwork], a mount target's subnet must exist on the core
//     server and be in the mount target's availability domain, if it has
//     one, and the mount target holds a private IP there, the lowest free one
//     or the one the request names, so the subnet cannot be deleted until the
//     mount target is; a hostname label taken in the subnet answers 409, as
//     OCI does. Without it, subnets are not checked and each mount target
//     gets an address from 10.0.0.0/16 and a private IP OCID no stand-in
//     serves.
//   - [WithSettleAfter] sets how many reads see a change in progress: a new
//     file system, mount target or export CREATING, and a deleted one
//     DELETING. Every get of the resource and every list that would show it
//     is a read. The default, 0, finishes each change before the next read,
//     though the call that makes it answers with the state in progress, as
//     OCI does. [Server.Settle] finishes every change in progress. A deleted
//     resource stays listed, DELETED, for an hour of the server's clock, as
//     OCI keeps it a while, and is gone after; deleting it again answers
//     404.
//   - A file system with exports that are not DELETED cannot be deleted, and
//     a mount target whose export set has such exports cannot be; both answer
//     409 Conflict. An export needs a file system and an export set in the
//     same availability domain, and a path that starts with /, does not end
//     with one, and no other export in the export set uses; a taken path
//     answers 409 Conflict. An export of a file system that is not ACTIVE
//     answers 409 IncorrectState.
//   - Export options default to OCI's: source 0.0.0.0/0, READ_WRITE, no
//     identity squash, anonymous UID and GID 65534 and AUTH_SYS. Kerberos,
//     LDAP ID mapping, network security groups, customer-managed keys,
//     snapshots, clones, locks and requested throughput are not modeled; a
//     request that uses them answers 400.
//   - File systems and mount targets list by compartmentId and
//     availabilityDomain, which they require, exports by compartmentId (that
//     of their export set), exportSetId or fileSystemId, at least one of
//     which they require, with the filters the SDK sends, sorted by
//     TIMECREATED, newest first, or by DISPLAYNAME or PATH, and paged with
//     limit, at most 1000, and page. Another parameter answers 400
//     InvalidParameter.
//   - Creates honor opc-retry-token: a retry with the same token and request
//     answers as the first call did without acting again, and one with
//     another request answers 409. Updates and deletes honor If-Match,
//     answering 412 NoEtagMatch when it is not the resource's etag.
//   - Freeform tags are limited to 10 and defined tags to 64. With
//     [WithIdentity], a defined tag whose namespace or key does not exist,
//     or one the policy does not grant TAG_NAMESPACE_USE for, answers 400
//     RelatedResourceNotAuthorizedOrNotFound, as OCI answers.
//   - Request fields OCI does not know, and those the stand-in does not
//     model, answer 400 InvalidParameter. Error codes are OCI's; messages are
//     the stand-in's own.
//
// Fault method names are "filestorage.fileSystems.{create,get,list,delete}",
// "filestorage.mountTargets.{create,get,list,update,delete}" and
// "filestorage.exports.{create,get,list,delete}". A call's resource is its
// path below /20171215/, such as "mountTargets/{id}". [fault.FailOperation]
// accepts a create and lets it fail once it settles: a file system or mount
// target ends FAILED, giving back a mount target's private IP, and an export
// ends DELETED; it accepts a delete that then leaves the resource ACTIVE. It
// rejects other calls.
//
// [WithPolicy] grants the caller a set of OCI permissions and refuses a call
// that needs one it lacks with 404 NotAuthorizedOrNotFound, as OCI does. The
// permissions are those OCI documents for each operation, such as
// FILE_SYSTEM_CREATE, MOUNT_TARGET_CREATE with VNIC_CREATE and SUBNET_ATTACH,
// and EXPORT_SET_UPDATE with FILE_SYSTEM_NFSv3_EXPORT to create an export.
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
package filestorage

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/oci"
	"github.com/parallelworks/squall/oci/core"
	"github.com/parallelworks/squall/oci/identity"
)

const (
	service = 4
	maxList = 1000
)

// Server is a stand-in for OCI File Storage, safe for concurrent use. Create
// one with [New].
type Server struct {
	svc         *oci.Service
	faults      *fault.Injector
	policy      *access.Policy
	identity    *identity.Server
	network     *core.Server
	now         func() time.Time
	region      string
	settleAfter int

	mu           sync.Mutex
	nextID       uint64
	etags        uint64
	fakeAddrs    uint32
	fileSystems  map[string]*entry[FileSystem]
	mountTargets map[string]*entry[MountTarget]
	exports      map[string]*entry[Export]
	exportSets   map[string]*exportSet
}

type entry[T any] struct {
	val     T
	etag    string
	pending oci.Pending
	// gone is when the resource became DELETED.
	gone time.Time
}

type exportSet struct {
	id, compartment, ad, mountTarget string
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

// WithIdentity makes the server accept only requests signed with an API key
// id holds, and check compartments, availability domains and defined tags
// against it.
func WithIdentity(id *identity.Server) Option {
	return func(s *Server) { s.identity = id }
}

// WithNetwork gives mount targets private IPs in subnets on n.
func WithNetwork(n *core.Server) Option {
	return func(s *Server) { s.network = n }
}

// WithRegion sets the region the server answers for. The default is the
// identity server's, or us-ashburn-1.
func WithRegion(name string) Option {
	return func(s *Server) { s.region = name }
}

// WithClock sets the clock for creation times. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// WithSettleAfter sets how many reads see a change in progress before it
// finishes. The default, 0, finishes every change before the next read. A
// negative n finishes changes only on [Server.Settle].
func WithSettleAfter(n int) Option {
	return func(s *Server) { s.settleAfter = n }
}

// New returns a server with no resources.
func New(opts ...Option) *Server {
	s := &Server{
		now:          time.Now,
		fileSystems:  map[string]*entry[FileSystem]{},
		mountTargets: map[string]*entry[MountTarget]{},
		exports:      map[string]*entry[Export]{},
		exportSets:   map[string]*exportSet{},
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.region == "" {
		s.region = oci.DefaultRegion
		if s.identity != nil {
			s.region = s.identity.Region()
		}
	}
	var keys oci.Keys
	if s.identity != nil {
		keys = s.identity
	}
	s.svc = oci.NewService("/20171215/", s.faults, keys, s.now)
	s.registerRoutes()
	return s
}

// ServeHTTP answers a File Storage REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.sweep()
	s.svc.ServeHTTP(w, r)
}

// sweep drops the resources that have been DELETED longer than OCI lists
// them.
func (s *Server) sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
}

// expire drops what sweep drops. The caller holds s.mu.
func (s *Server) expire() {
	now := s.now()
	maps.DeleteFunc(s.fileSystems, func(_ string, e *entry[FileSystem]) bool { return oci.Expired(e.gone, now) })
	maps.DeleteFunc(s.mountTargets, func(_ string, e *entry[MountTarget]) bool { return oci.Expired(e.gone, now) })
	maps.DeleteFunc(s.exports, func(_ string, e *entry[Export]) bool { return oci.Expired(e.gone, now) })
}

// Region returns the region the server answers for.
func (s *Server) Region() string { return s.region }

// Host is the hostname the SDK's FileStorageClient calls in the server's
// region after SetRegion, such as filestorage.us-ashburn-1.oci.oraclecloud.com,
// for a test that routes OCI hostnames to the stand-ins.
func (s *Server) Host() string { return "filestorage." + s.region + ".oci.oraclecloud.com" }

func (s *Server) registerRoutes() {
	const v = "/20171215/"
	routes := []oci.Route{
		{Pattern: "PUT " + v + "mountTargets/{id}", Method: "filestorage.mountTargets.update", Handle: s.updateMountTarget},
	}
	for _, res := range []struct {
		name                      string
		create, get, list, delete func(*oci.Call) (oci.Reply, *oci.Error)
	}{
		{"fileSystems", s.createFileSystem, s.getFileSystem, s.listFileSystems, s.deleteFileSystem},
		{"mountTargets", s.createMountTarget, s.getMountTarget, s.listMountTargets, s.deleteMountTarget},
		{"exports", s.createExport, s.getExport, s.listExports, s.deleteExport},
	} {
		base := v + res.name
		method := "filestorage." + res.name + "."
		routes = append(routes,
			oci.Route{Pattern: "POST " + base, Method: method + "create", Handle: res.create, Retry: true, Async: true},
			oci.Route{Pattern: "GET " + base, Method: method + "list", Handle: res.list},
			oci.Route{Pattern: "GET " + base + "/{id}", Method: method + "get", Handle: res.get},
			oci.Route{Pattern: "DELETE " + base + "/{id}", Method: method + "delete", Handle: res.delete, Async: true},
		)
	}
	s.svc.Handle(routes...)
}

// Settle finishes every change in progress.
func (s *Server) Settle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	settle(s.fileSystems)
	settle(s.mountTargets)
	settle(s.exports)
}

func settle[T any](m map[string]*entry[T]) {
	for _, id := range slices.Sorted(maps.Keys(m)) {
		m[id].pending.Finish()
	}
}

// newID returns a fresh OCID of kind in the server's region. The caller
// holds s.mu.
func (s *Server) newID(kind string) string {
	s.nextID++
	return oci.ID(kind, service, oci.RegionKey(s.region), s.nextID)
}

// etag returns a fresh etag. The caller holds s.mu.
func (s *Server) etag() string {
	s.etags++
	return fmt.Sprintf("%032x", s.etags)
}

// stamp is the server's time as OCI shows it. The caller holds s.mu.
func (s *Server) stamp() time.Time { return oci.Stamp(s.now()) }

// checkCompartment refuses a compartment the identity server does not hold.
func (s *Server) checkCompartment(id string) *oci.Error {
	if s.identity != nil && !s.identity.CompartmentExists(id) {
		return oci.NotFound()
	}
	return nil
}

// availabilityDomain returns the canonical name of the availability domain
// name, matched without regard to case.
func (s *Server) availabilityDomain(name string) (string, bool) {
	ads := oci.DefaultADs(s.region)
	if s.identity != nil {
		ads = s.identity.AvailabilityDomains()
	}
	for _, ad := range ads {
		if strings.EqualFold(ad, name) {
			return ad, true
		}
	}
	return "", false
}

// checkTags checks a request's tags, and that the caller may use its defined
// tags.
func (s *Server) checkTags(c *oci.Call, resource string, freeform map[string]string, defined oci.DefinedTags) *oci.Error {
	var ns oci.TagNamespaces
	if s.identity != nil {
		ns = s.identity
	}
	return oci.CheckTags(freeform, defined, ns, s.policy, c.Method, resource)
}

// listQuery is a list's parameters.
type listQuery struct {
	compartment, ad, name, state, id string
	order                            oci.Order
	page                             oci.Page
}

// parseList reads a list's query: compartmentId, lifecycleState, id, limit,
// page, sortBy and sortOrder, with availabilityDomain and displayName, the
// first two required, when inAD, besides extra.
func parseList(c *oci.Call, inAD bool, sortName string, states []string, extra ...string) (listQuery, *oci.Error) {
	q := c.R.URL.Query()
	allowed := append([]string{"compartmentId", "lifecycleState", "id", "limit", "page", "sortBy", "sortOrder"}, extra...)
	if inAD {
		allowed = append(allowed, "availabilityDomain", "displayName")
	}
	if err := oci.CheckQuery(q, allowed...); err != nil {
		return listQuery{}, err
	}
	var lq listQuery
	var err *oci.Error
	if inAD {
		if lq.compartment, err = oci.Required(q, "compartmentId"); err != nil {
			return listQuery{}, err
		}
		if lq.ad, err = oci.Required(q, "availabilityDomain"); err != nil {
			return listQuery{}, err
		}
	}
	if err := oci.OneOf(q, "lifecycleState", states...); err != nil {
		return listQuery{}, err
	}
	if lq.order, err = oci.ParseOrder(q, []string{"TIMECREATED", sortName}, sortName); err != nil {
		return listQuery{}, err
	}
	if lq.page, err = oci.ParsePage(q, maxList); err != nil {
		return listQuery{}, err
	}
	if lq.compartment == "" {
		lq.compartment = q.Get("compartmentId")
	}
	lq.name, lq.state, lq.id = q.Get("displayName"), q.Get("lifecycleState"), q.Get("id")
	return lq, nil
}

// lifecycle is the part of an entry a delete changes.
type lifecycle struct {
	state, etag *string
	gone        *time.Time
	pending     *oci.Pending
}

// lifecycleOf is the part of e a delete changes, whose state is at state.
func lifecycleOf[T any](e *entry[T], state *string) lifecycle {
	return lifecycle{state: state, etag: &e.etag, gone: &e.gone, pending: &e.pending}
}

// remove answers the delete of l: DELETING until it settles, when it is
// DELETED and gone runs, or back as it was when a fault fails it. The caller
// holds s.mu.
func (s *Server) remove(c *oci.Call, l lifecycle, gone func()) (oci.Reply, *oci.Error) {
	if err := c.IfMatch(*l.etag); err != nil {
		return oci.Reply{}, err
	}
	switch *l.state {
	case "DELETING":
		return oci.Reply{Status: http.StatusNoContent}, nil
	case "DELETED":
		return oci.Reply{}, oci.NotFound()
	}
	l.pending.Finish()
	if *l.state == "DELETED" {
		return oci.Reply{}, oci.NotFound()
	}
	was := *l.state
	*l.state, *l.etag = "DELETING", s.etag()
	l.pending.Begin(s.settleAfter, func() {
		if c.Fail != nil {
			*l.state, *l.etag = was, s.etag()
			return
		}
		*l.state, *l.etag, *l.gone = "DELETED", s.etag(), s.now()
		if gone != nil {
			gone()
		}
	})
	return oci.Reply{Status: http.StatusNoContent}, nil
}

// FileSystems returns every file system, sorted by OCID, as a get would show
// it now: one DELETED longer than OCI lists it is gone.
func (s *Server) FileSystems() []FileSystem { return snapshot(s, s.fileSystems) }

// MountTargets returns every mount target, sorted by OCID, as a get would
// show it now.
func (s *Server) MountTargets() []MountTarget { return snapshot(s, s.mountTargets) }

// Exports returns every export, sorted by OCID, as a get would show it now.
func (s *Server) Exports() []Export { return snapshot(s, s.exports) }

type cloner[T any] interface {
	*T
	clone() T
}

func snapshot[T any, P cloner[T]](s *Server, m map[string]*entry[T]) []T {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	out := make([]T, 0, len(m))
	for _, id := range slices.Sorted(maps.Keys(m)) {
		out = append(out, P(&m[id].val).clone())
	}
	return out
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
