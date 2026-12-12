// Package objectstorage is a stand-in for the Oracle Cloud Infrastructure
// Object Storage API, for testing code that manages buckets, objects and
// pre-authenticated requests through the official OCI Go SDK's
// ObjectStorageClient.
//
// [Server] is an [http.Handler] that keeps a namespace's buckets, their
// objects and their pre-authenticated requests in memory and answers the REST
// calls the SDK makes under /n. Serve it with [net/http/httptest] and point
// the client at srv.URL. A [fault.Injector] makes chosen calls fail,
// including after they took effect, so tests can check that code which
// retries converges and cleans up.
//
// It covers:
//
//   - the namespace: get;
//   - buckets: create, get, list (with fields=tags), update, delete;
//   - objects: put, get, head, list (with prefix, delimiter, start, end,
//     startAfter, fields and pages), delete;
//   - pre-authenticated requests: create, get, list, delete.
//
// Other methods, such as multipart uploads, copies, renames, retention rules,
// replication, versioning and lifecycle policies, answer 404. Where it
// differs from OCI:
//
//   - [WithIdentity] makes the server accept only requests signed with an
//     API key an [identity.Server] holds, as OCI does, answer others with
//     401 NotAuthenticated, and refuse a compartment the identity server does
//     not hold with 404 NotAuthorizedOrNotFound. The signed Date header is
//     not checked against the server's clock, where OCI refuses one more
//     than five minutes off. Without it, signatures are not checked and any
//     compartment exists. As OCI signs uploads, a PutObject signature leaves
//     out the body.
//   - The tenancy has one namespace, [WithNamespace], squall by default; a
//     path that names another answers 404 NamespaceNotFound. GetNamespace
//     answers it whatever compartment it names, if the compartment exists.
//   - Buckets are Standard tier, unversioned and unencrypted by a customer
//     key; a create or update that asks for another tier, versioning,
//     auto-tiering, a KMS key or object events answers 400. A bucket name
//     is 1 to 256 letters, digits, hyphens, underscores and periods, and a
//     taken one answers 409 BucketAlreadyExists. Buckets have no lifecycle
//     state: a create or delete is done when it answers.
//   - Deleting a bucket that holds pre-authenticated requests answers 409
//     PreauthenticatedRequestStillExists, and one that holds objects 409
//     BucketNotEmpty, as OCI refuses them; one that holds both answers the
//     former, which is the stand-in's choice.
//   - Objects are kept whole in memory, at most 64 MiB each; a Content-MD5
//     that does not match the body answers 400 UnmatchedContentMD5. Object
//     metadata is the opc-meta-* headers and Content-Type; other content
//     headers are not kept. Server-side encryption with customer keys and
//     storage tiers other than Standard answer 400. An object name with a
//     '.' or '..' segment or an empty segment, such as a/../b or a//b,
//     answers 400 InvalidParameter, where OCI takes it as it is.
//   - Pre-authenticated requests are kept but not served: their access URIs
//     do not answer. Their expiry must be in the future, an object access
//     type needs an object name, and bucketListingAction ListObjects needs an
//     AnyObject access type, as OCI requires.
//   - Buckets list sorted by name, at most 1000 to a page; objects list in
//     name order, at most 1000 objects and prefixes together to a page, with
//     nextStartWith naming where the next page starts, as OCI pages them;
//     pre-authenticated requests list by name, at most 1000 to a page.
//     ListObjects takes the delimiter / only, as OCI does.
//   - Bucket updates, bucket deletes and object puts and deletes honor
//     If-Match, answering 412 IfMatchFailed when it is not the etag, and a
//     put honors If-None-Match: *, answering 412 IfNoneMatchFailed when the
//     object exists. A get of a bucket with If-None-Match set to its etag
//     answers 304.
//   - Freeform tags are limited to 10 and defined tags to 64. With
//     [WithIdentity], a defined tag whose namespace or key does not exist,
//     or one the policy does not grant TAG_NAMESPACE_USE for, answers 400
//     RelatedResourceNotAuthorizedOrNotFound, as OCI answers.
//   - Request fields and query parameters OCI does not know, and those the
//     stand-in does not model, answer 400 InvalidParameter. Error codes are
//     OCI's; messages are OCI's where quoted here and the stand-in's own
//     otherwise.
//
// Fault method names are "objectstorage.namespaces.get",
// "objectstorage.buckets.{create,get,list,update,delete}",
// "objectstorage.objects.{put,get,head,list,delete}" and
// "objectstorage.preauthenticatedRequests.{create,get,list,delete}". A
// call's resource is its path below /n/, such as "{namespace}/b/{bucket}".
// No call starts asynchronous work, so [fault.FailOperation] rejects the
// call.
//
// [WithPolicy] grants the caller a set of OCI permissions and refuses a call
// that needs one it lacks with 404, as OCI does: NotAuthorizedOrNotFound for
// the namespace and for creating and listing buckets, BucketNotFound for a
// call on a bucket. The permissions are those OCI documents for each
// operation: OBJECTSTORAGE_NAMESPACE_READ, BUCKET_CREATE (and BUCKET_UPDATE
// for a public bucket), BUCKET_READ, BUCKET_INSPECT, BUCKET_UPDATE,
// BUCKET_DELETE, OBJECT_CREATE (and OBJECT_OVERWRITE to replace an object),
// OBJECT_READ, OBJECT_INSPECT, OBJECT_DELETE and PAR_MANAGE.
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
package objectstorage

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/oci"
	"github.com/parallelworks/squall/oci/identity"
)

const (
	service   = 3
	maxObject = 64 << 20
	maxList   = 1000
)

// Server is a stand-in for OCI Object Storage, safe for concurrent use.
// Create one with [New].
type Server struct {
	svc       *oci.Service
	faults    *fault.Injector
	policy    *access.Policy
	identity  *identity.Server
	now       func() time.Time
	region    string
	namespace string

	mu      sync.Mutex
	nextID  uint64
	etags   uint64
	buckets map[string]*bucket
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
// id holds, and check compartments and defined tags against it.
func WithIdentity(id *identity.Server) Option {
	return func(s *Server) { s.identity = id }
}

// WithRegion sets the region the server answers for. The default is the
// identity server's, or us-ashburn-1.
func WithRegion(name string) Option {
	return func(s *Server) { s.region = name }
}

// WithNamespace sets the tenancy's Object Storage namespace. The default is
// squall.
func WithNamespace(name string) Option {
	return func(s *Server) { s.namespace = name }
}

// WithClock sets the clock for creation and modification times. The default
// is time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// New returns a server with an empty namespace.
func New(opts ...Option) *Server {
	s := &Server{now: time.Now, namespace: "squall", buckets: map[string]*bucket{}}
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
	s.svc = oci.NewService("/n/", s.faults, keys, s.now)
	s.svc.SetMaxBody(maxObject)
	s.registerRoutes()
	return s
}

// ServeHTTP answers an Object Storage REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !clean(r.URL.Path) {
		oci.WriteError(w, oci.InvalidParameter("squall: object names with '.' or '..' segments or empty segments are not supported."))
		return
	}
	s.svc.ServeHTTP(w, r)
}

// clean reports whether p has no '.', '..' or empty segments but for a
// trailing slash. http.ServeMux would redirect a path that has them to
// another, so an object named '..' would answer as its bucket.
func clean(p string) bool {
	np := path.Clean(p)
	if strings.HasSuffix(p, "/") && np != "/" {
		np += "/"
	}
	return np == p
}

// Namespace returns the tenancy's namespace.
func (s *Server) Namespace() string { return s.namespace }

// Region returns the region the server answers for.
func (s *Server) Region() string { return s.region }

// Host is the hostname the SDK's ObjectStorageClient calls in the server's
// region after SetRegion, such as objectstorage.us-ashburn-1.oraclecloud.com,
// for a test that routes OCI hostnames to the stand-ins.
func (s *Server) Host() string { return "objectstorage." + s.region + ".oraclecloud.com" }

func (s *Server) registerRoutes() {
	const b = "/n/{ns}/b/{bucket}"
	s.svc.Handle(
		oci.Route{Pattern: "GET /n", Method: "objectstorage.namespaces.get", Handle: s.getNamespace},
		oci.Route{Pattern: "GET /n/{$}", Method: "objectstorage.namespaces.get", Handle: s.getNamespace},
		oci.Route{Pattern: "POST /n/{ns}/b", Method: "objectstorage.buckets.create", Handle: s.createBucket},
		oci.Route{Pattern: "GET /n/{ns}/b", Method: "objectstorage.buckets.list", Handle: s.listBuckets},
		oci.Route{Pattern: "GET " + b, Method: "objectstorage.buckets.get", Handle: s.getBucket},
		oci.Route{Pattern: "POST " + b, Method: "objectstorage.buckets.update", Handle: s.updateBucket},
		oci.Route{Pattern: "DELETE " + b, Method: "objectstorage.buckets.delete", Handle: s.deleteBucket},
		oci.Route{Pattern: "GET " + b + "/o", Method: "objectstorage.objects.list", Handle: s.listObjects},
		oci.Route{Pattern: "PUT " + b + "/o/{object...}", Method: "objectstorage.objects.put", Handle: s.putObject, BodyUnsigned: true},
		oci.Route{Pattern: "GET " + b + "/o/{object...}", Method: "objectstorage.objects.get", Handle: s.getObject},
		oci.Route{Pattern: "HEAD " + b + "/o/{object...}", Method: "objectstorage.objects.head", Handle: s.headObject},
		oci.Route{Pattern: "DELETE " + b + "/o/{object...}", Method: "objectstorage.objects.delete", Handle: s.deleteObject},
		oci.Route{Pattern: "POST " + b + "/p", Method: "objectstorage.preauthenticatedRequests.create", Handle: s.createPAR},
		oci.Route{Pattern: "GET " + b + "/p", Method: "objectstorage.preauthenticatedRequests.list", Handle: s.listPARs},
		oci.Route{Pattern: "GET " + b + "/p/{par}", Method: "objectstorage.preauthenticatedRequests.get", Handle: s.getPAR},
		oci.Route{Pattern: "DELETE " + b + "/p/{par}", Method: "objectstorage.preauthenticatedRequests.delete", Handle: s.deletePAR},
	)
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
	return fmt.Sprintf("%08x-%04x-4000-8000-%012x", s.etags, service, s.etags)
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

// checkTags checks a request's tags, and that the caller may use its defined
// tags.
func (s *Server) checkTags(c *oci.Call, resource string, freeform map[string]string, defined oci.DefinedTags) *oci.Error {
	var ns oci.TagNamespaces
	if s.identity != nil {
		ns = s.identity
	}
	return oci.CheckTags(freeform, defined, ns, s.policy, c.Method, resource)
}

// checkNamespace refuses a path that names another namespace.
func (s *Server) checkNamespace(c *oci.Call) *oci.Error {
	if ns := c.R.PathValue("ns"); ns != s.namespace {
		return namespaceNotFound(ns)
	}
	return nil
}

// bucketFor returns the bucket the call's path names, if the caller may act
// on it with the call's permissions and extra. The caller holds s.mu.
func (s *Server) bucketFor(c *oci.Call, extra ...string) (*bucket, *oci.Error) {
	if err := s.checkNamespace(c); err != nil {
		return nil, err
	}
	name := c.R.PathValue("bucket")
	b, ok := s.buckets[name]
	if !ok || c.Check(s.policy, s.namespace+"/b/"+name, need(c.Method, extra...)...) != nil {
		return nil, bucketNotFound(name, s.namespace)
	}
	return b, nil
}

// ifMatch refuses a change when the call's If-Match header is set and is not
// etag.
func ifMatch(c *oci.Call, etag string) *oci.Error {
	if m := c.R.Header.Get("If-Match"); m != "" && m != "*" && m != etag {
		return oci.Errorf(http.StatusPreconditionFailed, "IfMatchFailed", "The If-Match header %q does not match the etag %q.", m, etag)
	}
	return nil
}

// Buckets returns every bucket, sorted by name.
func (s *Server) Buckets() []Bucket {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Bucket, 0, len(s.buckets))
	for _, name := range slices.Sorted(maps.Keys(s.buckets)) {
		out = append(out, s.buckets[name].clone())
	}
	return out
}

// Objects returns the objects in bucket, sorted by name, without their data.
func (s *Server) Objects(bucket string) []Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[bucket]
	if !ok {
		return nil
	}
	out := make([]Object, 0, len(b.objects))
	for _, name := range b.names {
		o := *b.objects[name]
		o.Data, o.Metadata = nil, oci.CloneFreeform(o.Metadata)
		out = append(out, o)
	}
	return out
}

// Object returns the object name in bucket, with its data.
func (s *Server) Object(bucket, name string) (Object, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b, ok := s.buckets[bucket]; ok {
		if o, ok := b.objects[name]; ok {
			return o.clone(), true
		}
	}
	return Object{}, false
}

// PreauthenticatedRequests returns the pre-authenticated requests of bucket,
// sorted by name.
func (s *Server) PreauthenticatedRequests(bucket string) []PreauthenticatedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[bucket]
	if !ok {
		return nil
	}
	out := slices.Collect(maps.Values(b.pars))
	slices.SortFunc(out, func(a, b PreauthenticatedRequest) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return out
}
