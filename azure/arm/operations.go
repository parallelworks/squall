package arm

import (
	"cmp"
	"net/http"
	"strings"
	"time"
)

const (
	opInProgress = "InProgress"
	opSucceeded  = "Succeeded"
	opFailed     = "Failed"
	opCanceled   = "Canceled"
)

// operation is a long-running operation a call started.
type operation struct {
	id string
	// statusPath answers the Azure-AsyncOperation pattern; it is empty for an
	// operation polled through its Location only.
	statusPath string
	// resultPath answers the Location pattern.
	resultPath string
	// resultStatus answers a poll of resultPath once the operation succeeds,
	// with result's body when it is 200 and result is set.
	resultStatus int
	result       func() []byte
	// locationQuery is what the Location URL adds to resultPath, if anything.
	locationQuery string
	// pollStatus answers a poll of statusPath while the operation runs.
	pollStatus int
	status     string
	err        *apiError
	start, end time.Time
	// wait is how many more reads see the operation in progress.
	wait int
	// target is the ID of the resource the operation changes, and state the
	// provisioning state it shows while the operation runs.
	target, state string
	// complete applies the call's effect, returning the error the operation
	// ends in if it fails; it is nil once the operation is done.
	complete func() *apiError
}

type opStatusBody struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Status    string       `json:"status"`
	StartTime string       `json:"startTime"`
	EndTime   string       `json:"endTime,omitzero"`
	Error     *errorDetail `json:"error,omitzero"`
}

// opPaths are the polling paths of an operation, before its ID, the status
// a poll of its status path answers while it runs, if not 200, and the status
// a poll of its result path answers once it succeeds, if not 204.
type opPaths struct {
	status, result string
	pollStatus     int
	resultStatus   int
	// locationQuery is what the Location URL adds to the result path, if anything.
	locationQuery string
}

func providerOps(c *call, namespace, location string) opPaths {
	prefix := "/subscriptions/" + c.val("sub") + "/providers/" + namespace + "/locations/" + location
	return opPaths{status: prefix + "/operations/", result: prefix + "/operationResults/"}
}

func computeOps(c *call, location string) opPaths {
	return providerOps(c, "Microsoft.Compute", location)
}

func networkOps(c *call, location string) opPaths {
	return providerOps(c, "Microsoft.Network", location)
}

func dnsOps(c *call) opPaths {
	prefix := "/subscriptions/" + c.val("sub") + "/resourceGroups/" + c.val("rg") + "/providers/Microsoft.Network/"
	return opPaths{status: prefix + "privateDnsOperationStatuses/", result: prefix + "privateDnsOperationResults/", pollStatus: http.StatusAccepted}
}

func groupOps(c *call) opPaths {
	return opPaths{result: "/subscriptions/" + c.val("sub") + "/operationresults/"}
}

// begin starts an operation. With the call's opFault it fails without
// complete running. Otherwise complete applies the call's effect, at once or
// after the reads [WithSettleAfter] sets; until then the caller shows the
// resource in progress. The caller holds s.mu.
func (s *Server) begin(c *call, paths opPaths, resultStatus int, complete func() *apiError) *operation {
	id := s.newUUID()
	op := &operation{
		id: id, resultPath: paths.result + id, resultStatus: cmp.Or(resultStatus, paths.resultStatus, http.StatusNoContent),
		pollStatus: cmp.Or(paths.pollStatus, http.StatusOK), locationQuery: paths.locationQuery, start: s.now(),
	}
	if paths.status != "" {
		op.statusPath = paths.status + id
	}
	s.keepOperation(op)
	switch {
	case c.opFault != nil:
		op.status, op.err, op.end = opFailed, c.opFault, s.now()
	case s.settleAfter == 0:
		op.done(complete(), s.now())
	default:
		op.status, op.complete, op.wait = opInProgress, complete, max(s.settleAfter, 0)
		s.pending[op] = struct{}{}
	}
	return op
}

// keepOperation stores op, dropping the oldest once the server keeps
// maxOperations. The caller holds s.mu.
func (s *Server) keepOperation(op *operation) {
	s.ops[op.id] = op
	if len(s.opOrder) < maxOperations {
		s.opOrder = append(s.opOrder, op.id)
		return
	}
	delete(s.ops, s.opOrder[s.opNext])
	s.opOrder[s.opNext] = op.id
	s.opNext = (s.opNext + 1) % maxOperations
}

// finish applies op's effect now, if it is still in progress. The caller holds s.mu.
func (s *Server) finish(op *operation) {
	if op == nil || op.complete == nil {
		return
	}
	complete := op.complete
	op.complete = nil
	delete(s.pending, op)
	op.done(complete(), s.now())
}

// done ends op at t, Failed with err when set and Succeeded otherwise.
func (op *operation) done(err *apiError, t time.Time) {
	op.status, op.err, op.end = opSucceeded, err, t
	if err != nil {
		op.status = opFailed
	}
}

// preempt ends op as Compute ends an operation a newer call supersedes: what
// it did stands, and it reports Canceled with OperationPreempted. The caller
// holds s.mu.
func (s *Server) preempt(op *operation) {
	if op == nil || op.complete == nil {
		return
	}
	s.finish(op)
	op.status = opCanceled
	op.err = newError(http.StatusConflict, "OperationPreempted", "Operation execution has been preempted by a more recent operation.")
}

// observe counts one read of op while it is in progress, and finishes it once
// the reads [WithSettleAfter] sets are spent. The caller holds s.mu.
func (s *Server) observe(op *operation) {
	if op == nil || op.complete == nil || s.settleAfter < 0 {
		return
	}
	if op.wait == 0 {
		s.finish(op)
		return
	}
	op.wait--
}

// observer returns a function that observes each operation once, for a call
// that reads several resources one operation changes. The caller holds s.mu.
func (s *Server) observer() func(*operation) {
	seen := map[*operation]bool{}
	return func(op *operation) {
		if op != nil && !seen[op] {
			seen[op] = true
			s.observe(op)
		}
	}
}

// Settle finishes every operation in progress, with the effects finishing
// has, such as a VM reaching running or a deleted resource group going away,
// ends the search indexer executions and ingestion job runs in progress, and
// takes one step of each snapshot copy that was already running.
func (s *Server) Settle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var copies []*resource
	for _, res := range s.resources {
		if copying(res) {
			copies = append(copies, res)
		}
	}
	for op := range s.pending {
		s.finish(op)
	}
	for _, res := range s.resources {
		if res.searchData != nil {
			s.settleSearch(res.searchData)
		}
		s.settleJobs(res)
	}
	for _, res := range copies {
		if copying(res) {
			s.stepCopy(res)
		}
	}
}

// accepted answers a call that started op. A finished operation answers
// syncStatus with body at once; one in progress or failed answers asyncStatus
// with the headers the SDK polls by, adding a Location URL when location is
// set.
func accepted(c *call, op *operation, syncStatus, asyncStatus int, location bool, body func() []byte) *reply {
	if op.status == opSucceeded {
		return &reply{status: syncStatus, body: body()}
	}
	h := http.Header{}
	h.Set("retry-after-ms", retryAfterMS)
	query := "?api-version=" + c.query("api-version")
	if op.statusPath != "" {
		h.Set("Azure-AsyncOperation", c.base()+op.statusPath+query)
	}
	if location || op.statusPath == "" {
		location := c.base() + op.resultPath + query
		if op.locationQuery != "" {
			location += "&" + op.locationQuery
		}
		h.Set("Location", location)
	}
	return &reply{status: asyncStatus, header: h, body: body()}
}

func noBody() []byte { return nil }

func emptyObject() []byte { return []byte("{}") }

// lookupOperation returns the operation the call's path names. The caller holds s.mu.
func (s *Server) lookupOperation(c *call, result bool) (*operation, *apiError) {
	op, ok := s.ops[c.val("op")]
	if ok {
		path := op.statusPath
		if result {
			path = op.resultPath
		}
		if strings.EqualFold(path, c.r.URL.Path) {
			return op, nil
		}
	}
	return nil, newError(http.StatusNotFound, "NotFound", "The operation '%s' was not found.", c.val("op"))
}

// operationStatus answers a poll of an Azure-AsyncOperation URL.
func (s *Server) operationStatus(c *call) (*reply, *apiError) {
	return s.pollOperation(c, func(*operation) string { return opInProgress })
}

// pollOperation answers a poll of an Azure-AsyncOperation URL, whose status
// reads as running says while the operation runs.
func (s *Server) pollOperation(c *call, running func(*operation) string) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, err := s.lookupOperation(c, false)
	if err != nil {
		return nil, err
	}
	s.observe(op)
	body := opStatusBody{ID: op.statusPath, Name: op.id, Status: op.status, StartTime: timestamp(op.start)}
	if op.status == opInProgress {
		body.Status = running(op)
	} else {
		body.EndTime = timestamp(op.end)
	}
	if op.err != nil {
		body.Error = new(op.err.detail())
	}
	rep := ok(encode(body))
	if op.status == opInProgress {
		rep.status = op.pollStatus
		rep.header = http.Header{"Retry-After-Ms": {retryAfterMS}}
	}
	return rep, nil
}

// operationResult answers a poll of a Location URL: 202 while the operation
// runs, then its result, or its error.
func (s *Server) operationResult(c *call) (*reply, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, err := s.lookupOperation(c, true)
	if err != nil {
		return nil, err
	}
	s.observe(op)
	switch op.status {
	case opInProgress:
		h := http.Header{}
		h.Set("Location", c.base()+c.r.URL.RequestURI())
		h.Set("retry-after-ms", retryAfterMS)
		return &reply{status: http.StatusAccepted, header: h}, nil
	case opFailed, opCanceled:
		return nil, op.err
	}
	rep := &reply{status: op.resultStatus}
	if op.resultStatus == http.StatusOK && op.result != nil {
		rep.body = op.result()
	}
	return rep, nil
}

// onePathOperation answers the polls of an operation whose Azure-AsyncOperation
// and Location URLs share a path, the Location URL adding query, as NetApp's,
// StorageCache's and Cognitive Services' do: with status, and with
// [Server.operationResult] when the query is there.
func (s *Server) onePathOperation(query string, status handler) handler {
	name, value, _ := strings.Cut(query, "=")
	return func(c *call) (*reply, *apiError) {
		if strings.EqualFold(c.query(name), value) {
			return s.operationResult(c)
		}
		return status(c)
	}
}

// acceptedOnePath answers a delete that started op, polled as
// [Server.onePathOperation] describes: 204 when it finished at once, and
// otherwise 202 with both URLs.
func acceptedOnePath(c *call, op *operation, query string) *reply {
	if op.status == opSucceeded {
		return &reply{status: http.StatusNoContent}
	}
	h := http.Header{}
	h.Set("retry-after-ms", retryAfterMS)
	status := c.base() + op.statusPath + "?api-version=" + c.query("api-version")
	h.Set("Azure-AsyncOperation", status)
	h.Set("Location", status+"&"+query)
	return &reply{status: http.StatusAccepted, header: h}
}
