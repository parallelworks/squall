// Package iam is a stand-in for the AWS Identity and Access Management API,
// for testing code that manages roles and checks its own permissions through
// the official SDKs.
//
// [Server] is an [http.Handler] that keeps IAM roles in memory and answers
// the IAM Query API: form-encoded calls with an Action and Version
// 2010-05-08, answered in IAM's XML. Serve it with [net/http/httptest] and
// point a client at it with the SDK's base endpoint setting, or the
// AWS_ENDPOINT_URL_IAM or AWS_ENDPOINT_URL environment variable, and any
// static credentials. A [fault.Injector] makes chosen calls fail, including
// after they took effect, so tests can check that code which retries
// converges.
//
// It covers roles (CreateRole, GetRole, DeleteRole), their managed policies
// (AttachRolePolicy, DetachRolePolicy, ListAttachedRolePolicies) and the
// policy simulator (SimulatePrincipalPolicy), with the real API's error
// codes. Other actions answer 404 with the code InvalidAction. Where it
// differs from IAM:
//
//   - Signatures are not checked, though a request must carry SigV4
//     credentials. There is one account, 123456789012 unless [WithAccount]
//     sets another, in the aws partition.
//   - Parameters are checked against the API reference's lengths, patterns
//     and ranges and fail with ValidationError in the "N validation errors
//     detected" form. A parameter the server does not support, such as
//     CreateRole's PermissionsBoundary, is rejected with 400 InvalidInput
//     rather than ignored.
//   - Role names are unique without regard to case, and GetRole finds a role
//     by any case of its name (inferred from the reference's rule that names
//     are not distinguished by case). A role records its path, trust policy,
//     description, maximum session duration and tags, and reports no last
//     use. The trust policy is returned URL-encoded, as IAM returns policy
//     documents. It must be a JSON policy whose statements have an Effect of
//     Allow or Deny, a Principal or NotPrincipal and an Action or NotAction,
//     and no Resource, else it fails with MalformedPolicyDocument; principals
//     are not checked. A trust policy over 2,048 characters, not counting
//     white space, fails with LimitExceeded, as the default quota does.
//   - Instance profiles, permissions boundaries and service-linked roles are
//     not modeled, nor are inline policies beyond those
//     [Server.PutPrincipalPolicy] gives a principal for simulation, so
//     DeleteRole fails with DeleteConflict only while managed policies are
//     attached.
//   - Managed policies are not created through the API. Any well-formed AWS
//     managed policy ARN, arn:aws:iam::aws:policy/ and a path and name,
//     attaches, so a typo in one is not caught; a customer managed policy in
//     the account attaches once [Server.PutPolicy] holds it. Any other
//     policy fails with NoSuchEntity. Attaching a policy the role has
//     succeeds and changes nothing, and a role holds 10 managed policies
//     unless [WithAttachedPolicyLimit] sets another quota.
//   - ListAttachedRolePolicies lists a role's policies ordered by ARN, 100 to
//     a page unless MaxItems says otherwise. Its Marker is the stand-in's own
//     opaque value.
//
// SimulatePrincipalPolicy:
//
//   - It answers for a user, group or role that [WithPrincipal] or
//     [Server.PutPrincipal] grants an [access.Policy], or that
//     [WithPrincipalPolicy] or [Server.PutPrincipalPolicy] gives inline
//     policies: JSON identity policies whose statements Allow or Deny an
//     Action or NotAction on the Resource "*". As IAM's policy evaluation
//     logic decides, each of ActionNames is explicitDeny when a Deny
//     statement covers it, even if a statement or the grant allows it,
//     allowed when an Allow statement or the grant covers it, and
//     implicitDeny otherwise. Statements match actions without regard to
//     case, with IAM's * and ? wildcards. A role the server holds that has
//     neither a grant nor inline policies is denied every action, since the
//     managed policies attached to it are only names. A principal is found by
//     its kind and name, without regard to case or path; another one fails
//     with NoSuchEntity, and an ARN that names no user, group or role, such
//     as an assumed role's or the root user's, with InvalidInput. Conditions,
//     resources other than "*", managed policies' documents, permissions
//     boundaries, service control policies and the policies of a user's
//     groups are not modeled.
//   - Each action gets one result for the resource "*", in the order given,
//     with no missing context values. Its MatchedStatements are the inline
//     policy statements that decided it, only the Deny statements when any
//     applies, each with the policy's name as SourcePolicyId and the
//     principal's kind (user, group or role) as SourcePolicyType, as IAM
//     reports an inline policy. An action the access.Policy grant alone
//     allows matches no statement. A statement's StartPosition is just after
//     the [ or , before it, or the : of a lone Statement, and its EndPosition
//     just after its closing brace, lines and columns counted from 1
//     (inferred from the AWS CLI reference's example). An action name with a
//     wildcard (* or ?) or without a service prefix fails with InvalidInput;
//     the message is the stand-in's own. ResourceArns, ResourcePolicy,
//     PolicyInputList, ContextEntries and the other optional inputs are
//     rejected as unsupported.
//   - A principal's grant and inline policies decide only what
//     SimulatePrincipalPolicy answers. What a caller may do, on this server
//     or another AWS stand-in, is what that server's WithPolicy option
//     grants, and an [access.Policy] has no Deny, so an explicit deny shows
//     only in simulation.
//   - Results page 100 to a response unless MaxItems sets 1 to 1,000, with
//     IsTruncated and a Marker for the rest, as the API reference describes.
//     The Marker is the stand-in's own opaque value, good for the same
//     ActionNames.
//
// [WithPolicy] grants the caller a set of IAM actions and refuses a call that
// needs one it lacks with 403 AccessDenied, before any fault. A call needs
// iam: and its action, and CreateRole with tags also needs iam:TagRole
// (inferred: IAM documents iam:TagRole as the permission that adds tags to a
// role). Actions are not checked against the resources they act on or
// against condition keys: a grant covers every resource.
//
// Fault method names are "iam." and the action, such as "iam.CreateRole". A
// call's resource is the role name it acts on, as sent, and for
// SimulatePrincipalPolicy the PolicySourceArn. IAM has no long-running
// operations, so [fault.ModeFailOperation] fails a call as [fault.ModeReject]
// does. A fault's Reason is the error code, except that the fault package's
// generic reasons become ServiceFailure (500), ServiceUnavailable (503) and
// Throttling (always 400, as IAM throttles).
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
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	apiVersion = "2010-05-08"
	namespace  = "https://iam.amazonaws.com/doc/" + apiVersion + "/"

	maxBody = 1 << 20

	defaultAccount             = "123456789012"
	defaultAttachedPolicyLimit = 10
)

// Server is a stand-in for the AWS IAM API. Create one with [New]. It is safe
// for concurrent use.
type Server struct {
	faults              *fault.Injector
	policy              *access.Policy
	account             string
	attachedPolicyLimit int
	now                 func() time.Time
	seeds               []func() error
	actions             map[string]action
	requests            atomic.Uint64

	mu         sync.Mutex
	nextID     uint64
	roles      map[string]*Role
	policies   map[string]bool
	principals map[string]*principal
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithClock sets the clock for role creation dates. The default is time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) { s.now = now }
}

// WithAccount sets the 12-digit ID of the account the server stands for,
// which its roles' ARNs name. The default is 123456789012. [New] panics if id
// is not 12 digits.
func WithAccount(id string) Option {
	return func(s *Server) { s.account = id }
}

// WithAttachedPolicyLimit caps the managed policies a role may have
// attached, as the account quota does. AttachRolePolicy past it fails with
// LimitExceeded. The default is 10, IAM's default quota; 0 or less is no
// limit.
func WithAttachedPolicyLimit(n int) Option {
	return func(s *Server) { s.attachedPolicyLimit = n }
}

// New returns a server holding no roles and the principals its options grant.
func New(opts ...Option) *Server {
	s := &Server{
		account:             defaultAccount,
		attachedPolicyLimit: defaultAttachedPolicyLimit,
		now:                 time.Now,
		roles:               map[string]*Role{},
		policies:            map[string]bool{},
		principals:          map[string]*principal{},
	}
	for _, opt := range opts {
		opt(s)
	}
	if !validAccount(s.account) {
		panic(fmt.Sprintf("squall: account ID %q is not 12 digits", s.account))
	}
	for _, seed := range s.seeds {
		if err := seed(); err != nil {
			panic("squall: " + err.Error())
		}
	}
	roleTarget := func(p *params) string { return p.values.Get("RoleName") }
	s.actions = map[string]action{
		"CreateRole":               {roleTarget, s.createRole},
		"GetRole":                  {roleTarget, s.getRole},
		"DeleteRole":               {roleTarget, s.deleteRole},
		"AttachRolePolicy":         {roleTarget, s.attachRolePolicy},
		"DetachRolePolicy":         {roleTarget, s.detachRolePolicy},
		"ListAttachedRolePolicies": {roleTarget, s.listAttachedRolePolicies},
		"SimulatePrincipalPolicy":  {func(p *params) string { return p.values.Get("PolicySourceArn") }, s.simulatePrincipalPolicy},
	}
	return s
}

// action answers one IAM action. target names the call's resource for the
// fault injector and the policy. handle returns nil for an action that
// returns nothing.
type action struct {
	target func(p *params) string
	handle func(p *params) (any, *apiError)
}

// ServeHTTP answers an IAM Query API call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	requestID := s.requestID()
	w.Header().Set("x-amzn-RequestId", requestID)
	name, a, p, err := s.parse(w, r)
	if err != nil {
		writeError(w, requestID, err)
		return
	}
	resource := a.target(p)
	if s.policy != nil {
		if missing := s.policy.Check(access.Call{Method: "iam." + name, Resource: resource, Needs: needs(name, p)}); missing != nil {
			writeError(w, requestID, s.accessDenied(missing[0], name, resource))
			return
		}
	}
	f, _ := s.faults.Decide(fault.Call{Method: "iam." + name, Resource: resource})
	reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation
	stub.Serve(w, r, f, reject, "text/xml", func() { writeError(w, requestID, faultError(f)) }, func() (func(), bool) {
		result, err := a.handle(p)
		if err != nil {
			return func() { writeError(w, requestID, err) }, false
		}
		return func() { writeResult(w, name, requestID, result) }, true
	})
}

func (s *Server) parse(w http.ResponseWriter, r *http.Request) (string, action, *params, *apiError) {
	if r.URL.Path != "/" {
		return "", action{}, nil, newError(http.StatusNotFound, "InvalidAction", "squall: no IAM action is served at %s", r.URL.Path)
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := r.ParseForm(); err != nil {
		return "", action{}, nil, newError(http.StatusBadRequest, "MalformedQueryString", "The request could not be parsed: %v", err)
	}
	if err := checkCredentials(r); err != nil {
		return "", action{}, nil, err
	}
	name := r.Form.Get("Action")
	if name == "" {
		return "", action{}, nil, newError(http.StatusBadRequest, "MissingAction", "The request must contain the parameter Action")
	}
	switch v := r.Form.Get("Version"); v {
	case apiVersion:
	case "":
		return "", action{}, nil, newError(http.StatusBadRequest, "MissingParameter", "The request must contain the parameter Version")
	default:
		return "", action{}, nil, newError(http.StatusBadRequest, "InvalidParameterValue", "The requested version (%s) of service AWSIdentityManagementV20100508 does not exist", v)
	}
	a, ok := s.actions[name]
	if !ok {
		return "", action{}, nil, newError(http.StatusNotFound, "InvalidAction", "Could not find operation %s for version %s", name, apiVersion)
	}
	return name, a, newParams(name, r.Form), nil
}

// checkCredentials requires a SigV4 credential scope,
// "AKID/20260101/us-east-1/iam/aws4_request", without checking the signature.
func checkCredentials(r *http.Request) *apiError {
	credential := r.Form.Get("X-Amz-Credential")
	if h := r.Header.Get("Authorization"); h != "" {
		algorithm, fields, _ := strings.Cut(h, " ")
		if algorithm != "AWS4-HMAC-SHA256" {
			return newError(http.StatusBadRequest, "IncompleteSignature", "Unsupported signing algorithm %q", algorithm)
		}
		for field := range strings.SplitSeq(fields, ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(field), "Credential="); ok {
				credential = v
			}
		}
	}
	if credential == "" {
		return newError(http.StatusForbidden, "MissingAuthenticationToken", "Missing Authentication Token")
	}
	if scope := strings.Split(credential, "/"); len(scope) != 5 || scope[0] == "" || scope[4] != "aws4_request" {
		return newError(http.StatusBadRequest, "IncompleteSignature", "The credential scope %q is malformed.", credential)
	}
	return nil
}

// requestID returns a fresh request ID in the UUID form the API uses.
func (s *Server) requestID() string {
	n := s.requests.Add(1)
	return fmt.Sprintf("%08x-0000-4000-8000-%012x", n>>48, n&(1<<48-1))
}

// newID returns a fresh unique ID, prefix and 17 uppercase letters and
// digits, as IAM's are. The caller holds s.mu.
func (s *Server) newID(prefix string) string {
	s.nextID++
	const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	var b [17]byte
	n := s.nextID
	for i := len(b) - 1; i >= 0; i-- {
		b[i] = digits[n%36]
		n /= 36
	}
	return prefix + string(b[:])
}

func validAccount(id string) bool {
	return len(id) == 12 && !strings.ContainsFunc(id, func(c rune) bool { return c < '0' || c > '9' })
}
