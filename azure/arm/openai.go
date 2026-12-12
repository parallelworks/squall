package arm

import (
	"cmp"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

// OpenAI returns the Azure OpenAI data plane of the server's Cognitive
// Services accounts, an [http.Handler] to serve with [net/http/httptest]. It
// takes the account's custom subdomain from a host name such as
// {subdomain}.openai.azure.com or {subdomain}.cognitiveservices.azure.com,
// or else from the first path segment, so a client reaches the account at
// {server URL}/{subdomain}/.
func (s *Server) OpenAI() http.Handler { return http.HandlerFunc(s.serveOpenAI) }

// ingestionJob is an Azure OpenAI On Your Data ingestion job.
type ingestionJob struct {
	body map[string]any
	runs []*ingestionRun
}

// ingestionRun is one run of an ingestion job.
type ingestionRun struct {
	id     string
	status string
	err    string
	// wait is how many more reads see the run running.
	wait int
	// made is what the run made in a search service, or nil.
	made *ingestionAssets
}

// ingestionAssets are the index, data source and indexer a run made in svc.
type ingestionAssets struct {
	svc     *resource
	name    string
	indexer *indexer
	// keep keeps the indexer once the run ends.
	keep bool
}

const (
	jobRunning   = "running"
	jobSucceeded = "succeeded"
	jobFailed    = "failed"
)

type openAICall struct {
	r         *http.Request
	subdomain string
	// base is the URL the account is addressed at, for operation-location.
	base    string
	job     string
	run     string
	account *resource
	// opFault, when set, is the error the job's run must end in.
	opFault *apiError
}

type openAIOp struct {
	// name is the operation's ID in the REST API's specification, which fault rules match.
	name string
	h    func(s *Server, c *openAICall) (*reply, *apiError)
}

var (
	createJobOp = &openAIOp{"IngestionJobs_Create", (*Server).putIngestionJob}
	getJobOp    = &openAIOp{"IngestionJobs_Get", (*Server).getIngestionJob}
	getRunOp    = &openAIOp{"IngestionJobRuns_Get", (*Server).getIngestionRun}
	listRunsOp  = &openAIOp{"IngestionJobRuns_List", (*Server).listIngestionRuns}
)

// openAIKinds are the account kinds that serve the Azure OpenAI data plane.
var openAIKinds = []string{"AIServices", "OpenAI"}

func parseOpenAIRequest(r *http.Request) (*openAICall, *openAIOp) {
	c := &openAICall{r: r}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	c.base = scheme + "://" + r.Host
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/")
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	if labels := strings.Split(host, "."); len(labels) > 3 && (strings.EqualFold(labels[1], "openai") || strings.EqualFold(labels[1], "cognitiveservices")) {
		c.subdomain = labels[0]
	} else {
		c.subdomain, path, _ = strings.Cut(path, "/")
		c.base += "/" + c.subdomain
	}
	rest, ok := strings.CutPrefix(path, "openai/ingestion/jobs/")
	if !ok {
		return c, nil
	}
	job, runs, nested := strings.Cut(rest, "/")
	if job == "" {
		return c, nil
	}
	c.job, _ = url.PathUnescape(job)
	switch {
	case !nested && r.Method == http.MethodPut:
		return c, createJobOp
	case !nested && r.Method == http.MethodGet:
		return c, getJobOp
	case !nested || r.Method != http.MethodGet:
		return c, nil
	case runs == "runs":
		return c, listRunsOp
	}
	run, ok := strings.CutPrefix(runs, "runs/")
	if !ok || run == "" || strings.Contains(run, "/") {
		return c, nil
	}
	c.run, _ = url.PathUnescape(run)
	return c, getRunOp
}

// resource is what fault rules for op match: {subdomain}/ingestion/jobs/{jobId},
// with /runs or /runs/{runId} for a job's runs.
func (c *openAICall) resource(op *openAIOp) string {
	res := strings.ToLower(c.subdomain) + "/ingestion/jobs/" + c.job
	switch op {
	case listRunsOp:
		res += "/runs"
	case getRunOp:
		res += "/runs/" + c.run
	}
	return res
}

func (s *Server) serveOpenAI(w http.ResponseWriter, r *http.Request) {
	c, op := parseOpenAIRequest(r)
	if op == nil || r.URL.Query().Get("api-version") == "" {
		writeOpenAIError(w, newError(http.StatusNotFound, "404", "Resource not found"))
		return
	}
	if err := s.admitOpenAI(c); err != nil {
		writeOpenAIError(w, err)
		return
	}
	f, _ := s.faults.Decide(fault.Call{Method: op.name, Resource: c.resource(op)})
	reject := f.Mode == fault.ModeReject || f.Mode == fault.ModeFailOperation && op != createJobOp
	if f.Mode == fault.ModeFailOperation && !reject {
		c.opFault = openAIFaultError(f)
	}
	stub.Serve(w, r, f, reject, "application/json", func() { writeOpenAIError(w, openAIFaultError(f)) }, func() (func(), bool) {
		s.mu.Lock()
		rep, err := op.h(s, c)
		s.mu.Unlock()
		if err != nil {
			return func() { writeOpenAIError(w, err) }, false
		}
		return func() { writeJSON(w, rep.status, rep.header, rep.body) }, true
	})
}

// admitOpenAI finds the account c names and checks its key.
func (s *Server) admitOpenAI(c *openAICall) *apiError {
	s.mu.Lock()
	defer s.mu.Unlock()
	acct := s.subdomainHolder(c.subdomain)
	if acct == nil || s.resources[key(acct.id)] != acct || !slices.Contains(openAIKinds, str(acct.top, "kind")) {
		return newError(http.StatusNotFound, "404", "Resource not found")
	}
	key := c.r.Header.Get("api-key")
	switch {
	case key == "" && strings.HasPrefix(c.r.Header.Get("Authorization"), "Bearer "):
		return unsupported("Microsoft Entra ID tokens are not supported; send an account key in api-key")
	case key == "":
		return newError(http.StatusUnauthorized, "401",
			"Access denied due to missing subscription key. Make sure to include subscription key when making requests to an API.")
	case key != accessKey(acct, "key1", 84) && key != accessKey(acct, "key2", 84):
		return newError(http.StatusUnauthorized, "401",
			"Access denied due to invalid subscription key or wrong API endpoint. Make sure to provide a valid key for an active subscription and use a correct regional API endpoint for your resource.")
	}
	c.account = acct
	return nil
}

// openAIFaultError is the error a fault answers with. The fault package's
// generic reasons become the HTTP status, as Azure OpenAI writes its codes.
func openAIFaultError(f fault.Fault) *apiError {
	status := cmp.Or(f.Status, http.StatusServiceUnavailable)
	code := f.Reason
	switch code {
	case "", "backendError":
		code = strconv.Itoa(status)
	case "rateLimitExceeded":
		code, status = "429", http.StatusTooManyRequests
	}
	return &apiError{Status: status, Code: code, Message: f.ErrorMessage()}
}

func writeOpenAIError(w http.ResponseWriter, e *apiError) {
	writeJSON(w, e.Status, e.Header, encode(map[string]any{"error": map[string]any{"code": e.Code, "message": e.Message}}))
}

// invalidPayload fails a request body, with the ErrorCode the REST API's
// specification defines for one.
func invalidPayload(format string, args ...any) *apiError {
	return newError(http.StatusBadRequest, "invalidPayload", format, args...)
}

// jobMembers are the members an ingestion job takes.
var jobMembers = []string{
	"completionAction", "compute", "dataRefreshIntervalInHours", "datasource", "jobId", "kind", "searchServiceConnection", "target", "workspaceId",
}

// completionActions are the values the IngestionJobCompletionAction enum takes.
var completionActions = []string{"cleanUpTempAssets", "keepAllAssets"}

// putIngestionJob creates the job, or replaces it, and starts a run, which
// operation-location names.
func (s *Server) putIngestionJob(c *openAICall) (*reply, *apiError) {
	body, err := readObject(c.r)
	if err != nil {
		return nil, invalidPayload("%s", err.Message)
	}
	for _, k := range slices.Sorted(maps.Keys(body)) {
		if !slices.Contains(jobMembers, k) {
			return nil, invalidPayload("The ingestion job has an unknown member '%s'.", k)
		}
	}
	if id := str(body, "jobId"); id != "" && id != c.job {
		return nil, invalidPayload("The jobId '%s' in the body does not match the jobId '%s' in the URL.", id, c.job)
	}
	var required []string
	switch str(body, "kind") {
	case "SystemCompute":
		required = []string{"searchServiceConnection", "datasource"}
	case "UserCompute":
		required = []string{"workspaceId", "compute", "target", "datasource"}
	default:
		return nil, invalidPayload("The ingestion job's kind must be SystemCompute or UserCompute.")
	}
	for _, k := range required {
		if body[k] == nil {
			return nil, invalidPayload("A %s ingestion job needs %s.", str(body, "kind"), k)
		}
	}
	if a, set := body["completionAction"]; set {
		if a, _ := a.(string); !slices.Contains(completionActions, a) {
			return nil, invalidPayload("The completionAction must be cleanUpTempAssets or keepAllAssets.")
		}
	}
	body["jobId"] = c.job
	if c.account.jobs == nil {
		c.account.jobs = map[string]*ingestionJob{}
	}
	job := &ingestionJob{body: body}
	c.account.jobs[c.job] = job
	run := s.startIngestion(job, c.opFault)
	rep := ok200(body)
	rep.header = http.Header{}
	rep.header.Set("operation-location", c.base+"/openai/ingestion/jobs/"+url.PathEscape(c.job)+"/runs/"+run.id+
		"?api-version="+url.QueryEscape(c.r.URL.Query().Get("api-version")))
	return rep, nil
}

func jobOf(c *openAICall) (*ingestionJob, *apiError) {
	job := c.account.jobs[c.job]
	if job == nil {
		return nil, newError(http.StatusNotFound, "notFound", "The ingestion job '%s' was not found.", c.job)
	}
	return job, nil
}

func (s *Server) getIngestionJob(c *openAICall) (*reply, *apiError) {
	job, err := jobOf(c)
	if err != nil {
		return nil, err
	}
	return ok200(job.body), nil
}

// getIngestionRun answers the run, counting the read toward it.
func (s *Server) getIngestionRun(c *openAICall) (*reply, *apiError) {
	job, err := jobOf(c)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(job.runs, func(run *ingestionRun) bool { return run.id == c.run })
	if i < 0 {
		return nil, newError(http.StatusNotFound, "notFound", "The run '%s' of the ingestion job '%s' was not found.", c.run, c.job)
	}
	s.readRun(job.runs[i])
	return ok200(job.runs[i].render(c.job)), nil
}

// listIngestionRuns answers the job's runs, counting the read toward each.
func (s *Server) listIngestionRuns(c *openAICall) (*reply, *apiError) {
	job, err := jobOf(c)
	if err != nil {
		return nil, err
	}
	value := make([]any, 0, len(job.runs))
	for _, run := range job.runs {
		s.readRun(run)
		value = append(value, run.render(c.job))
	}
	return ok200(map[string]any{"value": value}), nil
}

func (run *ingestionRun) render(job string) map[string]any {
	m := map[string]any{"jobId": job, "runId": run.id, "status": run.status, "warnings": []any{}}
	if run.err != "" {
		m["error"] = map[string]any{"message": run.err, "innerErrors": []any{}}
	}
	return m
}

// startIngestion starts a run of job. It fails at once with failure, when
// set, or when a connection the server holds does not check out, and
// otherwise runs until the reads [WithSettleAfter] sets are spent. The caller
// holds s.mu.
func (s *Server) startIngestion(job *ingestionJob, failure *apiError) *ingestionRun {
	run := &ingestionRun{id: s.newHex(), status: jobRunning, wait: max(s.settleAfter, 0)}
	job.runs = []*ingestionRun{run}
	why := ""
	if failure != nil {
		why = failure.Message
	} else {
		run.made, why = s.ingest(job.body)
	}
	switch {
	case why != "":
		run.status, run.err = jobFailed, why
	case s.settleAfter == 0:
		s.finishIngestion(run)
	}
	return run
}

// readRun counts a read toward run. The caller holds s.mu.
func (s *Server) readRun(run *ingestionRun) {
	if run.status != jobRunning || s.settleAfter < 0 {
		return
	}
	if run.wait == 0 {
		s.finishIngestion(run)
	} else {
		run.wait--
	}
}

// finishIngestion ends run, if it is running, in success. The indexer it
// made finishes its execution and is deleted unless the run keeps it. The
// caller holds s.mu.
func (s *Server) finishIngestion(run *ingestionRun) {
	if run.status != jobRunning {
		return
	}
	run.status = jobSucceeded
	made := run.made
	if made == nil || s.resources[key(made.svc.id)] != made.svc {
		return
	}
	st := s.searchStateOf(made.svc)
	if st.indexers[made.name] != made.indexer {
		return
	}
	if made.indexer.running() {
		s.finishRun(made.indexer.runs[0])
	}
	if !made.keep {
		delete(st.indexers, made.name)
	}
}

// settleJobs ends the ingestion runs of res that are running. The caller holds s.mu.
func (s *Server) settleJobs(res *resource) {
	for _, job := range res.jobs {
		for _, run := range job.runs {
			s.finishIngestion(run)
		}
	}
}

// ingest makes a SystemCompute job's index, data source and indexer in the
// search service it names, once its connections check out. It makes nothing
// for a job whose search connection is not an endpoint and key of a search
// service the server holds, or whose data source is not a storage connection
// string, and returns why the run fails when a connection does not check out.
// The caller holds s.mu.
func (s *Server) ingest(job map[string]any) (*ingestionAssets, string) {
	search, _ := job["searchServiceConnection"].(map[string]any)
	source, _ := job["datasource"].(map[string]any)
	storage, _ := source["connection"].(map[string]any)
	if str(job, "kind") != "SystemCompute" || str(search, "kind") != "EndpointWithKey" ||
		str(source, "kind") != "Storage" || str(storage, "kind") != "ConnectionString" {
		return nil, ""
	}
	svc := s.searchServiceAt(str(search, "endpoint"))
	if svc == nil {
		return nil, ""
	}
	if !isAdminKey(svc, str(search, "key")) {
		return nil, searchKeyRefused
	}
	conn := str(storage, "connectionString")
	settings := connectionSettings(conn)
	acct := s.accountNamed(settings["accountname"])
	switch {
	case acct == nil:
		return nil, "The specified resource does not exist."
	case !isStorageKey(acct, settings["accountkey"]):
		return nil, "This request is not authorized to perform this operation."
	}
	container := str(source, "containerName")
	s.deletedContainers(acct)
	if res := s.resources[key(containerID(acct, container))]; res == nil || res.name != container {
		return nil, "The specified container does not exist."
	}
	id := str(job, "jobId")
	index, dataSource, name := id+"-index", id+"-datasource", id+"-indexer"
	if err := cmp.Or(checkSearchName("index", index, indexNames), checkSearchName("data source", dataSource, objectNames),
		checkSearchName("indexer", name, objectNames)); err != nil {
		return nil, err.Message
	}
	st := s.searchStateOf(svc)
	if st.indexes[index] == nil {
		body := map[string]any{"name": index, "fields": ingestionFields()}
		fields, keyField, _ := indexFields(body)
		st.indexes[index] = &searchIndex{body: body, etag: s.searchETag(), key: keyField, fields: fields, docs: map[string]map[string]any{}}
	}
	st.dataSources[dataSource] = &searchObject{etag: s.searchETag(), body: map[string]any{
		"name": dataSource, "type": "azureblob", "credentials": map[string]any{"connectionString": conn}, "container": map[string]any{"name": container},
	}}
	def := map[string]any{"name": name, "dataSourceName": dataSource, "targetIndexName": index}
	made := &ingestionAssets{svc: svc, name: name, keep: str(job, "completionAction") == "keepAllAssets"}
	if hours := intOf(job["dataRefreshIntervalInHours"]); hours > 0 {
		def["schedule"] = map[string]any{"interval": "PT" + strconv.Itoa(hours) + "H"}
		made.keep = true
	}
	ix := st.indexers[name]
	if ix == nil {
		ix = &indexer{}
		st.indexers[name] = ix
	}
	ix.body, ix.etag = def, s.searchETag()
	if !ix.running() {
		s.startRun(ix, nil)
	}
	made.indexer = ix
	return made, ""
}

// ingestionFields are the fields of the index an ingestion run makes, which
// Microsoft does not document.
func ingestionFields() []any {
	return []any{
		map[string]any{"name": "id", "type": "Edm.String", "key": true},
		map[string]any{"name": "content", "type": "Edm.String", "searchable": true},
		map[string]any{"name": "title", "type": "Edm.String", "searchable": true},
		map[string]any{"name": "filepath", "type": "Edm.String"},
		map[string]any{"name": "url", "type": "Edm.String"},
	}
}

// connectionSettings reads a storage connection string's settings, by name in
// lower case.
func connectionSettings(conn string) map[string]string {
	settings := map[string]string{}
	for part := range strings.SplitSeq(conn, ";") {
		if name, value, ok := strings.Cut(part, "="); ok {
			settings[strings.ToLower(strings.TrimSpace(name))] = strings.TrimSpace(value)
		}
	}
	return settings
}
