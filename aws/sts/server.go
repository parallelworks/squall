// Package sts is a stand-in for the AWS Security Token Service API, for
// testing code that asks which account and principal its credentials reach.
//
// [Server] is an [http.Handler] that answers the STS Query API: form-encoded
// calls with an Action and Version 2011-06-15, answered in STS's XML. Serve
// it with [net/http/httptest] and point a client at it with the SDK's base
// endpoint setting, or the AWS_ENDPOINT_URL_STS or AWS_ENDPOINT_URL
// environment variable, and any static credentials. A [fault.Injector] makes
// chosen calls fail.
//
// It covers GetCallerIdentity. Other actions, AssumeRole among them, answer
// 404 with the code InvalidAction. Where it differs from STS:
//
//   - Signatures are not checked, though a request must carry SigV4
//     credentials. The access key ID in their scope picks the caller:
//     [WithAccessKey] gives one key an identity, and every other key has the
//     identity [WithCaller] sets, by default the IAM user
//     arn:aws:iam::123456789012:user/squall with user ID
//     AIDACKCEVSQ6C2EXAMPLE. The region is not checked.
//   - No key is refused. A fault whose Reason is InvalidClientTokenId or
//     SignatureDoesNotMatch, with status 403, stands in for keys STS does not
//     accept, and one a rule's Resource names fails only that key.
//   - GetCallerIdentity takes no parameters; any other is rejected with 400
//     InvalidParameterValue rather than ignored. It needs no permission, as
//     STS documents, so the server takes no access policy.
//
// Fault method names are "sts." and the action, such as
// "sts.GetCallerIdentity". A call's resource is the access key ID that
// signed it. A fault's Reason is the error code, except that the fault
// package's generic reasons become InternalFailure (500), ServiceUnavailable
// (503) and Throttling (always 400).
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
package sts

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	apiVersion = "2011-06-15"
	namespace  = "https://sts.amazonaws.com/doc/" + apiVersion + "/"

	maxBody = 1 << 20
)

// Identity is who a set of credentials reaches, as GetCallerIdentity
// reports it.
type Identity struct {
	// Account is the 12-digit account ID.
	Account string
	// ARN is the principal's ARN, such as arn:aws:iam::123456789012:user/ci,
	// or arn:aws:sts::123456789012:assumed-role/ci/session for a role
	// session.
	ARN string
	// UserID is the principal's unique ID, such as AIDACKCEVSQ6C2EXAMPLE for
	// a user, or the role's ID and the session name for a role session.
	UserID string
}

func (id Identity) check() error {
	switch {
	case len(id.Account) != 12 || strings.ContainsFunc(id.Account, func(c rune) bool { return c < '0' || c > '9' }):
		return fmt.Errorf("account ID %q is not 12 digits", id.Account)
	case !strings.HasPrefix(id.ARN, "arn:") || !strings.Contains(id.ARN, ":"+id.Account+":"):
		return fmt.Errorf("ARN %q is not an ARN in account %s", id.ARN, id.Account)
	case id.UserID == "":
		return fmt.Errorf("identity %s has no user ID", id.ARN)
	}
	return nil
}

// Server is a stand-in for the AWS STS API. Create one with [New]. It is
// safe for concurrent use.
type Server struct {
	faults   *fault.Injector
	caller   Identity
	keys     map[string]Identity
	requests atomic.Uint64
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithCaller sets the identity of every access key that [WithAccessKey] does
// not name. [New] panics if id's Account is not 12 digits, its ARN is not an
// ARN in that account, or it has no UserID.
func WithCaller(id Identity) Option {
	return func(s *Server) { s.caller = id }
}

// WithAccessKey gives the access key ID accessKeyID the identity id, so a
// test can hold keys of several principals or accounts. [New] panics if id
// is not valid, as for [WithCaller].
func WithAccessKey(accessKeyID string, id Identity) Option {
	return func(s *Server) { s.keys[accessKeyID] = id }
}

// New returns a server that answers for the identities its options set.
func New(opts ...Option) *Server {
	s := &Server{
		caller: Identity{Account: "123456789012", ARN: "arn:aws:iam::123456789012:user/squall", UserID: "AIDACKCEVSQ6C2EXAMPLE"},
		keys:   map[string]Identity{},
	}
	for _, opt := range opts {
		opt(s)
	}
	if err := s.caller.check(); err != nil {
		panic("squall: " + err.Error())
	}
	for _, k := range slices.Sorted(maps.Keys(s.keys)) {
		if err := s.keys[k].check(); err != nil {
			panic("squall: access key " + k + ": " + err.Error())
		}
	}
	return s
}

// Caller returns the identity of the access key ID accessKeyID.
func (s *Server) Caller(accessKeyID string) Identity {
	if id, ok := s.keys[accessKeyID]; ok {
		return id
	}
	return s.caller
}

type callerIdentityResult struct {
	Arn     string `xml:"Arn"`
	UserID  string `xml:"UserId"`
	Account string `xml:"Account"`
}

// ServeHTTP answers an STS Query API call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	requestID := s.requestID()
	w.Header().Set("x-amzn-RequestId", requestID)
	name, key, err := s.parse(w, r)
	if err != nil {
		writeError(w, requestID, err)
		return
	}
	f, _ := s.faults.Decide(fault.Call{Method: "sts." + name, Resource: key})
	reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation
	stub.Serve(w, r, f, reject, "text/xml", func() { writeError(w, requestID, faultError(f)) }, func() (func(), bool) {
		id := s.Caller(key)
		return func() {
			writeResult(w, name, requestID, callerIdentityResult{Arn: id.ARN, UserID: id.UserID, Account: id.Account})
		}, true
	})
}

// parse reads a call to GetCallerIdentity, the one action served, and the
// access key ID that signed it.
func (s *Server) parse(w http.ResponseWriter, r *http.Request) (string, string, *apiError) {
	if r.URL.Path != "/" {
		return "", "", newError(http.StatusNotFound, "InvalidAction", "squall: no STS action is served at %s", r.URL.Path)
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		return "", "", newError(http.StatusBadRequest, "MalformedQueryString", "The request could not be parsed: %v", err)
	}
	key, err := accessKeyOf(r)
	if err != nil {
		return "", "", err
	}
	name := r.Form.Get("Action")
	if name == "" {
		return "", "", newError(http.StatusBadRequest, "MissingAction", "The request must contain the parameter Action")
	}
	switch v := r.Form.Get("Version"); v {
	case apiVersion:
	case "":
		return "", "", newError(http.StatusBadRequest, "MissingParameter", "The request must contain the parameter Version")
	default:
		return "", "", newError(http.StatusBadRequest, "InvalidParameterValue", "The requested version (%s) of service AWSSecurityTokenServiceV20110615 does not exist", v)
	}
	if name != "GetCallerIdentity" {
		return "", "", newError(http.StatusNotFound, "InvalidAction", "Could not find operation %s for version %s", name, apiVersion)
	}
	for _, k := range slices.Sorted(maps.Keys(r.Form)) {
		if k != "Action" && k != "Version" && !strings.HasPrefix(k, "X-Amz-") {
			return "", "", newError(http.StatusBadRequest, "InvalidParameterValue", "squall: %s does not support the parameter %s", name, k)
		}
	}
	return name, key, nil
}

// accessKeyOf reads the access key ID from the SigV4 credential scope,
// "AKID/20260101/us-east-1/sts/aws4_request", without checking the signature.
func accessKeyOf(r *http.Request) (string, *apiError) {
	credential := r.Form.Get("X-Amz-Credential")
	if h := r.Header.Get("Authorization"); h != "" {
		algorithm, fields, _ := strings.Cut(h, " ")
		if algorithm != "AWS4-HMAC-SHA256" {
			return "", newError(http.StatusBadRequest, "IncompleteSignature", "Unsupported signing algorithm %q", algorithm)
		}
		for field := range strings.SplitSeq(fields, ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(field), "Credential="); ok {
				credential = v
			}
		}
	}
	if credential == "" {
		return "", newError(http.StatusForbidden, "MissingAuthenticationToken", "Missing Authentication Token")
	}
	scope := strings.Split(credential, "/")
	if len(scope) != 5 || scope[0] == "" || scope[4] != "aws4_request" {
		return "", newError(http.StatusBadRequest, "IncompleteSignature", "The credential scope %q is malformed.", credential)
	}
	return scope[0], nil
}

// requestID returns a fresh request ID in the UUID form the API uses.
func (s *Server) requestID() string {
	n := s.requests.Add(1)
	return fmt.Sprintf("%08x-0000-4000-8000-%012x", n>>48, n&(1<<48-1))
}
