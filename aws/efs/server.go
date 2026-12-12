// Package efs is a stand-in for the Amazon EFS API, for testing code that
// manages file systems through the official SDKs.
//
// [Server] is an [http.Handler] that keeps file systems and their mount
// targets in memory and answers the EFS REST API under /2015-02-01/, in
// JSON. Serve it with [net/http/httptest] and point a client at it with the
// SDK's base endpoint setting, or the AWS_ENDPOINT_URL_EFS or
// AWS_ENDPOINT_URL environment variable, and any static credentials. A
// [fault.Injector] makes chosen calls fail, including after they took effect,
// so tests can check that code which retries converges.
//
// It covers file systems (CreateFileSystem, DescribeFileSystems,
// DeleteFileSystem), mount targets (CreateMountTarget, DescribeMountTargets,
// DeleteMountTarget) and tags (TagResource, UntagResource,
// ListTagsForResource), with the real API's error types. Other operations,
// among them UpdateFileSystem, access points, policies, backup and lifecycle
// configuration, replication, the security group operations and the
// deprecated CreateTags, DeleteTags and DescribeTags, answer 404 with the
// code UnknownOperationException. Where it differs from EFS:
//
//   - Signatures are not checked. The region comes from the credential scope
//     of the SigV4 Authorization header, and each region keeps its own
//     resources; a request without one fails with 403
//     MissingAuthenticationTokenException. There is one account, 123456789012
//     unless [WithAccountID] sets another, in the partition "aws". A
//     FileSystemId may be an ID or an ARN; an ARN of another region or
//     account names a file system that does not exist.
//   - CreateFileSystem needs a CreationToken of 1 to 64 ASCII characters,
//     which the SDK fills in when the caller leaves it out. A token a file
//     system in the region holds fails with 409 FileSystemAlreadyExists
//     carrying that file system's ID, before the request's other fields are
//     checked; the token is free again once the file system is gone.
//     PerformanceMode defaults to generalPurpose and ThroughputMode to
//     bursting. Provisioned mode needs ProvisionedThroughputInMibps of at
//     least 1, which other modes refuse; maxIO is refused with elastic
//     throughput, and KmsKeyId without Encrypted; each with BadRequest. The
//     upper limit on provisioned throughput is not checked. An encrypted file
//     system without a KmsKeyId reports the alias ARN of EFS's managed key
//     rather than a key ARN. One Zone file systems (AvailabilityZoneName) are
//     rejected with BadRequest. Backup is recorded. There is no limit on file
//     systems: a fault rule with the code FileSystemLimitExceeded stands in
//     for one.
//   - A file system reports a fixed metered size of 6144 bytes, all in
//     Standard storage, and ReplicationOverwriteProtection ENABLED. Its Name
//     is its "Name" tag.
//   - DescribeFileSystems takes a FileSystemId, which fails with
//     FileSystemNotFound when no file system has it, or a CreationToken,
//     which lists none when no file system has it, but not both, which is
//     refused with BadRequest. It lists file systems ordered by ID, in pages of
//     MaxItems, at most and by default 100, with the stand-in's own opaque
//     Marker. DescribeMountTargets takes exactly one of FileSystemId,
//     MountTargetId and AccessPointId, and pages mount targets the same way.
//     The server holds no access points, so an AccessPointId fails with
//     AccessPointNotFound. A MountTargetId must be an ID, not an ARN.
//   - Subnets are not created through the API: [Server.PutSubnet] and
//     [WithSubnetLookup] say which exist, with their VPC, availability zone
//     and IPv4 CIDR block, and CreateMountTarget fails with SubnetNotFound for
//     any other, and with BadRequest for one the lookup returns without a VPC
//     ID, a zone or an IPv4 CIDR block. A mount target takes the lowest
//     address of its subnet that no other mount target there holds, skipping
//     the four EC2 keeps at the start of the block and the last, or the
//     IpAddress the request names, which must be one of those (else
//     BadRequest) and free (else IpAddressInUse); a full subnet fails with
//     NoFreeAddressesInSubnet.
//     Addresses and network interfaces are not shared with any EC2 stand-in.
//     Only IPv4 mount targets are supported: Ipv6Address and an
//     IpAddressType other than IPV4_ONLY are rejected with BadRequest.
//   - Security groups are recorded as sent, not looked up; more than five
//     fail with SecurityGroupLimitExceeded. A mount target created without
//     any records none, where EFS gives it the VPC's default group.
//   - CreateMountTarget needs the file system to be available (else
//     IncorrectFileSystemLifeCycleState), and fails with MountTargetConflict
//     when the file system already has a mount target in the subnet's
//     availability zone or one in another VPC. A mount target that is
//     deleting still counts until it is gone.
//   - File systems and mount targets start creating and become available,
//     and go from deleting to gone, as describes see them: by default the
//     first DescribeFileSystems or DescribeMountTargets after a change shows
//     the state it settles in, so polling code sees available, or the
//     resource gone, at once. [WithSettleAfter] holds them in transition for
//     more describes, or until [Server.Settle]. A describe counts for every
//     resource it covers, not only those on the page it answers with, and a
//     describe refused, for a bad Marker say, counts for none. Deletes are
//     taken in any state, creating included, and deleting what is already
//     deleting succeeds and changes nothing. DeleteFileSystem fails with
//     FileSystemInUse while the file system has any mount target, deleting
//     ones included.
//   - Tags apply to file systems; an access point ID or ARN fails with
//     AccessPointNotFound, and any other ID, a mount target's included, with
//     BadRequest. A file system holds up to 50 tags, with keys of 1
//     to 128 characters that do not start with "aws:" and values of up to
//     256, each key once per request; anything else fails with BadRequest.
//     ListTagsForResource lists tags ordered by key, in pages of MaxResults,
//     at most and by default 100, with the stand-in's own NextToken.
//   - Request bodies must be JSON objects of the operation's input, up to
//     1 MiB; unknown members, and query parameters the operation does not
//     take, are rejected with BadRequest rather than ignored. Error messages
//     are the stand-in's own.
//
// [WithPolicy] grants the caller a set of IAM actions and refuses a call that
// needs one it lacks with 403 AccessDeniedException, before any fault. Each
// operation needs elasticfilesystem: and its name; CreateFileSystem with tags
// also needs elasticfilesystem:TagResource, CreateMountTarget also needs
// ec2:DescribeSubnets, ec2:DescribeNetworkInterfaces and
// ec2:CreateNetworkInterface, and DeleteMountTarget also needs
// ec2:DeleteNetworkInterface, as the EFS API reference lists. Actions are not
// checked against the resources they act on or against condition keys: a
// grant covers every resource.
//
// Fault method names are "efs." and the operation, such as
// "efs.CreateFileSystem". A call's resource is the region and the ID it acts
// on, such as "us-east-1/fs-00000000000000001": the file system a
// CreateFileSystem creates, or the one holding its creation token; the mount
// target a CreateMountTarget creates; the FileSystemId a DescribeFileSystems
// names, and otherwise the collection "us-east-1/file-systems"; the
// MountTargetId, FileSystemId or AccessPointId a DescribeMountTargets names;
// and the file system a tag call names, by ID even when the call gives an
// ARN. [fault.FailOperation] accepts a CreateFileSystem or CreateMountTarget
// whose file system or mount target then settles in the error state rather
// than available, a mount target with the fault's message as its
// StatusMessage, and fails other calls as [fault.ModeReject] does. A fault's
// Reason is the error code, except that the fault package's generic reasons
// become InternalServerError (500), ServiceUnavailable (503) and
// ThrottlingException (always 429). A call a fault rejects has no effect, so
// a rejected describe does not move a file system along.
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
package efs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	prefix      = "/2015-02-01/"
	contentType = "application/json"

	maxBody        = 1 << 20
	defaultAccount = "123456789012"
)

// Server is a stand-in for the Amazon EFS API. Create one with [New]. It is
// safe for concurrent use.
type Server struct {
	faults      *fault.Injector
	policy      *access.Policy
	settleAfter int
	account     string
	subnets     func(region, subnetID string) (Subnet, bool)
	requests    atomic.Uint64

	mu      sync.Mutex
	nextID  uint64
	regions map[string]*regionState
}

type regionState struct {
	fileSystems  map[string]*FileSystem
	mountTargets map[string]*MountTarget
	subnets      map[string]Subnet
	// tokens maps each creation token to the file system holding it.
	tokens map[string]string
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithSettleAfter sets how many describes see a file system or mount target
// in a transitional state, creating or deleting, before one shows the state
// it settles in: DescribeFileSystems calls for a file system, counting each
// call that names it by ID or creation token or names no file system, and
// DescribeMountTargets calls for a mount target, counting each call that
// names it or its file system. The default, 0, settles it on the first
// describe. A negative n settles it only on [Server.Settle].
func WithSettleAfter(n int) Option {
	return func(s *Server) { s.settleAfter = n }
}

// WithAccountID sets the account that owns every resource, which appears in
// OwnerId and in ARNs. The default is 123456789012.
func WithAccountID(id string) Option {
	return func(s *Server) { s.account = id }
}

// WithSubnetLookup makes CreateMountTarget and [Server.PutMountTarget] find
// subnets [Server.PutSubnet] did not add with lookup, by region and subnet ID.
// A subnet it returns takes the ID asked for, and needs a VPC ID, an
// availability zone and an IPv4 CIDR block, as PutSubnet does. The server
// calls it without holding its lock, so it may call other stand-ins.
func WithSubnetLookup(lookup func(region, subnetID string) (Subnet, bool)) Option {
	return func(s *Server) { s.subnets = lookup }
}

// New returns an empty server.
func New(opts ...Option) *Server {
	s := &Server{account: defaultAccount, regions: map[string]*regionState{}}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// call is one parsed request.
type call struct {
	region string
	query  url.Values
	// in is the decoded request body, or nil for an operation without one.
	in any
	// id is the resource ID in the path.
	id string
	// newID is the ID a create call's resource gets, chosen before the call's
	// fault is decided so the fault can name it.
	newID string
	// failure, when set, is why the call's new resource settles in the error
	// state.
	failure string
}

type operation struct {
	name string
	// params are the query parameters the operation takes.
	params []string
	// input returns a fresh value to decode the request body into, or is nil
	// when the operation takes no body.
	input func() any
	// target names the resource a call acts on, for faults and policies.
	target func(c *call) string
	handle func(c *call) (status int, body any, err *apiError)
	// startsWork says a fault.FailOperation accepts the call and fails the
	// work it starts, rather than rejecting it.
	startsWork bool
}

func byID(c *call) string { return c.region + "/" + c.id }

// route picks the operation for a method and the escaped path below /2015-02-01/.
func (s *Server) route(method, path string, c *call) (operation, bool) {
	parts := strings.Split(path, "/")
	if len(parts) == 2 {
		id, err := url.PathUnescape(parts[1])
		if err != nil || id == "" {
			return operation{}, false
		}
		c.id = id
	}
	switch method + " " + parts[0] + "/" + strings.Repeat("*", len(parts)-1) {
	case "POST file-systems/":
		return operation{"CreateFileSystem", nil, func() any { return new(createFileSystemInput) }, s.createFileSystemTarget, s.createFileSystem, true}, true
	case "GET file-systems/":
		return operation{"DescribeFileSystems", []string{"MaxItems", "Marker", "CreationToken", "FileSystemId"}, nil, s.describeFileSystemsTarget, s.describeFileSystems, false}, true
	case "DELETE file-systems/*":
		return operation{"DeleteFileSystem", nil, nil, s.fileSystemTarget, s.deleteFileSystem, false}, true
	case "POST mount-targets/":
		return operation{"CreateMountTarget", nil, func() any { return new(createMountTargetInput) }, s.createMountTargetTarget, s.createMountTarget, true}, true
	case "GET mount-targets/":
		return operation{"DescribeMountTargets", []string{"MaxItems", "Marker", "FileSystemId", "MountTargetId", "AccessPointId"}, nil, s.describeMountTargetsTarget, s.describeMountTargets, false}, true
	case "DELETE mount-targets/*":
		return operation{"DeleteMountTarget", nil, nil, byID, s.deleteMountTarget, false}, true
	case "POST resource-tags/*":
		return operation{"TagResource", nil, func() any { return new(tagResourceInput) }, s.fileSystemTarget, s.tagResource, false}, true
	case "DELETE resource-tags/*":
		return operation{"UntagResource", []string{"tagKeys"}, nil, s.fileSystemTarget, s.untagResource, false}, true
	case "GET resource-tags/*":
		return operation{"ListTagsForResource", []string{"MaxResults", "NextToken"}, nil, s.fileSystemTarget, s.listTagsForResource, false}, true
	}
	return operation{}, false
}

// ServeHTTP answers an EFS REST call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("x-amzn-RequestId", s.requestID())
	op, c, err := s.parse(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	resource := op.target(c)
	if s.policy != nil {
		if missing := s.policy.Check(access.Call{Method: "efs." + op.name, Resource: resource, Needs: needs(op.name, c)}); missing != nil {
			writeError(w, accessDenied(missing[0]))
			return
		}
	}
	f, _ := s.faults.Decide(fault.Call{Method: "efs." + op.name, Resource: resource})
	reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation && !op.startsWork
	if f.Mode == fault.ModeFailOperation {
		c.failure = f.ErrorMessage()
	}
	stub.Serve(w, r, f, reject, contentType, func() { writeError(w, faultError(f)) }, func() (func(), bool) {
		status, body, err := op.handle(c)
		if err != nil {
			return func() { writeError(w, err) }, false
		}
		return func() { writeJSON(w, status, body) }, true
	})
}

func (s *Server) parse(w http.ResponseWriter, r *http.Request) (operation, *call, *apiError) {
	region, err := regionOf(r)
	if err != nil {
		return operation{}, nil, err
	}
	path, ok := strings.CutPrefix(r.URL.EscapedPath(), prefix)
	if !ok {
		return operation{}, nil, unknownOperation(r.Method + " " + r.URL.Path)
	}
	c := &call{region: region, query: r.URL.Query()}
	op, ok := s.route(r.Method, path, c)
	if !ok {
		return operation{}, nil, unknownOperation(r.Method + " " + r.URL.Path)
	}
	for name := range c.query {
		if !slices.Contains(op.params, name) {
			return operation{}, nil, badRequest("squall: %s does not take the query parameter %s", op.name, name)
		}
	}
	body, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if _, ok := errors.AsType[*http.MaxBytesError](rerr); ok {
		return operation{}, nil, badRequest("squall: bodies are limited to %d bytes", maxBody)
	}
	if rerr != nil {
		return operation{}, nil, badRequest("The request body could not be read: %v", rerr)
	}
	in := any(new(struct{}))
	if op.input != nil {
		in = op.input()
		c.in = in
	}
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(in); err != nil {
		return operation{}, nil, badRequest("squall: %s could not read the request body: %v", op.name, err)
	}
	if dec.More() {
		return operation{}, nil, badRequest("squall: %s found more than one JSON value in the request body", op.name)
	}
	return op, c, nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	if body == nil {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	// The status is already sent, so a client that went away is all an error here can mean.
	_ = json.NewEncoder(w).Encode(body)
}

// regionOf reads the region from the SigV4 credential scope,
// "AKID/20260101/us-east-1/elasticfilesystem/aws4_request", without checking
// the signature.
func regionOf(r *http.Request) (string, *apiError) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", &apiError{Status: http.StatusForbidden, Code: "MissingAuthenticationTokenException", Message: "Missing Authentication Token"}
	}
	algorithm, fields, _ := strings.Cut(h, " ")
	if algorithm != "AWS4-HMAC-SHA256" {
		return "", incompleteSignature("Unsupported signing algorithm %q", algorithm)
	}
	var credential string
	for field := range strings.SplitSeq(fields, ",") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(field), "Credential="); ok {
			credential = v
		}
	}
	scope := strings.Split(credential, "/")
	if len(scope) != 5 || scope[2] == "" || scope[4] != "aws4_request" {
		return "", incompleteSignature("The credential scope %q is malformed.", credential)
	}
	return scope[2], nil
}

func (s *Server) requestID() string {
	n := s.requests.Add(1)
	return fmt.Sprintf("%08x-0000-4000-8000-%012x", n>>48, n&(1<<48-1))
}

// unusedID returns a fresh resource ID with prefix that taken does not hold,
// so a generated ID never replaces a resource put with an ID of the same
// form. The caller holds s.mu.
func unusedID[V any](s *Server, prefix string, taken map[string]V) string {
	for {
		s.nextID++
		id := fmt.Sprintf("%s-%017x", prefix, s.nextID)
		if _, ok := taken[id]; !ok {
			return id
		}
	}
}

// lookupRegion returns the state of region, or an empty one that must not be
// written to when the server holds nothing there. The caller holds s.mu.
func (s *Server) lookupRegion(region string) *regionState {
	if rs, ok := s.regions[region]; ok {
		return rs
	}
	return &regionState{}
}

// region returns the state of region, creating it. The caller holds s.mu.
func (s *Server) region(region string) *regionState {
	rs, ok := s.regions[region]
	if !ok {
		rs = &regionState{
			fileSystems: map[string]*FileSystem{}, mountTargets: map[string]*MountTarget{},
			subnets: map[string]Subnet{}, tokens: map[string]string{},
		}
		s.regions[region] = rs
	}
	return rs
}
