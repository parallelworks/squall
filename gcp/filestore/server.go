// Package filestore is a stand-in for the Filestore API
// (file.googleapis.com v1), for testing code that creates and deletes
// Filestore instances through the official client libraries.
//
// [Server] is an [http.Handler] that keeps Filestore instances and their
// long-running operations in memory and answers the REST calls the Go client
// library makes. Serve it with [net/http/httptest] and point a client at it
// with filestore.NewCloudFilestoreManagerRESTClient,
// option.WithEndpoint(srv.URL) and option.WithoutAuthentication(). A
// [fault.Injector] makes chosen calls fail, including after they took effect,
// so tests can check that code which retries converges.
//
// It covers:
//
//   - instances: create, get, list, delete;
//   - operations: get, list, delete, cancel.
//
// Other methods answer 404, among them instances.patch (UpdateInstance),
// restore, revert, the replica methods, snapshots and backups. Where it
// differs from Filestore:
//
//   - Changes finish before the call that makes them returns, so the
//     operation it answers with is already done and the SDK's Wait returns
//     at once. [WithSettleAfter] holds them in progress, with the operation
//     not done, for more reads of the instance or its operation, or until
//     [Server.Settle]: a new instance is CREATING and a deleted one DELETING
//     until it goes. A delete of an instance whose create is in progress
//     finishes the create first.
//   - A create whose operation fails, as [fault.FailOperation] makes it,
//     leaves the instance in ERROR, with the failure in statusMessage, until
//     it is deleted, as Filestore can leave an instance it could not make.
//     A create the network rules out (see below) ends its operation in
//     FAILED_PRECONDITION and leaves no instance. Filestore may also clean
//     up after a failure the stand-in leaves in ERROR.
//   - Tiers and capacities follow the instance creation guide: BASIC_HDD
//     (and its alias STANDARD) from 1 TiB and BASIC_SSD (PREMIUM) from 2.5
//     TiB to 63.9 TiB in 1 GiB steps; ZONAL and REGIONAL from 100 GiB to
//     10,239 GiB in 1 GiB steps, or 10 to 100 TiB in 2.5 TiB steps;
//     ENTERPRISE from 1 to 10 TiB in 256 GiB steps; and HIGH_SCALE_SSD from
//     10 to 100 TiB in 2.5 TiB steps. Basic HDD's 100 GiB minimum for the GKE
//     CSI driver is not modeled. A tier is required, which the API does not
//     document. Basic, ZONAL and HIGH_SCALE_SSD instances are created in a
//     zone and REGIONAL and ENTERPRISE ones in a region; locations are not
//     otherwise checked. performanceConfig is not modeled, so a ZONAL or
//     REGIONAL instance below 1,024 GiB, which needs it, cannot be made.
//     Quotas are not modeled.
//   - Instance IDs, labels, the description, the single file share and its
//     NFS export options, and the single network follow the API's
//     documented rules: a file share's name has at most 16 characters on a
//     basic tier and 32 on others; export options take IPv4 addresses and
//     CIDR ranges, at most 64 a share and 10 options, which must not overlap
//     on a basic tier, anonUid and anonGid only with ROOT_SQUASH, and one of
//     them must grant READ_WRITE with NO_ROOT_SQUASH. NFS_V4_1 needs a
//     ZONAL, REGIONAL or ENTERPRISE instance, and a basic tier takes no
//     kmsKeyName, which is not looked up. Unset access and squash modes read back as
//     READ_WRITE and NO_ROOT_SQUASH, the protocol as NFS_V3, the address
//     modes as MODE_IPV4 and the connect mode as DIRECT_PEERING.
//   - A network is a name in the instance's project or
//     projects/{project}/global/networks/{network}, where {project} is a
//     project ID, which a domain may scope, or a project number; another
//     spelling is rejected with 400 INVALID_ARGUMENT before anything is
//     looked up. Each instance takes a
//     block of addresses on it, a /29 on a basic tier, a /24 on
//     HIGH_SCALE_SSD and a /26 on others, and its address is the block's
//     third, set once the instance is READY. With DIRECT_PEERING a
//     reservedIpRange is that CIDR block; with PRIVATE_SERVICE_ACCESS it
//     names an allocated range and reads back as the block taken from it,
//     as Filestore answers. Without one, a free block is taken from
//     10.0.0.0/8, or from the connection's ranges. Blocks of instances on
//     one network do not overlap. PRIVATE_SERVICE_CONNECT is not modeled.
//   - [WithCompute] checks the network against a [compute.Server]: it must
//     exist, a DIRECT_PEERING block must not overlap its subnetworks or its
//     ranges for private services access, and the network compute holds,
//     however the request spells it, gets a filestore-peer-NUMBER peering,
//     which compute then keeps it from being deleted over, until its last
//     such instance goes. [WithServiceNetworking]
//     requires a private services access connection on the network of a
//     PRIVATE_SERVICE_ACCESS instance in a [servicenetworking.Server], with
//     the range the instance names among its ranges; with WithCompute too,
//     blocks come from those ranges' addresses. A create those checks rule
//     out ends its operation in FAILED_PRECONDITION and leaves no instance.
//     Filestore does not document what it answers for a network that does
//     not exist or a range it cannot use, so that answer is inferred.
//     Without these options nothing is looked up.
//   - [WithServiceUsage] refuses every call in a project where
//     file.googleapis.com is not enabled in a [serviceusage.Server] with
//     403 PERMISSION_DENIED and reason SERVICE_DISABLED, as the API does.
//     Without it the API is always enabled.
//   - Request fields the stand-in does not model, such as performanceConfig,
//     replication, tags, deletion protection, directoryServices, pscConfig
//     and a file share's source backup, are rejected with 400 when set.
//     Output-only fields are ignored, as AIP-203 directs. Field and parameter
//     names match exactly, in lowerCamelCase or the proto's snake_case, and
//     names the server does not know or that an object gives twice are
//     rejected with 400. Enums are read by name or number and written as
//     names or, with enum-encoding=int, numbers.
//   - List takes no filter, which it rejects with 400, and pages with
//     pageSize and pageToken. Lists are ordered by name; orderBy takes name
//     and name desc. The location - lists every location, and no location is
//     ever unreachable.
//   - Canceling an operation records the request and changes nothing else,
//     which the API allows. operations.list answers returnPartialSuccess=true
//     with 501 and rejects a filter with 400. The discovery document's
//     standard parameters are accepted and ignored. Error messages are the
//     stand-in's own.
//
// Fault method names are the API's method IDs, such as
// "file.projects.locations.instances.create". A call's resource is its path
// below /v1/, such as "projects/p/locations/us-central1-a/instances/nfs"; a
// create names the instance it creates, and a list the collection.
// [fault.FailOperation] ends a create or delete's operation in an error.
//
// [WithPolicy] grants the caller a set of IAM permissions and refuses a call
// that needs one it lacks with 403 PERMISSION_DENIED, before any fault, as
// the Filestore IAM reference lists them: file.instances.create, get, list
// and delete, and file.operations.get, list, delete and cancel. Permissions
// are not checked against the resource they act on: a grant covers every
// project.
//
// A lost response aborts the handler with [http.ErrAbortHandler] after
// sending the response header, so the [http.Server] serving it closes the
// connection. Calling ServeHTTP directly propagates that panic.
package filestore

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/compute"
	"github.com/parallelworks/squall/gcp/servicenetworking"
	"github.com/parallelworks/squall/gcp/serviceusage"
	"github.com/parallelworks/squall/internal/reason"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	service      = "file.googleapis.com"
	serviceTitle = "Cloud Filestore API"

	maxBody  = 1 << 20
	maxDepth = 100
	maxList  = 1000
)

// Fault method names, the API's method IDs.
const (
	methodCreate   = "file.projects.locations.instances.create"
	methodList     = "file.projects.locations.instances.list"
	methodGet      = "file.projects.locations.instances.get"
	methodDelete   = "file.projects.locations.instances.delete"
	methodOpList   = "file.projects.locations.operations.list"
	methodOpGet    = "file.projects.locations.operations.get"
	methodOpDelete = "file.projects.locations.operations.delete"
	methodOpCancel = "file.projects.locations.operations.cancel"
)

// Server is a stand-in for the Filestore API, safe for concurrent use. Create one with [New].
type Server struct {
	mux     *http.ServeMux
	faults  *fault.Injector
	policy  *access.Policy
	now     func() time.Time
	compute *compute.Server
	psa     *servicenetworking.Server
	usage   *serviceusage.Server

	settleAfter int

	mu         sync.Mutex
	nextID     uint64
	instances  map[string]*instance
	operations map[string]*operation
	opOrder    []string
	opNext     int
	pending    map[*operation]struct{}
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithClock sets the clock for instance and operation times. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// WithSettleAfter holds each change in progress for n reads of the instance or its operation (0, the default, finishes it at once; a negative n waits for [Server.Settle]).
func WithSettleAfter(n int) Option {
	return func(s *Server) { s.settleAfter = n }
}

// WithCompute checks instances' networks against c, and peers the networks of DIRECT_PEERING instances in it.
func WithCompute(c *compute.Server) Option {
	return func(s *Server) { s.compute = c }
}

// WithServiceNetworking requires a private services access connection in n for PRIVATE_SERVICE_ACCESS instances.
func WithServiceNetworking(n *servicenetworking.Server) Option {
	return func(s *Server) { s.psa = n }
}

// WithServiceUsage refuses calls in a project where u does not have file.googleapis.com enabled.
func WithServiceUsage(u *serviceusage.Server) Option {
	return func(s *Server) { s.usage = u }
}

// New returns an empty server.
func New(opts ...Option) *Server {
	s := &Server{
		mux:        http.NewServeMux(),
		now:        time.Now,
		nextID:     1,
		instances:  map[string]*instance{},
		operations: map[string]*operation{},
		pending:    map[*operation]struct{}{},
	}
	for _, opt := range opts {
		opt(s)
	}
	s.registerRoutes()
	return s
}

// ServeHTTP answers a Filestore REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	const (
		location  = "/v1/projects/{project}/locations/{location}"
		instances = location + "/instances"
		instance  = instances + "/{instance}"
		ops       = location + "/operations"
		op        = ops + "/{operation}"
	)
	s.route("POST "+instances, methodCreate, "", s.createInstance, createTarget, "instanceId")
	s.route("GET "+instances, methodList, "", s.listInstances, nil, "pageSize", "pageToken", "filter", "orderBy")
	s.route("GET "+instance, methodGet, "", s.getInstance, nil)
	s.route("DELETE "+instance, methodDelete, "", s.deleteInstance, nil, "force")
	s.route("GET "+ops, methodOpList, "", s.listOperations, nil, "pageSize", "pageToken", "filter", "returnPartialSuccess")
	s.route("GET "+op, methodOpGet, "", s.getOperation, nil)
	s.route("DELETE "+op, methodOpDelete, "", s.deleteOperation, nil)
	s.route("POST "+op, methodOpCancel, ":cancel", s.cancelOperation, nil)
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, unimplemented(r))
	})
}

// handler answers one method; a non-nil opFault fails the operation it starts.
type handler func(c *call, opFault *apiError) (any, *apiError)

type call struct {
	*http.Request
	resource string
	intEnums bool
}

// commonParams are the discovery document's standard parameters, and the $ spellings the client sends.
var commonParams = []string{
	"$.xgafv", "access_token", "alt", "callback", "fields", "key", "oauth_token", "prettyPrint", "quotaUser", "upload_protocol", "uploadType",
	"$alt", "$fields", "$prettyPrint",
}

// route registers h; verb, such as ":cancel", is a suffix ServeMux cannot match on its own.
func (s *Server) route(pattern, method, verb string, h handler, target func(*call) string, params ...string) {
	startsOperation := method == methodCreate || method == methodDelete
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		path, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v1/"), verb)
		if !ok || strings.Contains(path[strings.LastIndex(path, "/")+1:], ":") {
			writeError(w, unimplemented(r))
			return
		}
		c := &call{Request: r, resource: path}
		if err := c.checkParams(method, params); err != nil {
			writeError(w, err)
			return
		}
		if err := s.checkEnabled(r.PathValue("project")); err != nil {
			writeError(w, err)
			return
		}
		resource := path
		if target != nil {
			resource = target(c)
		}
		if s.policy != nil {
			if missing := s.policy.Check(access.Call{Method: method, Resource: resource, Needs: basePermissions[method]}); missing != nil {
				writeError(w, permissionDenied(missing, iamResource(method, path)))
				return
			}
		}
		f, _ := s.faults.Decide(fault.Call{Method: method, Resource: resource})
		reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation && !startsOperation
		stub.Serve(w, r, f, reject, "application/json; charset=UTF-8", func() { writeError(w, faultError(f)) }, func() (func(), bool) {
			var opFault *apiError
			if f.Mode == fault.ModeFailOperation {
				opFault = faultError(f)
			}
			body, err := h(c, opFault)
			if err != nil {
				return func() { writeError(w, err) }, false
			}
			return func() { writeJSON(w, http.StatusOK, body) }, true
		})
	})
}

// checkEnabled refuses a call in a project where the API is not enabled.
func (s *Server) checkEnabled(project string) *apiError {
	if s.usage == nil {
		return nil
	}
	svc, ok := s.usage.LookupService(project, service)
	if ok && svc.State == "ENABLED" {
		return nil
	}
	consumer := "projects/" + project
	if ok {
		consumer = svc.Parent
	}
	return notEnabled(consumer)
}

// checkParams rejects an unknown parameter as the API does, rather than ignoring it.
func (c *call) checkParams(method string, params []string) *apiError {
	q := c.URL.Query()
	for _, name := range slices.Sorted(maps.Keys(q)) {
		if slices.Contains(commonParams, name) {
			continue
		}
		field := camel(name)
		if !slices.Contains(params, field) {
			return invalid("Invalid JSON payload received. Unknown name %q: Cannot bind query parameter. Field %q could not be found in request message.", name, name)
		}
		if field != name {
			if q.Has(field) {
				return invalid("Invalid JSON payload received. The parameter %q is given twice, also as %q.", field, name)
			}
			q[field] = q[name]
			delete(q, name)
		}
	}
	c.URL.RawQuery = q.Encode()
	for _, name := range []string{"$alt", "alt"} {
		alt := q.Get(name)
		format, opts, _ := strings.Cut(alt, ";")
		if alt != "" && format != "json" {
			return invalid("squall: %s=%s is not supported by %s", name, alt, method)
		}
		switch opts {
		case "":
		case "enum-encoding=int":
			c.intEnums = true
		default:
			return invalid("squall: %s=%s is not supported by %s", name, alt, method)
		}
	}
	return nil
}

// createTarget names the instance a create makes, so a fault rule can target one ID.
func createTarget(c *call) string {
	if id := c.URL.Query().Get("instanceId"); id != "" {
		return c.resource + "/" + id
	}
	return c.resource
}

func (c *call) parent() string {
	return "projects/" + c.PathValue("project") + "/locations/" + c.PathValue("location")
}

// camel spells an exact snake_case name as its JSON name; a name with any other underscores names nothing.
func camel(name string) string {
	if !strings.Contains(name, "_") {
		return name
	}
	if !snakeName.MatchString(name) {
		return ""
	}
	parts := strings.Split(name, "_")
	for i := 1; i < len(parts); i++ {
		parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
	}
	return strings.Join(parts, "")
}

var snakeName = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z][a-z0-9]*)+$`)

func readBody(r *http.Request) ([]byte, *apiError) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return nil, invalid("reading the request body: %v", err)
	}
	if len(body) > maxBody {
		return nil, invalid("squall: bodies are limited to %d bytes", maxBody)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}")
	}
	return body, nil
}

// decodeStrict matches names exactly, where encoding/json ignores case, and takes snake_case names too.
func decodeStrict(body []byte, v any) *apiError {
	if err := checkDuplicates(body); err != nil {
		return invalid("Invalid JSON payload received. %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return invalid("Invalid JSON payload received. %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return invalid("Invalid JSON payload received. Data after the top-level value.")
	}
	raw, aerr := normalize(raw, reflect.TypeOf(v), "")
	if aerr != nil {
		return aerr
	}
	body, err := json.Marshal(raw)
	if err != nil {
		return invalid("Invalid JSON payload received. %v", err)
	}
	strict := json.NewDecoder(bytes.NewReader(body))
	strict.DisallowUnknownFields()
	if err := strict.Decode(v); err != nil {
		return invalid("Invalid JSON payload received. %v", err)
	}
	return nil
}

// checkDuplicates rejects a name given twice in one object, as protojson does, where encoding/json keeps the last.
func checkDuplicates(body []byte) error {
	return scanValue(json.NewDecoder(bytes.NewReader(body)), 0)
}

func scanValue(dec *json.Decoder, depth int) error {
	if depth > maxDepth {
		return errors.New("the value is nested too deeply")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, _ := key.(string)
			if seen[name] {
				return fmt.Errorf("the field %q is given twice", name)
			}
			seen[name] = true
			if err := scanValue(dec, depth+1); err != nil {
				return err
			}
		}
		_, err = dec.Token()
	case json.Delim('['):
		for dec.More() {
			if err := scanValue(dec, depth+1); err != nil {
				return err
			}
		}
		_, err = dec.Token()
	}
	return err
}

// normalize checks the names in v against the JSON names of t, at every depth.
func normalize(v any, t reflect.Type, at string) (any, *apiError) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch v := v.(type) {
	case map[string]any:
		switch t.Kind() {
		case reflect.Map:
			for k, x := range v {
				var err *apiError
				if v[k], err = normalize(x, t.Elem(), at+"."+k); err != nil {
					return nil, err
				}
			}
		case reflect.Struct:
			fields := jsonFields(t)
			out := make(map[string]any, len(v))
			for _, k := range slices.Sorted(maps.Keys(v)) {
				name := camel(k)
				ft, ok := fields[name]
				if !ok {
					return nil, invalid("Invalid JSON payload received. Unknown name %q at '%s': Cannot find field.", k, strings.TrimPrefix(at, "."))
				}
				if _, dup := out[name]; dup {
					return nil, invalid("Invalid JSON payload received. The field %q is given twice.", name)
				}
				x, err := normalize(v[k], ft, at+"."+name)
				if err != nil {
					return nil, err
				}
				out[name] = x
			}
			return out, nil
		default:
		}
	case []any:
		if t.Kind() == reflect.Slice {
			for i, x := range v {
				var err *apiError
				if v[i], err = normalize(x, t.Elem(), at); err != nil {
					return nil, err
				}
			}
		}
	}
	return v, nil
}

// jsonFields are the JSON names of struct type t's fields, with their types.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.IsExported() && name != "" && name != "-" {
			fields[name] = f.Type
		}
	}
	return fields
}

// pageOf pages by the last key returned, so a page survives deletes between calls.
func pageOf[T any](c *call, items []T, key func(T) string, desc bool) ([]T, string, *apiError) {
	q := c.URL.Query()
	limit := maxList
	if v := q.Get("pageSize"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return nil, "", invalid("Invalid value for page_size: %q", v)
		}
		if n > 0 {
			limit = min(n, maxList)
		}
	}
	if token := q.Get("pageToken"); token != "" {
		after, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || len(after) == 0 {
			return nil, "", invalid("Invalid page token: %q", token)
		}
		i := 0
		for i < len(items) && !past(key(items[i]), string(after), desc) {
			i++
		}
		items = items[i:]
	}
	if len(items) <= limit {
		return items, "", nil
	}
	items = items[:limit]
	return items, base64.RawURLEncoding.EncodeToString([]byte(key(items[limit-1]))), nil
}

func past(k, after string, desc bool) bool {
	if desc {
		return k < after
	}
	return k > after
}

type apiError struct {
	Status   int
	Message  string
	Reason   string
	Domain   string
	Metadata map[string]string
	// code, when set, is the google.rpc.Code the error carries in place of the one its status maps to.
	code int
}

func (e *apiError) Error() string { return fmt.Sprintf("%d %s", e.Status, e.Message) }

func invalid(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Message: fmt.Sprintf(format, args...)}
}

// failedPrecondition is the error a create's operation ends in when its network rules it out.
func failedPrecondition(format string, args ...any) *apiError {
	return &apiError{Status: http.StatusBadRequest, Message: fmt.Sprintf(format, args...), code: codeFailedPrecondition}
}

func notFound(resource string) *apiError {
	return &apiError{Status: http.StatusNotFound, Message: fmt.Sprintf("Resource '%s' was not found", resource)}
}

func alreadyExists(resource string) *apiError {
	return &apiError{Status: http.StatusConflict, Message: fmt.Sprintf("Resource '%s' already exists", resource)}
}

func unimplemented(r *http.Request) *apiError {
	return &apiError{Status: http.StatusNotFound, Message: "squall: " + r.Method + " " + r.URL.Path + " is not implemented"}
}

func notEnabled(consumer string) *apiError {
	number := strings.TrimPrefix(consumer, "projects/")
	activation := "https://console.developers.google.com/apis/api/" + service + "/overview?project=" + number
	return &apiError{
		Status: http.StatusForbidden,
		Message: fmt.Sprintf("%s has not been used in project %s before or it is disabled. Enable it by visiting %s then retry. "+
			"If you enabled this API recently, wait a few minutes for the action to propagate to our systems and retry.", serviceTitle, number, activation),
		Reason:   "SERVICE_DISABLED",
		Domain:   "googleapis.com",
		Metadata: map[string]string{"service": service, "serviceTitle": serviceTitle, "consumer": consumer, "containerInfo": number, "activationUrl": activation},
	}
}

func faultError(f fault.Fault) *apiError {
	return &apiError{
		Status:  cmp.Or(f.Status, http.StatusServiceUnavailable),
		Message: f.ErrorMessage(),
		Reason:  reason.UpperSnake(f.Reason),
		Domain:  service,
	}
}

const codeFailedPrecondition = 9

// rpcCodes follow Google's HTTP mapping of google.rpc.Code.
var rpcCodes = map[int]struct {
	code int
	name string
}{
	http.StatusBadRequest:          {3, "INVALID_ARGUMENT"},
	http.StatusUnauthorized:        {16, "UNAUTHENTICATED"},
	http.StatusForbidden:           {7, "PERMISSION_DENIED"},
	http.StatusNotFound:            {5, "NOT_FOUND"},
	http.StatusConflict:            {6, "ALREADY_EXISTS"},
	http.StatusPreconditionFailed:  {9, "FAILED_PRECONDITION"},
	http.StatusTooManyRequests:     {8, "RESOURCE_EXHAUSTED"},
	499:                            {1, "CANCELLED"},
	http.StatusInternalServerError: {13, "INTERNAL"},
	http.StatusNotImplemented:      {12, "UNIMPLEMENTED"},
	http.StatusServiceUnavailable:  {14, "UNAVAILABLE"},
	http.StatusGatewayTimeout:      {4, "DEADLINE_EXCEEDED"},
}

func rpcCode(status int) (int, string) {
	if c, ok := rpcCodes[status]; ok {
		return c.code, c.name
	}
	if status >= 500 {
		return 13, "INTERNAL"
	}
	return 2, "UNKNOWN"
}

// rpcStatus holds the HTTP status in an error response but the rpc code in an operation.
type rpcStatus struct {
	Code    int          `json:"code"`
	Message string       `json:"message"`
	Status  string       `json:"status,omitzero"`
	Details []*errorInfo `json:"details,omitzero"`
}

type errorInfo struct {
	Type     string            `json:"@type"`
	Reason   string            `json:"reason"`
	Domain   string            `json:"domain"`
	Metadata map[string]string `json:"metadata,omitzero"`
}

func (e *apiError) details() []*errorInfo {
	if e.Reason == "" {
		return nil
	}
	return []*errorInfo{{Type: "type.googleapis.com/google.rpc.ErrorInfo", Reason: e.Reason, Domain: e.Domain, Metadata: e.Metadata}}
}

func (e *apiError) operationStatus() *rpcStatus {
	code, _ := rpcCode(e.Status)
	return &rpcStatus{Code: cmp.Or(e.code, code), Message: e.Message, Details: e.details()}
}

func writeError(w http.ResponseWriter, e *apiError) {
	_, name := rpcCode(e.Status)
	writeJSON(w, e.Status, struct {
		Error rpcStatus `json:"error"`
	}{rpcStatus{Code: e.Status, Message: e.Message, Status: name, Details: e.details()}})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		panic("squall: encoding a response: " + err.Error())
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	// Once the status is sent, a client that went away is all a write error can mean.
	_, _ = w.Write(b)
}
