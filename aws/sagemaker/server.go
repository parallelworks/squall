// Package sagemaker is a stand-in for the Amazon SageMaker AI API, for
// testing code that manages SageMaker Studio domains, and what hangs off
// them, through the official SDKs.
//
// [Server] is an [http.Handler] that keeps SageMaker resources in memory and
// answers the AWS JSON 1.1 protocol, with the operation in the X-Amz-Target
// header (SageMaker.CreateDomain, say). Serve it with [net/http/httptest] and
// point a client at it with the SDK's base endpoint setting, or the
// AWS_ENDPOINT_URL_SAGEMAKER or AWS_ENDPOINT_URL environment variable, and
// any static credentials. A [fault.Injector] makes chosen calls fail,
// including after they took effect, so tests can check that code which
// retries converges.
//
// It covers Studio domains (CreateDomain, DescribeDomain, ListDomains,
// DeleteDomain), user profiles (CreateUserProfile, DescribeUserProfile,
// ListUserProfiles, DeleteUserProfile), spaces (ListSpaces, DeleteSpace),
// apps (ListApps, DeleteApp), endpoints (ListEndpoints, DeleteEndpoint),
// feature groups (ListFeatureGroups, DeleteFeatureGroup), monitoring
// schedules (ListMonitoringSchedules, DeleteMonitoringSchedule), tags
// (ListTags) and CreatePresignedDomainUrl, with the real API's error types.
// Other operations, CreateSpace, CreateApp, AddTags and the Update
// operations among them, answer 404 with the code UnknownOperationException.
// Where it differs from SageMaker:
//
//   - Signatures are not checked. The region comes from the credential scope
//     of the SigV4 Authorization header, and each region keeps its own
//     resources; a request without one fails with 403
//     MissingAuthenticationTokenException. There is one account,
//     123456789012 unless [WithAccount] sets another, and ARNs are in the
//     aws partition.
//   - Request bodies must be JSON objects of the operation's input, up to
//     1 MiB. A member the stand-in does not know fails with
//     ValidationException rather than being ignored, and malformed JSON with
//     SerializationException. Members are checked against the API
//     reference's lengths, patterns, ranges and enumerations, failing with
//     ValidationException in the "N validation errors detected" form.
//   - The settings objects (DefaultUserSettings, DomainSettings,
//     DefaultSpaceSettings and a profile's UserSettings) are recorded as
//     sent and described as sent, not merged with the domain's defaults.
//     Only the execution role and security groups of DefaultUserSettings,
//     DefaultSpaceSettings and UserSettings, and DomainSettings'
//     SecurityGroupIds, are read and checked.
//   - CreateDomain needs a VpcId, SubnetIds and an ExecutionRole in
//     DefaultUserSettings, and fails with ValidationException without them,
//     as SageMaker does outside Unified Studio. Domain names are not unique,
//     as in SageMaker. A domain gets an ID such as d-000000000001, the URL
//     https://{id}.studio.{region}.sagemaker.aws, a home EFS file system ID
//     (unless HomeEfsFileSystemCreation is Disabled) and a
//     SecurityGroupIdForDomainBoundary, all made up: no file system or
//     security group exists anywhere, and the NFS security groups SageMaker
//     makes in the VPC are not modeled. AppNetworkAccessType is
//     PublicInternetOnly and TagPropagation DISABLED unless set; tags do not
//     propagate. There is no domain quota unless [WithDomainLimit] sets one;
//     past it CreateDomain fails with ResourceLimitExceeded in SageMaker's
//     quota wording. [WithRoleCheck] makes CreateDomain and
//     CreateUserProfile fail with the ValidationException that names
//     sts:AssumeRole for an execution role, in any of their settings, that
//     SageMaker cannot assume; without it every role passes. SSO domains are
//     accepted, but no IAM Identity Center application is made for them.
//   - Domains, user profiles, spaces, apps, endpoints, feature groups and
//     monitoring schedules move between the states the API lists for them,
//     such as Pending to InService and Deleting to gone, when describes and
//     lists see them: by default the first look after a change shows the
//     state it settles in. [WithSettleAfter] holds them in transition for
//     more looks, or until [Server.Settle]. A list's StatusEquals and
//     LastModifiedTime filters apply to the state the look leaves, so a
//     list filtered on the settled state finds what just settled. A
//     resource that is gone answers ResourceNotFound.
//   - DeleteDomain fails with ResourceInUse while the domain has user
//     profiles or spaces, in any state, or apps that are not Deleted or
//     Failed; DeleteUserProfile while the profile has such apps or owns a
//     space; DeleteSpace while the space has such apps. Deleting a resource
//     that is already deleting succeeds and changes nothing. A domain may be
//     deleted in any state. CreateUserProfile fails with ValidationException
//     unless its domain is InService, and with ResourceInUse when the name
//     is taken in the domain.
//   - DeleteDomain's RetentionPolicy is recorded. A domain deleted with
//     HomeEfsFileSystem Retain, the default, leaves its home file system
//     behind, which [Server.RetainedFileSystems] lists, as SageMaker leaves
//     the EFS volume in the account.
//   - The API cannot create spaces, apps, endpoints, feature groups or
//     monitoring schedules: [Server.PutSpace], [Server.PutApp],
//     [Server.PutEndpoint], [Server.PutFeatureGroup] and
//     [Server.PutMonitoringSchedule] set them up. A deleted app goes from
//     Deleting to Deleted and stays listed, as SageMaker lists deleted apps
//     for a while, until [Server.ForgetDeletedApps] or its domain's deletion
//     removes it. Deleting it again fails with ResourceNotFound, "has
//     already been deleted", and deleting a Failed app with ResourceNotFound,
//     "previously failed and was automatically deleted". DeleteEndpoint of an
//     endpoint that does not exist fails with ValidationException, "Could not
//     find endpoint", as SageMaker answers; DeleteFeatureGroup and
//     DeleteMonitoringSchedule with ResourceNotFound. A monitoring schedule
//     goes at once; endpoints and feature groups pass through Deleting.
//   - List calls page with MaxResults (1 to 100, 10 by default) and
//     NextToken, the stand-in's own opaque token, and sort as the API
//     reference says: by CreationTime, ascending for domains, user profiles,
//     spaces and apps and descending for endpoints, feature groups and
//     monitoring schedules, unless SortBy and SortOrder say otherwise. A
//     ...NameContains filter matches without regard to case. The time
//     filters' After bounds are inclusive and Before bounds exclusive.
//   - ListTags finds any resource the server holds by ARN and lists its
//     tags ordered by key, in one page; an ARN it does not hold fails with
//     ValidationException.
//   - CreatePresignedDomainUrl needs an IAM domain (else ValidationException)
//     and the user profile, and space if named, to exist (else
//     ResourceNotFound); their states are not checked. The URL is
//     {domain URL}/auth?token=..., and [Server.PresignedURLs] records each
//     one with the expiry and session duration the call asked for.
//   - Error messages are the stand-in's own except where this list quotes
//     SageMaker's.
//
// [WithPolicy] grants the caller a set of IAM actions and refuses a call that
// needs one it lacks with 400 AccessDeniedException, before any fault. A
// call needs sagemaker: and its operation, such as sagemaker:CreateDomain;
// CreateDomain and CreateUserProfile also need sagemaker:AddTags when they
// set tags and iam:PassRole when their settings name an execution role.
// Actions are not checked against the resources they act on or against
// condition keys: a grant covers every resource.
//
// Fault method names are "sagemaker." and the operation, such as
// "sagemaker.CreateDomain". A call's resource is the region and the resource
// part of the ARN of what it acts on, such as
// "us-east-1/domain/d-000000000001",
// "us-east-1/user-profile/d-000000000001/user-a" or
// "us-east-1/app/d-000000000001/user-a/jupyterlab/default"; a
// CreateDomain names the domain it creates, ListTags the resource its ARN
// names, and a list call the collection, such as "us-east-1/domains".
// [fault.ModeFailOperation] makes the work a create or delete starts fail
// rather than the call: the domain or user profile settles in Failed, a
// deleting domain, user profile or space in Delete_Failed, a deleting app or
// endpoint in Failed and a deleting feature group in DeleteFailed, with the
// fault's message as the FailureReason. Other calls fail as with
// [fault.ModeReject]. A fault's Reason is the error code, except that the
// fault package's generic reasons become InternalFailure (500),
// ServiceUnavailable (503) and ThrottlingException (always 400). A call a
// fault rejects has no effect, so a rejected describe does not move a
// resource along.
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
package sagemaker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	targetPrefix = "SageMaker."
	contentType  = "application/x-amz-json-1.1"

	maxBody = 1 << 20

	defaultAccount = "123456789012"
)

// Server is a stand-in for the Amazon SageMaker AI API. Create one with
// [New]. It is safe for concurrent use.
type Server struct {
	faults      *fault.Injector
	policy      *access.Policy
	account     string
	settleAfter int
	domainLimit int
	assumable   func(roleARN string) bool
	ops         map[string]operation
	requests    atomic.Uint64

	mu        sync.Mutex
	seq       uint64
	ids       map[string]uint64
	regions   map[string]*regionState
	presigned []PresignedURL
	retained  []RetainedFileSystem
}

type regionState struct {
	domains   map[string]*Domain
	profiles  map[string]*UserProfile
	spaces    map[string]*Space
	apps      map[string]*App
	endpoints map[string]*Endpoint
	features  map[string]*FeatureGroup
	schedules map[string]*MonitoringSchedule
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithAccount sets the account ID in the ARNs the server makes. The default
// is 123456789012.
func WithAccount(id string) Option {
	return func(s *Server) { s.account = id }
}

// WithSettleAfter sets how many looks see a domain, user profile, space,
// app, endpoint, feature group or monitoring schedule in a transitional
// state, such as Pending or Deleting, before one shows the state it settles
// in. A look is a describe that names the resource, or a list call whose
// filters match it other than StatusEquals and the LastModifiedTime
// filters, which apply to the state the look leaves. The default, 0,
// settles it on the first look, so a polling loop returns at once. A
// negative n settles it only on [Server.Settle].
func WithSettleAfter(n int) Option {
	return func(s *Server) { s.settleAfter = n }
}

// WithDomainLimit caps the domains a region holds, as the account quota
// does. CreateDomain past it fails with ResourceLimitExceeded. The default,
// 0, is no limit.
func WithDomainLimit(n int) Option {
	return func(s *Server) { s.domainLimit = n }
}

// WithRoleCheck makes CreateDomain and CreateUserProfile ask assumable
// whether SageMaker can assume each execution role their settings name, and
// fail with the ValidationException SageMaker answers, which names
// sts:AssumeRole, when it cannot. It stands in for a role that does not
// exist yet, or whose trust policy IAM has not yet propagated. Without it
// every role passes.
func WithRoleCheck(assumable func(roleARN string) bool) Option {
	return func(s *Server) { s.assumable = assumable }
}

// New returns an empty server.
func New(opts ...Option) *Server {
	s := &Server{account: defaultAccount, ids: map[string]uint64{}, regions: map[string]*regionState{}}
	for _, opt := range opts {
		opt(s)
	}
	s.ops = map[string]operation{
		"CreateDomain":        lro(op(func(c *call, _ *createDomainInput) string { return "domain/" + c.id }, s.createDomain)),
		"DescribeDomain":      op(func(c *call, in *describeDomainInput) string { return "domain/" + deref(in.DomainId) }, s.describeDomain),
		"ListDomains":         op(collection[listDomainsInput]("domains"), s.listDomains),
		"DeleteDomain":        lro(op(func(c *call, in *deleteDomainInput) string { return "domain/" + deref(in.DomainId) }, s.deleteDomain)),
		"CreateUserProfile":   lro(op(func(c *call, in *createUserProfileInput) string { return profilePath(in.DomainId, in.UserProfileName) }, s.createUserProfile)),
		"DescribeUserProfile": op(func(c *call, in *profileInput) string { return profilePath(in.DomainId, in.UserProfileName) }, s.describeUserProfile),
		"ListUserProfiles":    op(collection[listUserProfilesInput]("user-profiles"), s.listUserProfiles),
		"DeleteUserProfile":   lro(op(func(c *call, in *profileInput) string { return profilePath(in.DomainId, in.UserProfileName) }, s.deleteUserProfile)),
		"ListSpaces":          op(collection[listSpacesInput]("spaces"), s.listSpaces),
		"DeleteSpace": lro(op(func(c *call, in *deleteSpaceInput) string {
			return "space/" + deref(in.DomainId) + "/" + deref(in.SpaceName)
		}, s.deleteSpace)),
		"ListApps":          op(collection[listAppsInput]("apps"), s.listApps),
		"DeleteApp":         lro(op(func(c *call, in *deleteAppInput) string { return in.path() }, s.deleteApp)),
		"ListEndpoints":     op(collection[listEndpointsInput]("endpoints"), s.listEndpoints),
		"DeleteEndpoint":    lro(op(func(c *call, in *deleteEndpointInput) string { return "endpoint/" + deref(in.EndpointName) }, s.deleteEndpoint)),
		"ListFeatureGroups": op(collection[listFeatureGroupsInput]("feature-groups"), s.listFeatureGroups),
		"DeleteFeatureGroup": lro(op(func(c *call, in *deleteFeatureGroupInput) string {
			return "feature-group/" + deref(in.FeatureGroupName)
		}, s.deleteFeatureGroup)),
		"ListMonitoringSchedules": op(collection[listSchedulesInput]("monitoring-schedules"), s.listMonitoringSchedules),
		"DeleteMonitoringSchedule": op(func(c *call, in *deleteScheduleInput) string {
			return "monitoring-schedule/" + deref(in.MonitoringScheduleName)
		}, s.deleteMonitoringSchedule),
		"ListTags":                 op(func(c *call, in *listTagsInput) string { return arnResource(deref(in.ResourceArn)) }, s.listTags),
		"CreatePresignedDomainUrl": op(func(c *call, in *presignInput) string { return profilePath(in.DomainId, in.UserProfileName) }, s.createPresignedDomainURL),
	}
	return s
}

// call is one request: the region it was signed for and its decoded input.
type call struct {
	region string
	in     any
	// id is the domain ID a CreateDomain call's domain gets, chosen before
	// the call's fault is decided so the fault can name it.
	id string
	// role is the execution role a create passes, for iam:PassRole.
	role string
	// failure, when set, is the reason the work a call starts ends in failure.
	failure string
}

type operation struct {
	input func() any
	// target names the resource a call acts on, as its ARN's resource part,
	// or the collection a list call reads.
	target func(c *call) string
	// lro is set for calls that start work SageMaker finishes later, which
	// fault.ModeFailOperation makes fail.
	lro    bool
	handle func(c *call) (any, *apiError)
}

func op[T any](target func(c *call, in *T) string, handle func(c *call, in *T) (any, *apiError)) operation {
	return operation{
		input:  func() any { return new(T) },
		target: func(c *call) string { return target(c, c.in.(*T)) },
		handle: func(c *call) (any, *apiError) { return handle(c, c.in.(*T)) },
	}
}

func lro(o operation) operation {
	o.lro = true
	return o
}

func collection[T any](name string) func(*call, *T) string {
	return func(*call, *T) string { return name }
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func profilePath(domainID, name *string) string {
	return "user-profile/" + deref(domainID) + "/" + deref(name)
}

// ServeHTTP answers a SageMaker call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("x-amzn-RequestId", s.requestID())
	name, op, c, err := s.parse(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	target := op.target(c)
	method := "sagemaker." + name
	resource := c.region + "/" + target
	if s.policy != nil {
		if missing := s.policy.Check(access.Call{Method: method, Resource: resource, Needs: needs(name, c)}); missing != nil {
			writeError(w, s.notAuthorized(missing[0], c, target))
			return
		}
	}
	f, _ := s.faults.Decide(fault.Call{Method: method, Resource: resource})
	reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation && !op.lro
	if f.Mode == fault.ModeFailOperation && !reject {
		c.failure = f.ErrorMessage()
	}
	stub.Serve(w, r, f, reject, contentType, func() { writeError(w, faultError(f)) }, func() (func(), bool) {
		out, err := op.handle(c)
		if err != nil {
			return func() { writeError(w, err) }, false
		}
		return func() { writeJSON(w, http.StatusOK, out) }, true
	})
}

func (s *Server) parse(w http.ResponseWriter, r *http.Request) (string, operation, *call, *apiError) {
	name, ok := strings.CutPrefix(r.Header.Get("X-Amz-Target"), targetPrefix)
	if r.Method != http.MethodPost || r.URL.Path != "/" || !ok {
		return "", operation{}, nil, unknownOperation(r.Method + " " + r.URL.Path + " " + r.Header.Get("X-Amz-Target"))
	}
	op, ok := s.ops[name]
	if !ok {
		return "", operation{}, nil, unknownOperation(name)
	}
	region, err := regionOf(r)
	if err != nil {
		return "", operation{}, nil, err
	}
	body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if _, ok := errors.AsType[*http.MaxBytesError](readErr); ok {
		return "", operation{}, nil, &apiError{Status: http.StatusRequestEntityTooLarge, Code: "RequestEntityTooLargeException", Message: fmt.Sprintf("squall: bodies are limited to %d bytes", maxBody)}
	}
	if readErr != nil {
		return "", operation{}, nil, serializationError("The request body could not be read: %v", readErr)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}")
	}
	in := op.input()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(in); err != nil {
		if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			return "", operation{}, nil, validationError("squall: %s does not support the member %s", name, field)
		}
		return "", operation{}, nil, serializationError("squall: %s could not read the request body: %v", name, err)
	}
	if dec.More() {
		return "", operation{}, nil, serializationError("squall: %s found more than one JSON value in the request body", name)
	}
	c := &call{region: region, in: in}
	if name == "CreateDomain" {
		s.mu.Lock()
		c.id = s.newID("d", 12)
		s.mu.Unlock()
	}
	return name, op, c, nil
}

// regionOf reads the region from the SigV4 credential scope,
// "AKID/20260101/us-east-1/sagemaker/aws4_request", without checking the signature.
func regionOf(r *http.Request) (string, *apiError) {
	credential := r.URL.Query().Get("X-Amz-Credential")
	if h := r.Header.Get("Authorization"); h != "" {
		algorithm, fields, _ := strings.Cut(h, " ")
		if algorithm != "AWS4-HMAC-SHA256" {
			return "", &apiError{http.StatusForbidden, "IncompleteSignatureException", fmt.Sprintf("Unsupported signing algorithm %q", algorithm)}
		}
		for field := range strings.SplitSeq(fields, ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(field), "Credential="); ok {
				credential = v
			}
		}
	}
	if credential == "" {
		return "", &apiError{http.StatusForbidden, "MissingAuthenticationTokenException", "Missing Authentication Token"}
	}
	scope := strings.Split(credential, "/")
	if len(scope) != 5 || scope[2] == "" || scope[4] != "aws4_request" {
		return "", &apiError{http.StatusForbidden, "IncompleteSignatureException", fmt.Sprintf("The credential scope %q is malformed.", credential)}
	}
	return scope[2], nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	// The status is already sent, so a client that went away is all an error here can mean.
	_ = json.NewEncoder(w).Encode(body)
}

func (s *Server) requestID() string {
	n := s.requests.Add(1)
	return fmt.Sprintf("%08x-0000-4000-8000-%012x", n>>48, n&(1<<48-1))
}

// next returns a fresh sequence number, which orders resources made at the
// same instant and numbers generated IDs. The caller holds s.mu.
func (s *Server) next() uint64 {
	s.seq++
	return s.seq
}

// newID returns a fresh ID with prefix and width hex digits, numbered on
// its own for each prefix. The caller holds s.mu.
func (s *Server) newID(prefix string, width int) string {
	s.ids[prefix]++
	return fmt.Sprintf("%s-%0*x", prefix, width, s.ids[prefix])
}

func (s *Server) arn(region, resource string) string {
	return "arn:aws:sagemaker:" + region + ":" + s.account + ":" + resource
}

// arnResource returns the resource part of a SageMaker ARN, or the ARN as given when it is not one.
func arnResource(arn string) string {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) != 6 {
		return arn
	}
	return parts[5]
}

// region returns the state of region, creating it. Only calls that create
// resources use it. The caller holds s.mu.
func (s *Server) region(region string) *regionState {
	rs, ok := s.regions[region]
	if !ok {
		rs = &regionState{
			domains: map[string]*Domain{}, profiles: map[string]*UserProfile{}, spaces: map[string]*Space{},
			apps: map[string]*App{}, endpoints: map[string]*Endpoint{}, features: map[string]*FeatureGroup{},
			schedules: map[string]*MonitoringSchedule{},
		}
		s.regions[region] = rs
	}
	return rs
}

// lookupRegion returns the state of region without creating it: an empty,
// read-only state when the server holds nothing there. Writes to it are only
// safe once a resource found in it shows the region exists. The caller holds
// s.mu.
func (s *Server) lookupRegion(region string) *regionState {
	if rs, ok := s.regions[region]; ok {
		return rs
	}
	return &regionState{}
}

// due counts one look at a resource in transition and reports whether it
// settles now. The caller holds s.mu.
func (s *Server) due(wait *int) bool {
	if s.settleAfter < 0 {
		return false
	}
	if *wait > 0 {
		*wait--
		return false
	}
	return true
}

// hold is how many looks a resource that just entered a transition waits.
func (s *Server) hold() int { return max(s.settleAfter, 0) }

// Settle completes every transition in progress, as enough looks would:
// pending domains and user profiles come into service or fail, and deleting
// resources go away, apps to Deleted.
func (s *Server) Settle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rs := range s.regions {
		for _, a := range rs.apps {
			a.settle()
		}
		for _, sp := range rs.spaces {
			rs.settleSpace(sp)
		}
		for _, p := range rs.profiles {
			rs.settleProfile(p)
		}
		for _, d := range rs.domains {
			s.settleDomain(rs, d)
		}
		for _, e := range rs.endpoints {
			rs.settleEndpoint(e)
		}
		for _, f := range rs.features {
			rs.settleFeatureGroup(f)
		}
		for _, m := range rs.schedules {
			m.settle()
		}
	}
}

// epoch is a timestamp in the epoch seconds JSON 1.1 uses.
type epoch time.Time

func (e epoch) MarshalJSON() ([]byte, error) {
	return strconv.AppendFloat(nil, float64(time.Time(e).UnixMilli())/1000, 'f', 3, 64), nil
}

func (e *epoch) UnmarshalJSON(b []byte) error {
	var seconds float64
	if err := json.Unmarshal(b, &seconds); err != nil {
		return err
	}
	*e = epoch(time.UnixMilli(int64(math.Round(seconds * 1000))))
	return nil
}

func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }
