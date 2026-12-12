package fault_test

import (
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/parallelworks/squall/fault"
)

var insert = fault.Call{Method: "compute.addresses.insert", Resource: "projects/p/regions/r/addresses"}

func decide(in *fault.Injector, c fault.Call, n int) []bool {
	out := make([]bool, n)
	for i := range n {
		_, out[i] = in.Decide(c)
	}
	return out
}

func TestNilInjectorInjectsNothing(t *testing.T) {
	var in *fault.Injector
	if f, ok := in.Decide(insert); ok {
		t.Fatalf("Decide = %v, want no fault", f)
	}
	if got := in.Injected(); got != nil {
		t.Fatalf("Injected = %v", got)
	}
}

func TestRuleNthFiresOnce(t *testing.T) {
	in := fault.New().Add(fault.Rule{Method: insert.Method, Nth: 2, Fault: fault.LoseResponse()})
	if got, want := decide(in, insert, 4), []bool{false, true, false, false}; !slices.Equal(got, want) {
		t.Fatalf("decisions = %v, want %v", got, want)
	}
	got := in.Injected()
	if len(got) != 1 || got[0].Seq != 2 || got[0].Fault.Mode != fault.ModeLoseResponse {
		t.Fatalf("Injected = %v", got)
	}
}

func TestRuleNthCountsCallsAnEarlierRuleDecided(t *testing.T) {
	in := fault.New().Add(
		fault.Rule{Method: insert.Method, Nth: 1, Fault: fault.Unavailable()},
		fault.Rule{Method: insert.Method, Nth: 2, Fault: fault.RateLimited()},
	)
	var statuses []int
	for range 3 {
		f, _ := in.Decide(insert)
		statuses = append(statuses, f.Status)
	}
	if want := []int{http.StatusServiceUnavailable, http.StatusTooManyRequests, 0}; !slices.Equal(statuses, want) {
		t.Fatalf("statuses = %v, want %v", statuses, want)
	}
}

func TestZeroValueInjectorDrawsRandomFaults(t *testing.T) {
	var in fault.Injector
	in.Random(1, fault.Unavailable())
	if _, ok := in.Decide(insert); !ok {
		t.Fatal("Decide injected nothing at rate 1")
	}
}

func TestRandomCopiesItsFaults(t *testing.T) {
	faults := []fault.Fault{fault.Unavailable()}
	in := fault.New().Random(1, faults...)
	faults[0] = fault.LoseResponse()
	if f, _ := in.Decide(insert); f.Mode != fault.ModeReject {
		t.Fatalf("Decide = %v, want the fault passed to Random", f)
	}
}

func TestRuleTimesLimitsFiring(t *testing.T) {
	in := fault.New().Add(fault.Rule{Method: "compute.addresses.*", Times: 2, Fault: fault.Unavailable()})
	if got, want := decide(in, insert, 3), []bool{true, true, false}; !slices.Equal(got, want) {
		t.Fatalf("decisions = %v, want %v", got, want)
	}
}

func TestRuleMatching(t *testing.T) {
	for _, tc := range []struct {
		name string
		rule fault.Rule
		want bool
	}{
		{"every method", fault.Rule{}, true},
		{"exact method", fault.Rule{Method: insert.Method}, true},
		{"other method", fault.Rule{Method: "compute.addresses.delete"}, false},
		{"prefix", fault.Rule{Method: "compute.*"}, true},
		{"other prefix", fault.Rule{Method: "storage.*"}, false},
		{"resource", fault.Rule{Resource: insert.Resource}, true},
		{"other resource", fault.Rule{Resource: "projects/q/regions/r/addresses"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.rule.Fault = fault.Unavailable()
			if _, got := fault.New().Add(tc.rule).Decide(insert); got != tc.want {
				t.Fatalf("Decide fired = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestItemsAreDecidedOnlyByRulesNamingThem(t *testing.T) {
	const method = "s3.DeleteObjects"
	batch := fault.Call{Method: method, Resource: "bucket"}
	in := fault.New().Add(
		fault.Rule{Method: method, Nth: 2, Fault: fault.Unavailable()},
		fault.Rule{Method: method, Resource: "bucket/key", Nth: 2, Fault: fault.Reject(http.StatusNotFound, "NoSuchVersion")},
	).Random(1, fault.LoseResponse())
	if _, ok := in.Decide(batch); !ok {
		t.Fatal("the random rate skipped a call")
	}
	if f, ok := in.DecideItem(method, "bucket/key"); ok {
		t.Fatalf("DecideItem = %v before the rule's second match", f)
	}
	if f, ok := in.DecideItem(method, "bucket/key"); !ok || f.Reason != "NoSuchVersion" {
		t.Fatalf("DecideItem = %v, %v, want the rule naming the item", f, ok)
	}
	if f, ok := in.DecideItem(method, "bucket/other"); ok {
		t.Fatalf("DecideItem = %v for an item no rule names", f)
	}
	if f, _ := in.Decide(batch); f.Mode != fault.ModeReject {
		t.Fatalf("Decide = %v, want the call's second match to fire despite its items", f)
	}
	got := in.Injected()
	if len(got) != 3 || got[1].Seq != 1 || got[1].Call != (fault.Call{Method: method, Resource: "bucket/key"}) || got[2].Seq != 2 {
		t.Fatalf("Injected = %v", got)
	}
	var none *fault.Injector
	if _, ok := none.DecideItem(method, "bucket/key"); ok {
		t.Fatal("a nil injector decided an item")
	}
}

func TestOnlyRulesForTheBatchMethodItselfDecideItems(t *testing.T) {
	object := fault.Call{Method: "s3.DeleteObject", Resource: "bucket/key"}
	for _, method := range []string{"", "s3.*"} {
		in := fault.New().Add(fault.Rule{Method: method, Resource: "bucket/key", Nth: 1, Fault: fault.Unavailable()})
		if f, ok := in.DecideItem("s3.DeleteObjects", "bucket/key"); ok {
			t.Errorf("a rule for %q decided an item: %v", method, f)
		}
		if _, ok := in.Decide(object); !ok {
			t.Errorf("a rule for %q did not fire on its first call: an item counted toward its Nth", method)
		}
	}
}

func TestItemRulesCountEveryNameTheyMatch(t *testing.T) {
	const method = "s3.DeleteObjects"
	names := []string{"bucket/key?versionId=v", "bucket/key"}
	in := fault.New().Add(
		fault.Rule{Method: method, Resource: names[1], Nth: 2, Fault: fault.Reject(http.StatusServiceUnavailable, "SlowDown")},
		fault.Rule{Method: method, Resource: names[0], Times: 1, Fault: fault.Reject(http.StatusNotFound, "NoSuchVersion")},
	)
	var reasons []string
	for range 3 {
		f, _ := in.DecideItem(method, names...)
		reasons = append(reasons, f.Reason)
	}
	if want := []string{"NoSuchVersion", "SlowDown", ""}; !slices.Equal(reasons, want) {
		t.Fatalf("reasons = %q, want %q: the version's rule decides first, and the key's counts the item it lost", reasons, want)
	}
	if got := in.Injected(); len(got) != 2 || got[0].Call.Resource != names[0] || got[1].Call.Resource != names[1] {
		t.Fatalf("Injected = %v", got)
	}

	in = fault.New().Add(
		fault.Rule{Method: method, Resource: names[1], Times: 1, Fault: fault.Reject(http.StatusServiceUnavailable, "SlowDown")},
		fault.Rule{Method: method, Resource: names[0], Times: 1, Fault: fault.Reject(http.StatusNotFound, "NoSuchVersion")},
	)
	first, _ := in.DecideItem(method, names...)
	second, _ := in.DecideItem(method, names...)
	if first.Reason != "NoSuchVersion" || second.Reason != "SlowDown" {
		t.Fatalf("reasons = %q, %q: a rule naming the version decides before an earlier one naming the key", first.Reason, second.Reason)
	}
}

func TestFirstFiringRuleWins(t *testing.T) {
	in := fault.New().Add(
		fault.Rule{Method: insert.Method, Nth: 1, Fault: fault.LoseResponse()},
		fault.Rule{Method: insert.Method, Fault: fault.Unavailable()},
	)
	first, _ := in.Decide(insert)
	second, _ := in.Decide(insert)
	if first.Mode != fault.ModeLoseResponse || second.Mode != fault.ModeReject {
		t.Fatalf("faults = %v, %v", first, second)
	}
}

func TestRandomIsReproducibleFromItsSeed(t *testing.T) {
	run := func(seed uint64) []bool {
		return decide(fault.New(fault.Seed(seed)).Random(0.3, fault.Unavailable(), fault.LoseResponse()), insert, 200)
	}
	a, b := run(7), run(7)
	if !slices.Equal(a, b) {
		t.Fatal("the same seed made different decisions")
	}
	if slices.Equal(a, run(8)) {
		t.Fatal("different seeds made the same 200 decisions")
	}
	n := 0
	for _, failed := range a {
		if failed {
			n++
		}
	}
	if n < 30 || n > 90 {
		t.Fatalf("%d of 200 calls failed at rate 0.3", n)
	}
}

func TestRulesTakePrecedenceOverRandom(t *testing.T) {
	in := fault.New().Add(fault.Rule{Method: insert.Method, Fault: fault.Delay(time.Second)}).Random(1, fault.Unavailable())
	if f, ok := in.Decide(insert); !ok || f.Mode != fault.ModePass || f.Delay != time.Second {
		t.Fatalf("Decide = %v, %v", f, ok)
	}
}

func TestDecideIsSafeForConcurrentUse(t *testing.T) {
	in := fault.New().Add(fault.Rule{Method: insert.Method, Times: 50, Fault: fault.Unavailable()})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { decide(in, insert, 25) })
	}
	wg.Wait()
	if got := len(in.Injected()); got != 50 {
		t.Fatalf("%d faults injected, want 50", got)
	}
}

func TestFaultString(t *testing.T) {
	for _, tc := range []struct {
		f    fault.Fault
		want string
	}{
		{fault.Unavailable(), "reject 503 backendError"},
		{fault.LoseResponse(), "lose response"},
		{fault.Delay(2 * time.Second), "pass after 2s"},
		{fault.FailOperation(http.StatusInternalServerError), "fail operation 500 backendError"},
		{fault.FailOperation(http.StatusConflict).WithRPCCode(fault.CodeAborted), "fail operation 409 ABORTED backendError"},
		{fault.Fault{Mode: 99}, "Mode(99)"},
	} {
		if got := tc.f.String(); got != tc.want {
			t.Errorf("String() = %q, want %q", got, tc.want)
		}
	}
}

func TestErrorMessage(t *testing.T) {
	if got, want := fault.Unavailable().WithMessage("try later").ErrorMessage(), "try later"; got != want {
		t.Fatalf("ErrorMessage = %q, want %q", got, want)
	}
	if got, want := fault.Unavailable().ErrorMessage(), "squall: injected fault (reject 503 backendError)"; got != want {
		t.Fatalf("ErrorMessage = %q, want %q", got, want)
	}
	if got, want := fault.Reject(http.StatusConflict, "alreadyExists").WithMessage("taken").String(), `reject 409 alreadyExists "taken"`; got != want {
		t.Fatalf("String = %q, want %q", got, want)
	}
}

func TestWithRPCCode(t *testing.T) {
	for _, tc := range []struct {
		name       string
		f          fault.Fault
		wantStatus int
		wantCode   fault.RPCCode
	}{
		{"an operation keeps its status", fault.FailOperation(http.StatusInternalServerError).WithRPCCode(fault.CodeUnknown), http.StatusInternalServerError, fault.CodeUnknown},
		{"a rejection keeps its status", fault.Reject(http.StatusConflict, "aborted").WithRPCCode(fault.CodeAborted), http.StatusConflict, fault.CodeAborted},
		{"no status takes the code's", fault.Fault{Mode: fault.ModeReject}.WithRPCCode(fault.CodeAborted), http.StatusConflict, fault.CodeAborted},
		{"no status takes UNKNOWN's", fault.Fault{Mode: fault.ModeFailOperation}.WithRPCCode(fault.CodeUnknown), http.StatusInternalServerError, fault.CodeUnknown},
		{"OK leaves the code to the status", fault.Unavailable().WithRPCCode(fault.CodeOK), http.StatusServiceUnavailable, fault.CodeOK},
		{"OK sets no status", fault.Fault{Mode: fault.ModeReject}.WithRPCCode(fault.CodeOK), 0, fault.CodeOK},
		{"OK on an operation sets no status", fault.Fault{Mode: fault.ModeFailOperation}.WithRPCCode(fault.CodeOK), 0, fault.CodeOK},
		{"an undefined code takes UNKNOWN's status", fault.Fault{Mode: fault.ModeReject}.WithRPCCode(17), http.StatusInternalServerError, 17},
	} {
		if tc.f.Status != tc.wantStatus || tc.f.RPCCode != tc.wantCode {
			t.Errorf("%s: status %d code %v, want %d %v", tc.name, tc.f.Status, tc.f.RPCCode, tc.wantStatus, tc.wantCode)
		}
	}
	base := fault.FailOperation(http.StatusConflict)
	if base.WithRPCCode(fault.CodeAborted); base.RPCCode != fault.CodeOK {
		t.Error("WithRPCCode changed the fault it was called on")
	}
}

func TestRPCCodeNamesAndStatuses(t *testing.T) {
	for code, want := range map[fault.RPCCode]struct {
		name   string
		status int
	}{
		fault.CodeOK:                 {"OK", http.StatusOK},
		fault.CodeCancelled:          {"CANCELLED", 499},
		fault.CodeUnknown:            {"UNKNOWN", http.StatusInternalServerError},
		fault.CodeInvalidArgument:    {"INVALID_ARGUMENT", http.StatusBadRequest},
		fault.CodeDeadlineExceeded:   {"DEADLINE_EXCEEDED", http.StatusGatewayTimeout},
		fault.CodeNotFound:           {"NOT_FOUND", http.StatusNotFound},
		fault.CodeAlreadyExists:      {"ALREADY_EXISTS", http.StatusConflict},
		fault.CodePermissionDenied:   {"PERMISSION_DENIED", http.StatusForbidden},
		fault.CodeResourceExhausted:  {"RESOURCE_EXHAUSTED", http.StatusTooManyRequests},
		fault.CodeFailedPrecondition: {"FAILED_PRECONDITION", http.StatusBadRequest},
		fault.CodeAborted:            {"ABORTED", http.StatusConflict},
		fault.CodeOutOfRange:         {"OUT_OF_RANGE", http.StatusBadRequest},
		fault.CodeUnimplemented:      {"UNIMPLEMENTED", http.StatusNotImplemented},
		fault.CodeInternal:           {"INTERNAL", http.StatusInternalServerError},
		fault.CodeUnavailable:        {"UNAVAILABLE", http.StatusServiceUnavailable},
		fault.CodeDataLoss:           {"DATA_LOSS", http.StatusInternalServerError},
		fault.CodeUnauthenticated:    {"UNAUTHENTICATED", http.StatusUnauthorized},
		17:                           {"RPCCode(17)", http.StatusInternalServerError},
		-1:                           {"RPCCode(-1)", http.StatusInternalServerError},
	} {
		if code.String() != want.name || code.HTTPStatus() != want.status {
			t.Errorf("code %d = %s %d, want %s %d", int(code), code, code.HTTPStatus(), want.name, want.status)
		}
	}
	if int(fault.CodeAborted) != 10 || int(fault.CodeUnknown) != 2 || int(fault.CodeUnauthenticated) != 16 {
		t.Error("codes are not google.rpc.Code's numbers")
	}
}
