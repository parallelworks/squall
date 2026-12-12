package oci

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	defaultMaxBody = 1 << 20
	retryTokenTTL  = 24 * time.Hour
)

// Service serves the routes of one OCI API. It checks each request's
// signature, replays a create retried with the same opc-retry-token, and runs
// the call under the fault the injector decides. Create one with
// [NewService].
type Service struct {
	mux     *http.ServeMux
	prefix  string
	faults  *fault.Injector
	keys    Keys
	now     func() time.Time
	maxBody int64

	mu       sync.Mutex
	requests uint64
	tokens   map[string]retryEntry
}

type retryEntry struct {
	op    string
	hash  [32]byte
	at    time.Time
	reply recorded
}

type recorded struct {
	status int
	header http.Header
	body   []byte
}

// NewService returns a service whose call resources are their paths below
// prefix, such as "/20160918/". With keys nil, signatures are not checked.
// A call to a path no route serves answers 404 once it is authenticated.
func NewService(prefix string, faults *fault.Injector, keys Keys, now func() time.Time) *Service {
	s := &Service{mux: http.NewServeMux(), prefix: prefix, faults: faults, keys: keys, now: now, maxBody: defaultMaxBody, tokens: map[string]retryEntry{}}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if s.keys != nil {
			body, err := io.ReadAll(io.LimitReader(r.Body, s.maxBody))
			if err != nil {
				WriteError(w, CannotParseRequest("Reading the request body: %v", err))
				return
			}
			if _, aerr := s.authenticate(r, body, true); aerr != nil {
				WriteError(w, aerr)
				return
			}
		}
		WriteError(w, Unimplemented(r))
	})
	return s
}

// SetMaxBody sets the largest request body the service reads.
func (s *Service) SetMaxBody(n int64) { s.maxBody = n }

// Call is one authenticated request.
type Call struct {
	R    *http.Request
	Body []byte
	// Method is the call's fault and access method name, such as
	// core.instances.launch.
	Method string
	// Resource is the call's path below the service's prefix.
	Resource  string
	Principal Principal
	// Fail, when set, is a fault.FailOperation the handler accepts the call
	// under, letting the change it starts fail.
	Fail *fault.Fault
}

// Check asks policy whether the call may act on resource with needs, and
// returns the permissions it lacks.
func (c *Call) Check(policy *access.Policy, resource string, needs ...string) []string {
	return policy.Check(access.Call{Method: c.Method, Resource: resource, Needs: needs})
}

// IfMatch refuses a change when the call's If-Match header is set and is not
// etag.
func (c *Call) IfMatch(etag string) *Error {
	if m := c.R.Header.Get("If-Match"); m != "" && m != "*" && m != etag {
		return NoEtagMatch()
	}
	return nil
}

// Reply is how a call answers.
type Reply struct {
	Status int
	// Body is answered as JSON, or Raw as it is with ContentType.
	Body        any
	Raw         []byte
	ContentType string
	ETag        string
	NextPage    string
	Header      map[string]string
}

// Route is one operation of the API.
type Route struct {
	// Pattern is the ServeMux pattern, such as "POST /20160918/instances".
	Pattern string
	// Method is the fault and access method name.
	Method string
	Handle func(*Call) (Reply, *Error)
	// Retry makes a create retried with the same opc-retry-token answer as
	// the first did, without acting again.
	Retry bool
	// BodyUnsigned accepts a signature that leaves out the body, as Object
	// Storage takes for uploads.
	BodyUnsigned bool
	// Async accepts the call under fault.FailOperation, which the handler
	// sees as Call.Fail; otherwise that fault rejects the call.
	Async bool
}

// Handle serves routes.
func (s *Service) Handle(routes ...Route) {
	for _, rt := range routes {
		s.mux.HandleFunc(rt.Pattern, func(w http.ResponseWriter, r *http.Request) { s.serve(w, r, rt) })
	}
}

// ServeHTTP answers a call with an opc-request-id, echoing the client's, and
// echoes an opc-client-request-id.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests++
	id := fmt.Sprintf("%032X", s.requests)
	s.mu.Unlock()
	if client := r.Header.Get("opc-request-id"); client != "" {
		id = client + "/" + id
	}
	w.Header().Set("opc-request-id", id)
	if client := r.Header.Get("opc-client-request-id"); client != "" {
		w.Header().Set("opc-client-request-id", client)
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Service) serve(w http.ResponseWriter, r *http.Request, rt Route) {
	body, err := io.ReadAll(io.LimitReader(r.Body, s.maxBody+1))
	if err != nil {
		WriteError(w, CannotParseRequest("Reading the request body: %v", err))
		return
	}
	if int64(len(body)) > s.maxBody {
		WriteError(w, Errorf(http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "The request body is larger than %d bytes.", s.maxBody))
		return
	}
	c := &Call{R: r, Body: body, Method: rt.Method, Resource: strings.TrimPrefix(r.URL.Path, s.prefix)}
	if s.keys != nil {
		p, aerr := s.authenticate(r, body, rt.BodyUnsigned)
		if aerr != nil {
			WriteError(w, aerr)
			return
		}
		c.Principal = p
	}
	token := ""
	if rt.Retry {
		token = r.Header.Get("opc-retry-token")
	}
	f, _ := s.faults.Decide(fault.Call{Method: rt.Method, Resource: c.Resource})
	reject := f.Mode == fault.ModeReject || (f.Mode == fault.ModeFailOperation && !rt.Async)
	if f.Mode == fault.ModeFailOperation && rt.Async {
		c.Fail = &f
	}
	stub.Serve(w, r, f, reject, "application/json", func() { WriteError(w, FaultError(f)) }, func() (func(), bool) {
		if token != "" {
			if rec, ok, terr := s.replay(token, r, body); terr != nil {
				return func() { WriteError(w, terr) }, false
			} else if ok {
				return func() { write(w, rec) }, true
			}
		}
		reply, herr := rt.Handle(c)
		if herr != nil {
			return func() { WriteError(w, herr) }, false
		}
		rec := encode(reply)
		if token != "" {
			s.remember(token, r, body, rec)
		}
		return func() { write(w, rec) }, true
	})
}

func (s *Service) authenticate(r *http.Request, body []byte, bodyUnsigned bool) (Principal, *Error) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return Principal{}, NotAuthenticated()
	}
	sig, err := ParseSignature(h)
	if err != nil {
		return Principal{}, NotAuthenticated()
	}
	p, ok := sig.Principal()
	if !ok {
		return Principal{}, NotAuthenticated()
	}
	key, ok := s.keys.PublicKey(sig.KeyID)
	if !ok || sig.Verify(r, body, key, bodyUnsigned) != nil {
		return Principal{}, NotAuthenticated()
	}
	return p, nil
}

func retryOp(r *http.Request) string { return r.Method + " " + r.URL.RequestURI() }

func (s *Service) replay(token string, r *http.Request, body []byte) (recorded, bool, *Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.tokens[token]
	if !ok || s.now().Sub(e.at) >= retryTokenTTL {
		return recorded{}, false, nil
	}
	if e.op != retryOp(r) || e.hash != sha256.Sum256(body) {
		return recorded{}, false, Errorf(http.StatusConflict, "InvalidatedRetryToken", "The retry token was used with a different request.")
	}
	return e.reply, true, nil
}

func (s *Service) remember(token string, r *http.Request, body []byte, rec recorded) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	maps.DeleteFunc(s.tokens, func(_ string, e retryEntry) bool { return now.Sub(e.at) >= retryTokenTTL })
	s.tokens[token] = retryEntry{op: retryOp(r), hash: sha256.Sum256(body), at: now, reply: rec}
}

func encode(reply Reply) recorded {
	rec := recorded{status: reply.Status, header: http.Header{}}
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	switch {
	case reply.Raw != nil:
		rec.body = reply.Raw
		rec.header.Set("Content-Type", reply.ContentType)
	case reply.Body != nil:
		var buf bytes.Buffer
		if err := json.NewEncoder(&buf).Encode(reply.Body); err != nil {
			panic("squall: encoding a response: " + err.Error())
		}
		rec.body = bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
		rec.header.Set("Content-Type", "application/json")
	}
	if reply.ETag != "" {
		rec.header.Set("etag", reply.ETag)
	}
	if reply.NextPage != "" {
		rec.header.Set("opc-next-page", reply.NextPage)
	}
	for k, v := range reply.Header {
		rec.header.Set(k, v)
	}
	return rec
}

func write(w http.ResponseWriter, rec recorded) {
	maps.Copy(w.Header(), rec.header)
	w.WriteHeader(rec.status)
	if rec.body != nil {
		_, _ = w.Write(rec.body)
	}
}
