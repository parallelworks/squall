// Package fsx is a stand-in for the Amazon FSx API, for testing code that
// makes FSx for Lustre file systems through the official SDKs.
//
// [Server] is an [http.Handler] that keeps file systems in memory and answers
// the AWS JSON 1.1 protocol, with the operation in the X-Amz-Target header
// (AWSSimbaAPIService_v20180301.CreateFileSystem, say). Serve it with
// [net/http/httptest] and point a client at it with the SDK's base endpoint
// setting, or the AWS_ENDPOINT_URL_FSX or AWS_ENDPOINT_URL environment
// variable, and any static credentials. A [fault.Injector] makes chosen calls
// fail, including after they took effect, and file systems that end in
// FAILED, so tests can check that code which retries converges.
//
// It covers Lustre file systems (CreateFileSystem, DescribeFileSystems,
// DeleteFileSystem) and their tags (TagResource, UntagResource,
// ListTagsForResource), with the real API's error types. Other operations,
// UpdateFileSystem, backups and data repository associations among them,
// answer 404 with the code UnknownOperationException. Where it differs from
// FSx:
//
//   - Signatures are not checked, but a request must carry a SigV4
//     Authorization header (else 403 MissingAuthenticationTokenException),
//     whose credential scope gives the region. Each region keeps its own file
//     systems. There is one account, 123456789012, which resource ARNs and
//     OwnerId name.
//   - CreateFileSystem makes LUSTRE file systems only; another
//     FileSystemType, the INTELLIGENT_TIERING storage type, and members the
//     stand-in does not model (NetworkType, the ONTAP, OpenZFS and Windows
//     configurations, and in LustreConfiguration the backup, logging, root
//     squash, metadata, EFA and read cache settings and ThroughputCapacity)
//     answer 400: the first two BadRequest, the rest SerializationException,
//     as does any member the API does not have.
//   - Members are checked against the API reference's lengths, patterns,
//     ranges and enumerations, a pattern matching the whole value, failing
//     with ValidationException in the "N validation errors detected" form.
//     ResourceARN's pattern uses lookarounds Go's expressions lack, so it is
//     checked by hand: an ARN of another service fails it. Then the Lustre
//     rules for the fields modeled: exactly one subnet; StorageCapacity
//     required, and 1200, 2400 or a multiple of 3600 GiB for SCRATCH_1, 1200,
//     2400 or a multiple of 2400 for SCRATCH_2 and SSD PERSISTENT_1 and
//     PERSISTENT_2, and a multiple of 6000 or 1800 for HDD PERSISTENT_1 at 12
//     or 40 MB/s/TiB;
//     PerUnitStorageThroughput required for persistent types and refused for
//     scratch ones, and one of 50, 100 or 200 for SSD PERSISTENT_1, 12 or 40
//     for HDD and 125, 250, 500 or 1000 for PERSISTENT_2 (else
//     InvalidPerUnitStorageThroughput); HDD only for PERSISTENT_1, with a
//     DriveCacheType; KmsKeyId only for persistent types;
//     FileSystemTypeVersion 2.10, 2.12 or 2.15, not 2.10 for PERSISTENT_2;
//     and ImportPath, ExportPath, ImportedFileChunkSize and AutoImportPolicy
//     not for PERSISTENT_2, the last three only with an ImportPath, which
//     must be an s3:// path (else InvalidImportPath) whose bucket ExportPath
//     shares (else InvalidExportPath). The rest fail with BadRequest. Error
//     messages are the stand-in's own, except FileSystemNotFound's and the
//     ValidationException form. Subnet and security group IDs are checked
//     for form only, not that they exist, and there is no quota on file
//     systems or storage: a fault rule with a code such as
//     InvalidNetworkSettings or ServiceLimitExceeded stands in for one.
//   - The deployment type defaults to SCRATCH_1, the storage type to SSD,
//     data compression to NONE and the Lustre version to 2.10, or 2.12 for
//     PERSISTENT_2, as in FSx; WeeklyMaintenanceStartTime defaults to
//     1:00:00. A SCRATCH_1 file system's MountName is "fsx", any other's
//     eight letters and digits unique to it. An ImportPath gets FSx's default
//     ExportPath, s3://bucket/FSxLustre and the creation time,
//     ImportedFileChunkSize 1024 and AutoImportPolicy NONE. Described file
//     systems carry their DNS name, ARN, owner and tags but no VpcId,
//     NetworkInterfaceIds, KMS key unless one was given, or backup and
//     logging settings; SecurityGroupIds are recorded but not described, as
//     in FSx.
//   - A CreateFileSystem that repeats a ClientRequestToken in the same
//     region while the file system it made exists gets that file system as
//     it is now, without taking effect again, provided its other members are
//     the same, with tags and security groups in any order; otherwise it
//     fails with IncompatibleParameterError. Once that file system is gone
//     the token makes a new one, as the API reference says. The SDK fills in
//     a token when the caller leaves it out, so its own retries are
//     idempotent.
//   - File systems go from CREATING to AVAILABLE, and from DELETING to gone,
//     when describes see them: by default the first DescribeFileSystems after
//     a change shows the state it settles in. [WithSettleAfter] holds them in
//     transition for more describes, or until [Server.Settle]. A describe by
//     ID of a file system whose deletion settles fails with
//     FileSystemNotFound.
//   - DescribeFileSystems lists the region's file systems ordered by ID, at
//     most 100 a page or MaxResults if fewer, with the stand-in's own opaque
//     NextToken. Named file systems must all exist, or it fails with
//     FileSystemNotFound.
//   - DeleteFileSystem deletes a file system in any state but DELETING, which
//     fails with BadRequest unless the call repeats the ClientRequestToken of
//     the delete under way. A delete that asks for a final backup
//     (SkipFinalBackup false, or FinalBackupTags) answers 400, as backups are
//     not modeled.
//   - Tags take up to 50 per file system, with the API's key and value rules;
//     duplicate keys and keys beginning with aws: fail with BadRequest. Tag
//     operations take a file system's ARN: one the region does not hold fails
//     with ResourceNotFound. ListTagsForResource and described file systems
//     order tags by key. ListTagsForResource's NextToken counts the tags
//     already listed, since a long key would not fit in one, so a tag added
//     or removed between pages shifts the pages that follow.
//   - Request bodies must be JSON objects of the operation's input, up to
//     1 MiB.
//
// [WithPolicy] grants the caller a set of IAM actions and refuses a call that
// needs one it lacks with 403 AccessDeniedException, before any fault. Each
// operation needs fsx: and its name, such as fsx:CreateFileSystem, and a
// CreateFileSystem with tags also needs fsx:TagResource, as FSx authorizes
// tagging on create. The EC2, IAM and KMS actions the service authorization
// reference lists as dependent actions are not required. Actions are not
// checked against the resources they act on or against condition keys: a
// grant covers every file system.
//
// Fault method names are "fsx." and the operation, such as
// "fsx.CreateFileSystem". A call's resource is the region and the file
// system ID, such as "us-east-1/fs-00000000000000001": a create names the
// file system it makes, or the one its ClientRequestToken already made.
// DescribeFileSystems names the collection, such as "us-east-1/file-systems",
// and tag operations name the ARN as sent. [fault.ModeFailOperation] accepts a
// CreateFileSystem and the file system then settles in FAILED, with the
// fault's message as its FailureDetails, as a create FSx cannot complete
// does; it rejects any other call as [fault.ModeReject] does. A fault's
// Reason is the error code, except that the fault package's generic reasons
// become InternalServerError (500), ServiceUnavailable (503) and
// ThrottlingException (always 400). A call a fault rejects has no effect, so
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
package fsx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

const (
	targetPrefix = "AWSSimbaAPIService_v20180301."
	contentType  = "application/x-amz-json-1.1"

	maxBody = 1 << 20
	account = "123456789012"
)

// Server is a stand-in for the Amazon FSx API. Create one with [New]. It is
// safe for concurrent use.
type Server struct {
	faults      *fault.Injector
	policy      *access.Policy
	settleAfter int
	ops         map[string]operation
	requests    atomic.Uint64

	mu      sync.Mutex
	nextID  uint64
	mounts  uint64
	regions map[string]*regionState
}

type regionState struct {
	fileSystems map[string]*fileSystem
	// createTokens and deleteTokens map client request tokens to the file system the call acted on.
	createTokens map[string]string
	deleteTokens map[string]string
}

// Option configures a [Server].
type Option func(*Server)

// WithFaults makes the server ask in which calls to fail.
func WithFaults(in *fault.Injector) Option {
	return func(s *Server) { s.faults = in }
}

// WithSettleAfter sets how many DescribeFileSystems calls see a file system
// CREATING or DELETING before one shows the state it settles in, counting
// each call that names it or names no IDs. The default, 0, settles it on the
// first describe. A negative n settles it only on [Server.Settle].
func WithSettleAfter(n int) Option {
	return func(s *Server) { s.settleAfter = n }
}

// New returns an empty server.
func New(opts ...Option) *Server {
	s := &Server{regions: map[string]*regionState{}}
	for _, opt := range opts {
		opt(s)
	}
	s.ops = map[string]operation{
		"CreateFileSystem":    op(s.createTarget, s.createFileSystem),
		"DescribeFileSystems": op(func(c *call, _ *describeInput) string { return c.region + "/file-systems" }, s.describeFileSystems),
		"DeleteFileSystem":    op(func(c *call, in *deleteInput) string { return c.region + "/" + deref(in.FileSystemID) }, s.deleteFileSystem),
		"TagResource":         op(func(_ *call, in *tagInput) string { return deref(in.ResourceARN) }, s.tagResource),
		"UntagResource":       op(func(_ *call, in *untagInput) string { return deref(in.ResourceARN) }, s.untagResource),
		"ListTagsForResource": op(func(_ *call, in *listTagsInput) string { return deref(in.ResourceARN) }, s.listTagsForResource),
	}
	return s
}

// call is one request: its region and decoded input, and what serving it decided.
type call struct {
	region string
	in     any
	// id is the ID a create's file system gets, chosen before the call's fault is decided so the fault can name it.
	id string
	// failMessage, when set, makes a created file system settle in FAILED with it.
	failMessage string
}

type operation struct {
	decode func(*json.Decoder) (any, error)
	target func(*call) string
	handle func(*call) (any, *apiError)
}

func op[In any](target func(*call, *In) string, handle func(*call, *In) (any, *apiError)) operation {
	return operation{
		decode: func(dec *json.Decoder) (any, error) {
			in := new(In)
			return in, dec.Decode(in)
		},
		target: func(c *call) string { return target(c, c.in.(*In)) },
		handle: func(c *call) (any, *apiError) { return handle(c, c.in.(*In)) },
	}
}

// ServeHTTP answers an FSx call.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("x-amzn-RequestId", s.requestID())
	name, o, c, err := s.parse(w, r)
	if err != nil {
		writeError(w, err)
		return
	}
	resource := o.target(c)
	if s.policy != nil {
		if missing := s.policy.Check(access.Call{Method: "fsx." + name, Resource: resource, Needs: needs(name, c)}); missing != nil {
			writeError(w, notAuthorized(missing[0]))
			return
		}
	}
	f, _ := s.faults.Decide(fault.Call{Method: "fsx." + name, Resource: resource})
	reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation && name != "CreateFileSystem"
	if f.Mode == fault.ModeFailOperation && !reject {
		c.failMessage = f.ErrorMessage()
	}
	stub.Serve(w, r, f, reject, contentType, func() { writeError(w, faultError(f)) }, func() (func(), bool) {
		out, err := o.handle(c)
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
	o, ok := s.ops[name]
	if !ok {
		return "", operation{}, nil, unknownOperation(name)
	}
	region, err := regionOf(r)
	if err != nil {
		return "", operation{}, nil, err
	}
	body, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if _, ok := errors.AsType[*http.MaxBytesError](rerr); ok {
		return "", operation{}, nil, &apiError{Status: http.StatusRequestEntityTooLarge, Code: "RequestEntityTooLargeException", Message: fmt.Sprintf("squall: bodies are limited to %d bytes", maxBody)}
	}
	if rerr != nil {
		return "", operation{}, nil, serializationError("The request body could not be read: %v", rerr)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	in, derr := o.decode(dec)
	if derr != nil {
		return "", operation{}, nil, serializationError("squall: %s could not read the request body: %v", name, derr)
	}
	if dec.More() {
		return "", operation{}, nil, serializationError("squall: %s found more than one JSON value in the request body", name)
	}
	return name, o, &call{region: region, in: in}, nil
}

// regionOf reads the region from the SigV4 credential scope,
// "AKID/20260101/us-east-1/fsx/aws4_request", without checking the signature.
func regionOf(r *http.Request) (string, *apiError) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", &apiError{Status: http.StatusForbidden, Code: "MissingAuthenticationTokenException", Message: "Missing Authentication Token"}
	}
	algorithm, fields, _ := strings.Cut(h, " ")
	if algorithm != "AWS4-HMAC-SHA256" {
		return "", clientError("IncompleteSignatureException", "Unsupported signing algorithm %q", algorithm)
	}
	var credential string
	for field := range strings.SplitSeq(fields, ",") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(field), "Credential="); ok {
			credential = v
		}
	}
	scope := strings.Split(credential, "/")
	if len(scope) != 5 || scope[2] == "" || scope[4] != "aws4_request" {
		return "", clientError("IncompleteSignatureException", "The credential scope %q is malformed.", credential)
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

// region returns the state of region, creating it. The caller holds s.mu.
func (s *Server) region(region string) *regionState {
	rs, ok := s.regions[region]
	if !ok {
		rs = &regionState{fileSystems: map[string]*fileSystem{}, createTokens: map[string]string{}, deleteTokens: map[string]string{}}
		s.regions[region] = rs
	}
	return rs
}

// newID returns a file system ID that no region holds. The caller holds s.mu.
func (s *Server) newID() string {
	for {
		s.nextID++
		id := fmt.Sprintf("fs-%017x", s.nextID)
		if !s.held(id) {
			return id
		}
	}
}

func (s *Server) held(id string) bool {
	for _, rs := range s.regions {
		if _, ok := rs.fileSystems[id]; ok {
			return true
		}
	}
	return false
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
