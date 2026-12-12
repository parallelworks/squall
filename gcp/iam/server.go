// Package iam is a stand-in for the IAM API's service accounts and their keys
// (iam.googleapis.com v1), for testing code that creates, looks up and
// deletes service accounts, or reads their keys, through the official client
// libraries.
//
// [Server] is an [http.Handler] that keeps service accounts and their keys in
// memory and answers the REST calls the Go client library makes. Serve it with
// [net/http/httptest] and point a client at it with iam.NewService,
// option.WithEndpoint(srv.URL) and option.WithoutAuthentication(). A
// [fault.Injector] makes chosen calls fail, including after they took effect,
// so tests can check that code which retries converges.
//
// It covers:
//
//   - service accounts: create, get, list, delete, undelete, enable, disable;
//   - their keys: get, list, delete.
//
// Other methods, such as patch, signBlob, getIamPolicy, keys.create and
// keys.upload, and the API's other resources, such as roles, answer 404.
// Where it differs from IAM:
//
//   - Projects are not created through the API: a test seeds them with
//     [WithProject] or [Server.PutProject], or links a gcp/resourcemanager
//     server with [WithResourceManager], whose projects are then this
//     server's too. A project is named by ID or number, and the server names
//     accounts by project ID, as the API does. A project the server does not
//     hold answers 403 PERMISSION_DENIED, as the API answers for a project
//     that does not exist or that the caller cannot see.
//   - An account is named projects/{project}/serviceAccounts/{email} or
//     projects/{project}/serviceAccounts/{uniqueId}, or with projects/- in
//     place of the project; another form, such as the bare account ID,
//     answers 400. An account the server does not hold answers 404 NOT_FOUND
//     under its project, and 403 PERMISSION_DENIED under projects/-, as the
//     API documents. An account is found only under its own project or
//     projects/-. create and list need a project, not projects/-.
//   - create takes accountId, displayName and description, and checks them as
//     the API documents: an ID of 6 to 30 lowercase letters, digits and
//     hyphens that starts with a letter and does not end with a hyphen, a
//     display name of at most 100 bytes and a description of at most 256. An
//     ID the project's live accounts hold answers 409 ALREADY_EXISTS. The
//     email is {id}@{project}.iam.gserviceaccount.com, the unique ID and
//     OAuth 2.0 client ID are the same 21-digit number, never reused, and the
//     etag is the constant the API answers in that deprecated field. Domain-
//     scoped projects are not supported.
//   - list answers a project's live accounts in order of email, 20 to a page
//     by default and at most 100, taking larger page sizes down to 100.
//   - A deleted account is gone from get, list and the keys methods, and its
//     ID is free for a new account with a new unique ID. undelete restores it
//     by unique ID for 30 days by the server's clock ([WithClock]), keys
//     included, and answers 400 FAILED_PRECONDITION if a live account holds
//     its email or the unique ID names a live account. An email is refused
//     with 400 rather than guessed at.
//   - enable and disable set the account's disabled field and change nothing
//     else; a disabled account can still be used through the API.
//   - An account has only the keys a test seeds with [Server.PutKey]; the API
//     also lists the system-managed keys Google makes. The server keeps no key
//     material, so keys.get refuses a publicKeyType other than TYPE_NONE with
//     400. keys.list takes keyTypes USER_MANAGED and SYSTEM_MANAGED, refusing
//     KEY_TYPE_UNSPECIFIED and a repeated type with 400, as the API
//     documents. Deleting a system-managed key is refused with 400
//     FAILED_PRECONDITION.
//   - Request fields are named in lowerCamelCase, as the client sends them;
//     unknown fields, and output-only fields in a create, are rejected with
//     400. The discovery document's standard parameters are accepted and
//     ignored, and an alt other than json is rejected with 400. Error
//     messages are the stand-in's own, except the API's permission and
//     already-exists messages.
//
// Fault method names are the API's method IDs, such as
// "iam.projects.serviceAccounts.get" and
// "iam.projects.serviceAccounts.keys.list". A call's resource is its path
// below /v1/ without its verb, as the request names it, such as
// "projects/-/serviceAccounts/sa@my-project.iam.gserviceaccount.com/keys", except a
// create's, which is the account it makes:
// "projects/{project}/serviceAccounts/{email}", by project ID when the server
// holds the project. [fault.FailOperation] fails a call as [fault.Reject]
// does, since none of these methods starts an operation.
//
// [WithPolicy] grants the caller a set of IAM permissions and refuses a call
// that needs one it lacks with 403 PERMISSION_DENIED, before any fault:
// iam.serviceAccounts.create, iam.serviceAccounts.get,
// iam.serviceAccounts.list, iam.serviceAccounts.delete,
// iam.serviceAccounts.undelete, iam.serviceAccounts.enable,
// iam.serviceAccounts.disable, iam.serviceAccountKeys.get,
// iam.serviceAccountKeys.list and iam.serviceAccountKeys.delete.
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
package iam

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/resourcemanager"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	maxBody = 1 << 20
	service = "iam.googleapis.com"
)

// Server is a stand-in for the IAM API's service accounts, safe for
// concurrent use. Create one with [New].
type Server struct {
	mux    *http.ServeMux
	faults *fault.Injector
	policy *access.Policy
	rm     *resourcemanager.Server
	now    func() time.Time
	seeds  []seedProject

	mu sync.Mutex
	// numbers maps project numbers to IDs, and ids IDs to numbers.
	numbers, ids map[string]string
	// accounts holds live accounts by email, and byUniqueID by unique ID.
	accounts, byUniqueID map[string]*account
	// deleted holds deleted accounts by unique ID until they can no longer be undeleted.
	deleted map[string]*account
	// deletions holds deletes in the order they happened, for purging.
	deletions []deletion
	nextID    uint64
	nextKey   uint64
}

type seedProject struct {
	id     string
	number int64
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithClock sets the clock for key validity and for how long a deleted
// account can be undeleted. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// WithProject seeds a project with ID id and number number. [New] panics if
// [Server.PutProject] would refuse it.
func WithProject(id string, number int64) Option {
	return func(s *Server) { s.seeds = append(s.seeds, seedProject{id, number}) }
}

// WithResourceManager makes the projects rm holds, named by ID or number,
// projects of this server too, looked up on each call.
func WithResourceManager(rm *resourcemanager.Server) Option {
	return func(s *Server) { s.rm = rm }
}

// New returns a server holding the projects its options seed, with no
// service accounts.
func New(opts ...Option) *Server {
	s := &Server{
		mux:        http.NewServeMux(),
		now:        time.Now,
		numbers:    map[string]string{},
		ids:        map[string]string{},
		accounts:   map[string]*account{},
		byUniqueID: map[string]*account{},
		deleted:    map[string]*account{},
	}
	for _, opt := range opts {
		opt(s)
	}
	for _, p := range s.seeds {
		if err := s.PutProject(p.id, p.number); err != nil {
			panic("squall: " + err.Error())
		}
	}
	s.registerRoutes()
	return s
}

// ServeHTTP answers an IAM REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

// PutProject adds the project with ID id and number number. It refuses an ID
// that is not 6 to 30 lowercase letters, digits or hyphens starting with a
// letter, a number that is not positive, and an ID or number the server
// holds for another project.
func (s *Server) PutProject(id string, number int64) error {
	if !validProjectID(id) {
		return fmt.Errorf("project ID %q is not 6 to 30 lowercase letters, digits or hyphens, starting with a letter and not ending with a hyphen", id)
	}
	if number <= 0 {
		return fmt.Errorf("project number %d is not positive", number)
	}
	n := strconv.FormatInt(number, 10)
	s.mu.Lock()
	defer s.mu.Unlock()
	if held, ok := s.numbers[n]; ok && held != id {
		return fmt.Errorf("project number %s belongs to %s", n, held)
	}
	if held, ok := s.ids[id]; ok && held != n {
		return fmt.Errorf("project %s is number %s", id, held)
	}
	s.numbers[n], s.ids[id] = id, n
	return nil
}

func validProjectID(id string) bool {
	if len(id) < 6 || len(id) > 30 || id[0] < 'a' || id[0] > 'z' || id[len(id)-1] == '-' {
		return false
	}
	return !strings.ContainsFunc(id, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-'
	})
}

// projectID resolves ref, a project ID or number, to the project's ID. The
// caller holds s.mu.
func (s *Server) projectID(ref string) (string, bool) {
	if id, ok := s.numbers[ref]; ok {
		return id, true
	}
	if _, ok := s.ids[ref]; ok {
		return ref, true
	}
	if s.rm != nil {
		if p, ok := s.rm.LookupProject(ref); ok {
			return p.ProjectID, true
		}
	}
	return "", false
}

// commonParams are the discovery document's standard parameters, and the $ spellings the client sends.
var commonParams = []string{
	"$.xgafv", "access_token", "alt", "callback", "fields", "key", "oauth_token", "prettyPrint", "quotaUser", "upload_protocol", "uploadType",
	"$alt", "$fields", "$prettyPrint",
}

// call is one request, with the project, account and key as its path names them.
type call struct {
	*http.Request
	project, account, key string
}

func (c *call) accountName() string {
	return "projects/" + c.project + "/serviceAccounts/" + c.account
}

func (c *call) keyName() string {
	return c.accountName() + "/keys/" + c.key
}

type handler func(c *call) (any, *apiError)

func (s *Server) registerRoutes() {
	const (
		accounts = "/v1/projects/{project}/serviceAccounts"
		account  = accounts + "/{account}"
		keys     = account + "/keys"
	)
	s.route("GET "+accounts, []string{"pageSize", "pageToken"}, func(w http.ResponseWriter, c *call) {
		s.serve(w, c, methodList, "projects/"+c.project+"/serviceAccounts", s.list)
	})
	s.route("POST "+accounts, nil, func(w http.ResponseWriter, c *call) {
		var req createRequest
		if err := readJSON(c.Request, &req); err != nil {
			writeError(w, err)
			return
		}
		s.serve(w, c, methodCreate, s.createResource(c.project, req.AccountID), func(c *call) (any, *apiError) { return s.create(c, req) })
	})
	s.route("GET "+account, nil, func(w http.ResponseWriter, c *call) {
		s.serveAccount(w, c, methodGet, s.get)
	})
	s.route("DELETE "+account, nil, func(w http.ResponseWriter, c *call) {
		s.serveAccount(w, c, methodDelete, s.delete)
	})
	verbs := map[string]struct {
		method string
		h      handler
	}{
		"undelete": {methodUndelete, s.undelete},
		"enable":   {methodEnable, s.enable},
		"disable":  {methodDisable, s.disable},
	}
	s.route("POST "+account, nil, func(w http.ResponseWriter, c *call) {
		ref, verb, _ := strings.Cut(c.account, ":")
		v, ok := verbs[verb]
		if !ok || ref == "" {
			writeError(w, unimplemented(c.Request))
			return
		}
		c.account = ref
		var req struct{}
		if err := readJSON(c.Request, &req); err != nil {
			writeError(w, err)
			return
		}
		s.serve(w, c, v.method, c.accountName(), v.h)
	})
	s.route("GET "+keys, []string{"keyTypes"}, func(w http.ResponseWriter, c *call) {
		s.serveAccount(w, c, methodKeyList, s.listKeys)
	})
	s.route("GET "+keys+"/{key}", []string{"publicKeyType"}, func(w http.ResponseWriter, c *call) {
		s.serveKey(w, c, methodKeyGet, s.getKey)
	})
	s.route("DELETE "+keys+"/{key}", nil, func(w http.ResponseWriter, c *call) {
		s.serveKey(w, c, methodKeyDelete, s.deleteKey)
	})
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, unimplemented(r))
	})
}

// route answers pattern, refusing a parameter params does not name before dispatch sees the call.
func (s *Server) route(pattern string, params []string, dispatch func(w http.ResponseWriter, c *call)) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		c := &call{Request: r, project: r.PathValue("project"), account: r.PathValue("account"), key: r.PathValue("key")}
		if err := checkParams(r, params); err != nil {
			writeError(w, err)
			return
		}
		dispatch(w, c)
	})
}

// serveAccount serves a method on an account, which answers 404 if a verb follows it.
func (s *Server) serveAccount(w http.ResponseWriter, c *call, method string, h handler) {
	if strings.Contains(c.account, ":") {
		writeError(w, unimplemented(c.Request))
		return
	}
	resource := c.accountName()
	if method == methodKeyList {
		resource += "/keys"
	}
	s.serve(w, c, method, resource, h)
}

func (s *Server) serveKey(w http.ResponseWriter, c *call, method string, h handler) {
	if strings.Contains(c.key, ":") {
		writeError(w, unimplemented(c.Request))
		return
	}
	s.serve(w, c, method, c.keyName(), h)
}

func (s *Server) serve(w http.ResponseWriter, c *call, method, resource string, h handler) {
	if s.policy != nil {
		if missing := s.policy.Check(access.Call{Method: method, Resource: resource, Needs: []string{permissions[method]}}); missing != nil {
			writeError(w, permissionDenied(permissions[method]))
			return
		}
	}
	f, _ := s.faults.Decide(fault.Call{Method: method, Resource: resource})
	reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation
	stub.Serve(w, c.Request, f, reject, "application/json; charset=UTF-8", func() { writeError(w, faultError(f)) }, func() (func(), bool) {
		body, err := h(c)
		if err == errNotHeld {
			err = permissionDenied(permissions[method])
		}
		if err != nil {
			return func() { writeError(w, err) }, false
		}
		return func() { writeJSON(w, http.StatusOK, body) }, true
	})
}

// errNotHeld is the error for a project the server does not hold, or an
// account under projects/- it does not hold; serve gives it the method's
// permission.
var errNotHeld = &apiError{Status: http.StatusForbidden, Message: "not held"}

// checkParams rejects a parameter the method does not take, as the API does.
func checkParams(r *http.Request, params []string) *apiError {
	q := r.URL.Query()
	for _, name := range slices.Sorted(maps.Keys(q)) {
		if !slices.Contains(commonParams, name) && !slices.Contains(params, name) {
			return invalid("Invalid JSON payload received. Unknown name %q: Cannot bind query parameter. Field %q could not be found in request message.", name, name)
		}
	}
	for _, name := range []string{"$alt", "alt"} {
		if alt := q.Get(name); alt != "" && alt != "json" {
			return invalid("squall: %s=%s is not supported", name, alt)
		}
	}
	return nil
}

func readJSON(r *http.Request, v any) *apiError {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return invalid("reading the request body: %v", err)
	}
	if len(body) > maxBody {
		return invalid("squall: bodies are limited to %d bytes", maxBody)
	}
	if strings.TrimSpace(string(body)) == "" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("Invalid JSON payload received. %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return invalid("Invalid JSON payload received. Data after the top-level value.")
	}
	return nil
}
