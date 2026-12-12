package arm_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/cognitiveservices/armcognitiveservices"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/operationalinsights/armoperationalinsights/v3"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"

	"github.com/parallelworks/squall/azure/arm"
	"github.com/parallelworks/squall/fault"
)

// openAI creates an AIServices account with the subdomain domain and returns
// a client of its Azure OpenAI data plane that sends its second key.
func (c *clients) openAI(t *testing.T, name, domain string) *rest {
	t.Helper()
	c.createGroup(t, group, nil)
	c.createCognitiveAccount(t, name, domain)
	keys, err := c.cognitive.ListKeys(t.Context(), group, name, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(c.server.OpenAI())
	t.Cleanup(srv.Close)
	return &rest{t: t, base: srv.URL + "/" + domain + "/openai", key: *keys.Key2, version: "2024-05-01-preview"}
}

func ingestionJob() map[string]any {
	return map[string]any{
		"kind": "SystemCompute",
		"searchServiceConnection": map[string]any{
			"kind": "EndpointWithKey", "endpoint": "https://find.search.windows.net", "key": "k",
		},
		"datasource": map[string]any{
			"kind": "Storage", "connection": map[string]any{"kind": "ConnectionString", "connectionString": "c"}, "containerName": "docs",
			"chunking":   map[string]any{"maxChunkSizeInTokens": 1024},
			"embeddings": []any{map[string]any{"connection": map[string]any{"kind": "RelativeConnection"}, "deploymentName": "ada"}},
		},
		"dataRefreshIntervalInHours": 24,
		"completionAction":           "keepAllAssets",
	}
}

// connectedJob is an ingestion job whose run reads the container docs of the
// storage account conn names into the search service at endpoint, with key.
func connectedJob(endpoint, key, conn string) map[string]any {
	job := ingestionJob()
	job["searchServiceConnection"] = map[string]any{"kind": "EndpointWithKey", "endpoint": endpoint, "key": key}
	job["datasource"].(map[string]any)["connection"] = map[string]any{"kind": "ConnectionString", "connectionString": conn}
	return job
}

func storageConnection(account, key string) string {
	return "DefaultEndpointsProtocol=https;AccountName=" + account + ";AccountKey=" + key + ";EndpointSuffix=core.windows.net"
}

const findEndpoint = "https://find.search.windows.net"

// ingestionTargets creates a search service find, a storage account docstore
// with a container docs and an AIServices account, and returns clients of
// the Azure OpenAI and Search data planes and the storage account's second
// key.
func (c *clients) ingestionTargets(t *testing.T) (api, search *rest, accountKey string) {
	t.Helper()
	search = c.searchService(t, "find")
	c.createAccount(t, group, "docstore")
	if _, err := c.containers.Create(t.Context(), group, "docstore", "docs", armstorage.BlobContainer{}, nil); err != nil {
		t.Fatal(err)
	}
	keys, err := c.accounts.ListKeys(t.Context(), group, "docstore", nil)
	if err != nil {
		t.Fatal(err)
	}
	return c.openAI(t, "ai", "ai-sub"), search, *keys.Keys[1].Value
}

// runPath returns the path, under api's base, of the run that the
// operation-location of api's last answer names.
func runPath(t *testing.T, api *rest) string {
	t.Helper()
	loc := api.answered.Get("operation-location")
	path, ok := strings.CutPrefix(loc, api.base)
	path, query, _ := strings.Cut(path, "?")
	if !ok || !strings.Contains(path, "/runs/") || query != "api-version="+api.version {
		t.Fatalf("operation-location = %q", loc)
	}
	return path
}

func restCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func TestIngestionJobs(t *testing.T) {
	c := setup(t, arm.WithSettleAfter(1))
	api := c.openAI(t, "ai", "ai-sub")
	status, got := api.do("PUT", "/ingestion/jobs/nightly", ingestionJob())
	if status != http.StatusOK || got["jobId"] != "nightly" || got["completionAction"] != "keepAllAssets" || got["status"] != nil || got["error"] != nil {
		t.Fatalf("create = %d %v", status, got)
	}
	run := runPath(t, api)
	if _, got := api.do("GET", run, nil); got["status"] != "running" || got["jobId"] != "nightly" || !strings.HasSuffix(run, "/runs/"+got["runId"].(string)) {
		t.Fatalf("a run's first read = %v", got)
	}
	if status, got := api.do("GET", run, nil); status != http.StatusOK || got["status"] != "succeeded" || got["error"] != nil {
		t.Fatalf("a run after its reads = %d %v", status, got)
	}
	if status, got := api.do("GET", "/ingestion/jobs/nightly", nil); status != http.StatusOK || got["jobId"] != "nightly" || got["status"] != nil {
		t.Fatalf("get = %d %v", status, got)
	}
	api.do("PUT", "/ingestion/jobs/nightly", ingestionJob())
	again := runPath(t, api)
	if again == run {
		t.Fatalf("a job put again named its earlier run %s", run)
	}
	c.server.Settle()
	status, list := api.do("GET", "/ingestion/jobs/nightly/runs", nil)
	runs, _ := list["value"].([]any)
	if status != http.StatusOK || len(runs) != 1 || runs[0].(map[string]any)["status"] != "succeeded" ||
		!strings.HasSuffix(again, "/"+runs[0].(map[string]any)["runId"].(string)) {
		t.Fatalf("the runs of a job put again, after Settle = %d %v", status, list)
	}
	if status, got := api.do("GET", "/ingestion/jobs/weekly", nil); status != http.StatusNotFound || restCode(got) != "notFound" {
		t.Fatalf("a job that does not exist = %d %v", status, got)
	}
	if status, _ := api.do("GET", "/ingestion/jobs/weekly/runs", nil); status != http.StatusNotFound {
		t.Fatalf("the runs of a job that does not exist = %d", status)
	}
	if status, got := api.do("GET", "/ingestion/jobs/nightly/runs/missing", nil); status != http.StatusNotFound || restCode(got) != "notFound" {
		t.Fatalf("a run that does not exist = %d %v", status, got)
	}
	for name, body := range map[string]map[string]any{
		"no kind":              {"datasource": map[string]any{}},
		"no search connection": {"kind": "SystemCompute", "datasource": map[string]any{}},
		"an unknown member":    {"kind": "SystemCompute", "colour": "red"},
		"a status":             {"kind": "SystemCompute", "searchServiceConnection": map[string]any{}, "datasource": map[string]any{}, "status": "running"},
		"cleanUpAssets": {
			"kind": "SystemCompute", "searchServiceConnection": map[string]any{}, "datasource": map[string]any{}, "completionAction": "cleanUpAssets",
		},
		"a numeric action": {"kind": "SystemCompute", "searchServiceConnection": map[string]any{}, "datasource": map[string]any{}, "completionAction": 1},
	} {
		if status, got := api.do("PUT", "/ingestion/jobs/bad", body); status != http.StatusBadRequest || restCode(got) != "invalidPayload" {
			t.Fatalf("a job with %s = %d %v", name, status, got)
		}
	}
}

func TestIngestionRunFillsTheSearchService(t *testing.T) {
	c := setup(t, arm.WithSettleAfter(1))
	api, search, accountKey := c.ingestionTargets(t)
	job := connectedJob(findEndpoint, search.key, storageConnection("docstore", accountKey))
	job["completionAction"] = "cleanUpTempAssets"
	delete(job, "dataRefreshIntervalInHours")
	if status, got := api.do("PUT", "/ingestion/jobs/docs", job); status != http.StatusOK {
		t.Fatalf("create = %d %v", status, got)
	}
	run := runPath(t, api)
	if status, got := search.do("GET", "/indexes/docs-index", nil); status != http.StatusOK || len(got["fields"].([]any)) == 0 {
		t.Fatalf("the index = %d %v", status, got)
	}
	status, got := search.do("GET", "/datasources/docs-datasource", nil)
	if status != http.StatusOK || got["type"] != "azureblob" || got["container"].(map[string]any)["name"] != "docs" ||
		got["credentials"].(map[string]any)["connectionString"] != nil {
		t.Fatalf("the data source = %d %v", status, got)
	}
	status, got = search.do("GET", "/indexers/docs-indexer", nil)
	if status != http.StatusOK || got["dataSourceName"] != "docs-datasource" || got["targetIndexName"] != "docs-index" || got["schedule"] != nil {
		t.Fatalf("the indexer while the run runs = %d %v", status, got)
	}
	if _, got := api.do("GET", run, nil); got["status"] != "running" {
		t.Fatalf("the run's first read = %v", got)
	}
	if _, got := api.do("GET", run, nil); got["status"] != "succeeded" {
		t.Fatalf("the run after its reads = %v", got)
	}
	if status, _ := search.do("GET", "/indexers/docs-indexer", nil); status != http.StatusNotFound {
		t.Fatalf("the indexer once a run that cleans up ends = %d", status)
	}
	for _, path := range []string{"/indexes/docs-index", "/datasources/docs-datasource"} {
		if status, _ := search.do("GET", path, nil); status != http.StatusOK {
			t.Fatalf("%s once the run ends = %d", path, status)
		}
	}
}

func TestIngestionRunKeepsItsIndexer(t *testing.T) {
	c := setup(t)
	api, search, accountKey := c.ingestionTargets(t)
	conn := storageConnection("docstore", accountKey)
	kept := connectedJob(findEndpoint, search.key, conn)
	delete(kept, "dataRefreshIntervalInHours")
	scheduled := connectedJob(search.base, search.key, conn)
	scheduled["completionAction"] = "cleanUpTempAssets"
	for id, job := range map[string]map[string]any{"kept": kept, "nightly": scheduled} {
		if status, got := api.do("PUT", "/ingestion/jobs/"+id, job); status != http.StatusOK {
			t.Fatalf("create %s = %d %v", id, status, got)
		}
		if _, got := api.do("GET", runPath(t, api), nil); got["status"] != "succeeded" {
			t.Fatalf("the run of %s = %v", id, got)
		}
		for _, path := range []string{"/indexes/" + id + "-index", "/datasources/" + id + "-datasource", "/indexers/" + id + "-indexer"} {
			if status, _ := search.do("GET", path, nil); status != http.StatusOK {
				t.Fatalf("%s once the run ends = %d", path, status)
			}
		}
	}
	if _, got := search.do("GET", "/indexers/nightly-indexer", nil); got["schedule"].(map[string]any)["interval"] != "PT24H" {
		t.Fatalf("the indexer of a job with a refresh interval = %v", got)
	}
	if status, got := search.do("POST", "/indexers('kept-indexer')/search.run", nil); status != http.StatusAccepted {
		t.Fatalf("running the indexer a run kept = %d %v", status, got)
	}
}

func TestIngestionRunChecksConnections(t *testing.T) {
	c := setup(t)
	api, search, accountKey := c.ingestionTargets(t)
	conn := storageConnection("docstore", accountKey)
	noContainer := connectedJob(findEndpoint, search.key, conn)
	noContainer["datasource"].(map[string]any)["containerName"] = "missing"
	for name, tc := range map[string]struct {
		job     map[string]any
		message string
	}{
		"a key that is not an admin key": {connectedJob(findEndpoint, "wrong", conn), "Authorization failed. The api-key is missing or invalid."},
		"a wrong account key": {
			connectedJob(findEndpoint, search.key, storageConnection("docstore", "d3Jvbmc=")), "This request is not authorized to perform this operation.",
		},
		"an account the server does not hold": {
			connectedJob(findEndpoint, search.key, storageConnection("elsewhere", accountKey)), "The specified resource does not exist.",
		},
		"a container that does not exist": {noContainer, "The specified container does not exist."},
	} {
		if status, got := api.do("PUT", "/ingestion/jobs/bad", tc.job); status != http.StatusOK {
			t.Fatalf("create with %s = %d %v", name, status, got)
		}
		status, got := api.do("GET", runPath(t, api), nil)
		e, _ := got["error"].(map[string]any)
		if status != http.StatusOK || got["status"] != "failed" || e["message"] != tc.message || e["innerErrors"] == nil {
			t.Fatalf("the run of a job with %s = %d %v", name, status, got)
		}
		for _, path := range []string{"/indexes/bad-index", "/datasources/bad-datasource", "/indexers/bad-indexer"} {
			if status, _ := search.do("GET", path, nil); status != http.StatusNotFound {
				t.Fatalf("%s after a run with %s = %d", path, name, status)
			}
		}
	}

	managed := connectedJob(findEndpoint, search.key, conn)
	managed["datasource"].(map[string]any)["connection"] = map[string]any{"kind": "EndpointWithManagedIdentity", "endpoint": "https://docstore.blob.core.windows.net/"}
	for name, job := range map[string]map[string]any{
		"a search service the server does not hold": connectedJob("https://elsewhere.search.windows.net", "wrong", conn),
		"a managed identity storage connection":     managed,
	} {
		api.do("PUT", "/ingestion/jobs/other", job)
		if _, got := api.do("GET", runPath(t, api), nil); got["status"] != "succeeded" {
			t.Fatalf("the run of a job with %s = %v", name, got)
		}
		if status, _ := search.do("GET", "/indexes/other-index", nil); status != http.StatusNotFound {
			t.Fatalf("the index of a job with %s = %d", name, status)
		}
	}
}

func TestIngestionJobAuthentication(t *testing.T) {
	c := setup(t)
	api := c.openAI(t, "ai", "ai-sub")
	keys, err := c.cognitive.ListKeys(t.Context(), group, "ai", nil)
	if err != nil {
		t.Fatal(err)
	}
	api.key = *keys.Key1
	if status, _ := api.do("PUT", "/ingestion/jobs/nightly", ingestionJob()); status != http.StatusOK {
		t.Fatalf("the first key = %d", status)
	}
	api.key = "wrong"
	if status, got := api.do("GET", "/ingestion/jobs/nightly", nil); status != http.StatusUnauthorized ||
		!strings.HasPrefix(errorMessage(got), "Access denied due to invalid subscription key") {
		t.Fatalf("a wrong key = %d %v", status, got)
	}
	api.key = ""
	if status, got := api.do("GET", "/ingestion/jobs/nightly", nil); status != http.StatusUnauthorized ||
		!strings.HasPrefix(errorMessage(got), "Access denied due to missing subscription key") {
		t.Fatalf("no key = %d %v", status, got)
	}
	api.key, api.version = *keys.Key1, ""
	if status, _ := api.do("GET", "/ingestion/jobs/nightly", nil); status != http.StatusNotFound {
		t.Fatalf("no api-version = %d", status)
	}
	api.version = "2024-05-01-preview"

	p, err := c.cognitive.BeginCreate(t.Context(), group, "speech", armcognitiveservices.Account{
		Location: new(location), Kind: new("SpeechServices"), SKU: &armcognitiveservices.SKU{Name: new("S0")},
		Properties: &armcognitiveservices.AccountProperties{CustomSubDomainName: new("speech-sub")},
	}, nil)
	if _, err := wait(t, p, err); err != nil {
		t.Fatal(err)
	}
	speechKeys, err := c.cognitive.ListKeys(t.Context(), group, "speech", nil)
	if err != nil {
		t.Fatal(err)
	}
	speech := &rest{t: t, base: strings.Replace(api.base, "/ai-sub/", "/speech-sub/", 1), key: *speechKeys.Key1, version: api.version}
	if status, _ := speech.do("GET", "/ingestion/jobs/nightly", nil); status != http.StatusNotFound {
		t.Fatalf("an account of another kind = %d", status)
	}

	if _, err := c.cognitive.BeginDelete(t.Context(), group, "ai", nil); err != nil {
		t.Fatal(err)
	}
	if status, _ := api.do("GET", "/ingestion/jobs/nightly", nil); status != http.StatusNotFound {
		t.Fatalf("a deleted account = %d", status)
	}
}

func TestIngestionJobFaults(t *testing.T) {
	faults := fault.New()
	c := setup(t, arm.WithFaults(faults), arm.WithSettleAfter(-1))
	api := c.openAI(t, "ai", "ai-sub")
	faults.Add(
		fault.Rule{Method: "IngestionJobs_Create", Resource: "ai-sub/ingestion/jobs/broken", Fault: fault.FailOperation(http.StatusBadRequest).WithMessage("The container is empty.")},
		fault.Rule{Method: "IngestionJobs_Create", Resource: "ai-sub/ingestion/jobs/refused", Fault: fault.Reject(http.StatusBadRequest, "BadRequest")},
	)
	if status, got := api.do("PUT", "/ingestion/jobs/broken", ingestionJob()); status != http.StatusOK || got["status"] != nil {
		t.Fatalf("a job whose run fails = %d %v", status, got)
	}
	if _, got := api.do("GET", runPath(t, api), nil); got["status"] != "failed" || got["error"].(map[string]any)["message"] != "The container is empty." {
		t.Fatalf("a run that fails = %v", got)
	}
	if status, got := api.do("PUT", "/ingestion/jobs/refused", ingestionJob()); status != http.StatusBadRequest || restCode(got) != "BadRequest" {
		t.Fatalf("a refused job = %d %v", status, got)
	}
	api.do("PUT", "/ingestion/jobs/held", ingestionJob())
	held := runPath(t, api)
	faults.Add(fault.Rule{Method: "IngestionJobRuns_Get", Resource: "ai-sub" + held, Times: 1, Fault: fault.Unavailable()})
	if status, got := api.do("GET", held, nil); status != http.StatusServiceUnavailable || restCode(got) != "503" {
		t.Fatalf("a faulted get = %d %v", status, got)
	}
	for range 3 {
		if _, got := api.do("GET", held, nil); got["status"] != "running" {
			t.Fatalf("a held run = %v", got)
		}
	}
	c.server.Settle()
	if _, got := api.do("GET", held, nil); got["status"] != "succeeded" {
		t.Fatalf("a held run after Settle = %v", got)
	}
}

func TestFailProvisioning(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	ws := c.createLogWorkspace(t, "logs")
	if err := c.server.FailProvisioning(*ws.ID); err != nil {
		t.Fatal(err)
	}
	got, err := c.logs.Get(t.Context(), group, "logs", nil)
	if err != nil || *got.Properties.ProvisioningState != armoperationalinsights.WorkspaceEntityStatusFailed {
		t.Fatalf("a failed workspace = %+v, %v", got.Properties, err)
	}
	again := c.createLogWorkspace(t, "logs")
	if *again.Properties.ProvisioningState != armoperationalinsights.WorkspaceEntityStatusSucceeded || *again.Properties.CustomerID != *ws.Properties.CustomerID {
		t.Fatalf("a failed workspace put again = %+v", again.Properties)
	}
	if err := c.server.FailProvisioning(*ws.ID + "x"); err == nil {
		t.Fatal("failing a resource that does not exist succeeded")
	}
}
