// Package fault decides which API calls a stand-in server fails, and how.
//
// An [Injector] holds scripted [Rule]s, such as "lose the response to the
// second insert", and an optional seeded random rate. Servers ask it about
// every call with [Injector.Decide]. Given the same seed and the same order of
// calls, it makes the same decisions, so a failure found by a random run
// replays exactly.
//
// The Google stand-ins that report a google.rpc.Code, Managed Lustre
// (gcp/lustre), Filestore, Service Networking, Service Usage, Resource
// Manager and BigQuery, map a failure's HTTP status to one as Google does: 409 is
// ALREADY_EXISTS and 500 is INTERNAL. [Fault.WithRPCCode] chooses another
// code for them, such as ABORTED, which Google also sends as 409, or UNKNOWN,
// also sent as 500:
//
//	fault.FailOperation(http.StatusConflict).WithRPCCode(fault.CodeAborted)
//
// A long-running operation ends with the chosen code, which a client reads
// from the operation. A rejected call names it as its error's status; the
// REST clients take a rejected call's code from its HTTP status instead.
// Compute Engine (gcp/compute) and Cloud Storage (gcp/storage) carry no
// google.rpc.Code and ignore the chosen one: their clients derive a code from
// the HTTP status alone, so a 409 reaches them as ABORTED.
package fault

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Call is one API request as the injector sees it.
type Call struct {
	// Method is the API method ID, such as "compute.addresses.insert".
	Method string
	// Resource names what the call acts on, such as
	// "projects/p/regions/r/addresses/a". An insert names the resource it
	// creates; a list names the collection.
	Resource string
}

// Mode is when a fault strikes relative to the call's effect.
type Mode uint8

const (
	// ModePass handles the call normally, after the fault's Delay.
	ModePass Mode = iota
	// ModeReject fails the call before it takes effect.
	ModeReject
	// ModeLoseResponse applies the call, whether it succeeded or not, then
	// breaks the connection before the response header is complete, so the
	// caller gets an error rather than an answer, even one with no body.
	ModeLoseResponse
	// ModeFailAfter applies the call, then answers with an error.
	ModeFailAfter
	// ModeFailOperation accepts the call and answers with a long-running
	// operation that ends in an error, without the call taking effect. A method
	// that starts no operation, such as a get, fails as ModeReject.
	ModeFailOperation
)

var modeNames = [...]string{
	ModePass:          "pass",
	ModeReject:        "reject",
	ModeLoseResponse:  "lose response",
	ModeFailAfter:     "fail after",
	ModeFailOperation: "fail operation",
}

func (m Mode) String() string {
	if int(m) < len(modeNames) {
		return modeNames[m]
	}
	return fmt.Sprintf("Mode(%d)", m)
}

// Fault is what the server does to one call. Build one with the functions
// named after its mode, or as a literal.
type Fault struct {
	Mode Mode
	// Status is the HTTP status of the error, for ModeReject, ModeFailAfter and
	// ModeFailOperation.
	Status int
	// Reason is the machine-readable error reason, such as "backendError".
	Reason string
	// Message, when set, is the error's human-readable message, so a fault can
	// carry the wording of a specific failure that the caller tells apart.
	Message string
	// RPCCode, when set, is the google.rpc.Code given in place of the one
	// Status maps to, by the Google stand-ins that report one: Managed Lustre,
	// Filestore, Service Networking, Service Usage, Resource Manager and
	// BigQuery.
	// Compute Engine, Cloud Storage and the other stand-ins ignore it. A code
	// google.rpc.Code does not define is reported as UNKNOWN.
	RPCCode RPCCode
	// Delay is how long the server waits before it handles the call.
	Delay time.Duration
}

// WithMessage returns f with its error message set to message.
func (f Fault) WithMessage(message string) Fault {
	f.Message = message
	return f
}

// WithRPCCode returns f with its google.rpc.Code set to code, for a failure
// that Status alone cannot name, such as ABORTED, which Google sends as 409
// like ALREADY_EXISTS. A stand-in that reports codes, as [Fault.RPCCode]
// lists, ends a ModeFailOperation operation with code, and names code as the
// status of a ModeReject or ModeFailAfter error. When f has no Status, it
// takes the one Google sends code as. CodeOK leaves the code to Status and
// sets no Status.
func (f Fault) WithRPCCode(code RPCCode) Fault {
	f.RPCCode = code
	if f.Status == 0 && code != CodeOK {
		f.Status = code.HTTPStatus()
	}
	return f
}

// ErrorMessage is the message of the error f answers with: its Message, or
// one that says the fault was injected.
func (f Fault) ErrorMessage() string {
	if f.Message != "" {
		return f.Message
	}
	return fmt.Sprintf("squall: injected fault (%s)", f)
}

func (f Fault) String() string {
	var b strings.Builder
	b.WriteString(f.Mode.String())
	if f.Status != 0 {
		fmt.Fprintf(&b, " %d", f.Status)
	}
	if f.RPCCode != CodeOK {
		fmt.Fprintf(&b, " %s", f.RPCCode)
	}
	if f.Reason != "" {
		fmt.Fprintf(&b, " %s", f.Reason)
	}
	if f.Message != "" {
		fmt.Fprintf(&b, " %q", f.Message)
	}
	if f.Delay > 0 {
		fmt.Fprintf(&b, " after %s", f.Delay)
	}
	return b.String()
}

// Reject fails the call with status and reason before it takes effect.
func Reject(status int, reason string) Fault {
	return Fault{Mode: ModeReject, Status: status, Reason: reason}
}

// Unavailable rejects the call as a transient server error.
func Unavailable() Fault { return Reject(http.StatusServiceUnavailable, "backendError") }

// RateLimited rejects the call as over quota.
func RateLimited() Fault { return Reject(http.StatusTooManyRequests, "rateLimitExceeded") }

// LoseResponse applies the call and breaks the connection before the caller
// hears back, as a timeout or a connection lost after the server applied the
// call would. Over HTTP/1.1 the caller reads an unexpected EOF, and over
// HTTP/2 a reset stream.
func LoseResponse() Fault { return Fault{Mode: ModeLoseResponse} }

// FailAfter applies the call and answers with status anyway.
func FailAfter(status int) Fault {
	return Fault{Mode: ModeFailAfter, Status: status, Reason: "backendError"}
}

// FailOperation accepts the call and ends its operation in an error with
// status, without the call taking effect.
func FailOperation(status int) Fault {
	return Fault{Mode: ModeFailOperation, Status: status, Reason: "backendError"}
}

// Delay holds the call for d and then handles it normally.
func Delay(d time.Duration) Fault { return Fault{Delay: d} }

// Rule scripts a fault for the calls it matches.
type Rule struct {
	// Method matches a method ID exactly, or every method with a prefix when it
	// ends in "*" ("compute.addresses.*"). Empty matches every method.
	Method string
	// Resource, when set, matches only calls on that resource, and, when
	// Method is a method itself rather than a prefix, the items of its calls
	// that go by that name ([Injector.DecideItem]).
	Resource string
	// Nth, when set, fires on the nth call the rule matches only (1-based),
	// counting calls an earlier rule decided.
	Nth int
	// Times limits how often the rule fires; 0 is unlimited. Ignored with Nth.
	Times int
	Fault Fault
}

func (r Rule) matches(c Call) bool {
	if r.Resource != "" && r.Resource != c.Resource {
		return false
	}
	if prefix, ok := strings.CutSuffix(r.Method, "*"); ok {
		return strings.HasPrefix(c.Method, prefix)
	}
	return r.Method == "" || r.Method == c.Method
}

type rule struct {
	Rule
	matched, fired int
}

func (r *rule) due() bool {
	if r.Nth > 0 {
		return r.matched == r.Nth
	}
	return r.Times == 0 || r.fired < r.Times
}

// Injected records one fault the injector handed out.
type Injected struct {
	// Seq is the call's 1-based position among every call decided.
	Seq   int
	Call  Call
	Fault Fault
}

func (i Injected) String() string {
	return fmt.Sprintf("#%d %s %s: %s", i.Seq, i.Call.Method, i.Call.Resource, i.Fault)
}

// Injector decides the fault for each call. A nil *Injector injects nothing,
// and the zero value is an injector with no rules and seed 0. It is safe for
// concurrent use; decisions are reproducible when calls arrive in the same
// order.
type Injector struct {
	mu       sync.Mutex
	seed     uint64
	rng      *rand.Rand
	rules    []*rule
	rate     float64
	random   []Fault
	calls    int
	injected []Injected
}

// Option configures an [Injector].
type Option func(*Injector)

// Seed sets the seed random faults are drawn from. The default is 0.
func Seed(seed uint64) Option {
	return func(in *Injector) { in.seed = seed }
}

// New returns an injector with no rules.
func New(opts ...Option) *Injector {
	in := &Injector{}
	for _, opt := range opts {
		opt(in)
	}
	return in
}

// Seed returns the seed random faults are drawn from, for reporting a failure.
func (in *Injector) Seed() uint64 {
	if in == nil {
		return 0
	}
	return in.seed
}

// Add appends rules. The first rule that fires decides a call.
func (in *Injector) Add(rules ...Rule) *Injector {
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, r := range rules {
		in.rules = append(in.rules, &rule{Rule: r})
	}
	return in
}

// Random fails each call no rule decides with probability rate, using a fault
// drawn uniformly from faults.
func (in *Injector) Random(rate float64, faults ...Fault) *Injector {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.rate = rate
	in.random = slices.Clone(faults)
	return in
}

// Decide returns the fault for c, and false when the call is handled normally.
func (in *Injector) Decide(c Call) (Fault, bool) {
	if in == nil {
		return Fault{}, false
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.calls++
	f, ok := in.scripted(c)
	if !ok && len(in.random) > 0 {
		if in.rng == nil {
			in.rng = rand.New(rand.NewPCG(in.seed, 0x5eed))
		}
		if in.rng.Float64() < in.rate {
			f, ok = in.random[in.rng.IntN(len(in.random))], true
		}
	}
	if ok {
		in.injected = append(in.injected, Injected{Seq: in.calls, Call: c, Fault: f})
	}
	return f, ok
}

// DecideItem returns the fault for one item of a call to method that acts on
// many, such as one key of a batch delete, and false when the item is handled
// normally. The item goes by names, most specific first, such as a key's
// version and then the key. Only a rule whose Method is method itself, not a
// prefix or empty, and whose Resource is one of the names decides an item, so
// the random rate and every other rule decide whole calls only. Each such
// rule counts the item as a match toward its Nth, whichever rule fires, and
// one naming an earlier name decides before one naming a later. An item is
// not a call of its own: its Injected record carries the Seq of the call
// decided last, which under concurrent calls may be another's.
func (in *Injector) DecideItem(method string, names ...string) (Fault, bool) {
	if in == nil || method == "" {
		return Fault{}, false
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	var chosen *rule
	rank := len(names)
	for _, r := range in.rules {
		if r.Method != method || r.Resource == "" {
			continue
		}
		i := slices.Index(names, r.Resource)
		if i < 0 {
			continue
		}
		r.matched++
		if i < rank && r.due() {
			chosen, rank = r, i
		}
	}
	if chosen == nil {
		return Fault{}, false
	}
	chosen.fired++
	in.injected = append(in.injected, Injected{Seq: in.calls, Call: Call{Method: method, Resource: chosen.Resource}, Fault: chosen.Fault})
	return chosen.Fault, true
}

func (in *Injector) scripted(c Call) (Fault, bool) {
	var chosen *rule
	for _, r := range in.rules {
		if !r.matches(c) {
			continue
		}
		r.matched++
		if chosen == nil && r.due() {
			chosen = r
		}
	}
	if chosen == nil {
		return Fault{}, false
	}
	chosen.fired++
	return chosen.Fault, true
}

// Injected returns the faults handed out so far, in call order.
func (in *Injector) Injected() []Injected {
	if in == nil {
		return nil
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return append([]Injected(nil), in.injected...)
}
