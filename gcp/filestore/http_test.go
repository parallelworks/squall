package filestore_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/compute"
	"github.com/parallelworks/squall/gcp/filestore"
	"github.com/parallelworks/squall/gcp/servicenetworking"
	"github.com/parallelworks/squall/gcp/serviceusage"
)

const (
	zone       = "us-central1-a"
	instances  = "/v1/projects/p/locations/" + zone + "/instances"
	defaultNet = `{"network":"default"}`
)

// do sends one REST call straight to h and decodes the JSON answer.
func do(t *testing.T, h http.Handler, method, path, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body)))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %v in %q", method, path, err, rec.Body)
	}
	return rec.Code, out
}

// body is a create request for an instance of tier and capacity on network, with extra fields.
func body(tier string, capacity int, network, extra string) string {
	return fmt.Sprintf(`{"tier":%q,"fileShares":[{"name":"vol1","capacityGb":"%d"}],"networks":[%s]%s}`, tier, capacity, network, extra)
}

func basic(extra string) string { return body("BASIC_HDD", 1024, defaultNet, extra) }

func create(t *testing.T, s *filestore.Server, id, body string) (int, map[string]any) {
	t.Helper()
	return do(t, s, http.MethodPost, instances+"?instanceId="+id, body)
}

func errorOf(out map[string]any) map[string]any {
	e, _ := out["error"].(map[string]any)
	return e
}

func TestCreateChecksWhatTheAPIDocuments(t *testing.T) {
	tierShare := func(tier, name string, capacity int, extra string) string {
		return fmt.Sprintf(`{"tier":%q,"fileShares":[{"name":%q,"capacityGb":"%d"%s}],"networks":[{"network":"default"}]}`, tier, name, capacity, extra)
	}
	share := func(name string, capacity int, extra string) string {
		return tierShare("BASIC_HDD", name, capacity, extra)
	}
	exports := func(options string) string {
		return fmt.Sprintf(`{"tier":"BASIC_HDD","fileShares":[{"name":"vol1","capacityGb":"1024","nfsExportOptions":[%s]}],"networks":[{"network":"default"}]}`, options)
	}
	zonalExports := func(options string) string {
		return fmt.Sprintf(`{"tier":"ZONAL","fileShares":[{"name":"vol1","capacityGb":"1024","nfsExportOptions":[%s]}],"networks":[{"network":"default"}]}`, options)
	}
	network := func(nc string) string { return body("BASIC_HDD", 1024, nc, "") }
	const admin = `{"ipRanges":["10.0.0.0/16"],"accessMode":"READ_WRITE","squashMode":"NO_ROOT_SQUASH"}`
	for _, tc := range []struct {
		name, location, id, body string
		want                     int
	}{
		{"basic HDD at its minimum", "", "", basic(""), http.StatusOK},
		{"STANDARD, basic HDD's alias", "", "", body("STANDARD", 1024, defaultNet, ""), http.StatusOK},
		{"basic HDD below 1 TiB", "", "", body("BASIC_HDD", 1023, defaultNet, ""), http.StatusBadRequest},
		{"basic HDD at 63.9 TiB", "", "", body("BASIC_HDD", 65_433, defaultNet, ""), http.StatusOK},
		{"basic HDD past 63.9 TiB", "", "", body("BASIC_HDD", 65_434, defaultNet, ""), http.StatusBadRequest},
		{"basic SSD below 2.5 TiB", "", "", body("BASIC_SSD", 2559, defaultNet, ""), http.StatusBadRequest},
		{"basic SSD at 2.5 TiB", "", "", body("BASIC_SSD", 2560, defaultNet, ""), http.StatusOK},
		{"PREMIUM, basic SSD's alias", "", "", body("PREMIUM", 2560, defaultNet, ""), http.StatusOK},
		{"zonal below 1 TiB needs performance config", "", "", body("ZONAL", 512, defaultNet, ""), http.StatusBadRequest},
		{"zonal at 1 TiB", "", "", body("ZONAL", 1024, defaultNet, ""), http.StatusOK},
		{"zonal at the top of the small range", "", "", body("ZONAL", 10_239, defaultNet, ""), http.StatusOK},
		{"zonal off the 2.5 TiB step", "", "", body("ZONAL", 11_000, defaultNet, ""), http.StatusBadRequest},
		{"zonal on the 2.5 TiB step", "", "", body("ZONAL", 12_800, defaultNet, ""), http.StatusOK},
		{"zonal at 100 TiB", "", "", body("ZONAL", 102_400, defaultNet, ""), http.StatusOK},
		{"zonal past 100 TiB", "", "", body("ZONAL", 104_960, defaultNet, ""), http.StatusBadRequest},
		{"zonal in a region", "us-central1", "", body("ZONAL", 1024, defaultNet, ""), http.StatusBadRequest},
		{"regional in a zone", "", "", body("REGIONAL", 1024, defaultNet, ""), http.StatusBadRequest},
		{"regional in a region", "us-central1", "", body("REGIONAL", 1024, defaultNet, ""), http.StatusOK},
		{"enterprise on its step", "us-central1", "", body("ENTERPRISE", 1280, defaultNet, ""), http.StatusOK},
		{"enterprise off its step", "us-central1", "", body("ENTERPRISE", 1300, defaultNet, ""), http.StatusBadRequest},
		{"basic in a region", "us-central1", "", basic(""), http.StatusBadRequest},
		{"high scale", "", "", body("HIGH_SCALE_SSD", 10_240, defaultNet, ""), http.StatusOK},
		{"high scale off its step", "", "", body("HIGH_SCALE_SSD", 10_241, defaultNet, ""), http.StatusBadRequest},
		{"no tier", "", "", `{"fileShares":[{"name":"vol1","capacityGb":"1024"}],"networks":[{"network":"default"}]}`, http.StatusBadRequest},
		{"tier unspecified by number", "", "", `{"tier":0,"fileShares":[{"name":"vol1","capacityGb":"1024"}],"networks":[{"network":"default"}]}`, http.StatusBadRequest},
		{"tier by number", "", "", `{"tier":3,"fileShares":[{"name":"vol1","capacityGb":"1024"}],"networks":[{"network":"default"}]}`, http.StatusOK},
		{"unknown tier", "", "", body("GOLD", 1024, defaultNet, ""), http.StatusBadRequest},
		{"no instance ID", "", "-", basic(""), http.StatusBadRequest},
		{"instance ID with a capital", "", "Abc", basic(""), http.StatusBadRequest},
		{"instance ID starting with a digit", "", "1abc", basic(""), http.StatusBadRequest},
		{"instance ID ending with a hyphen", "", "abc-", basic(""), http.StatusBadRequest},
		{"instance ID of 63", "", strings.Repeat("a", 63), basic(""), http.StatusOK},
		{"instance ID of 64", "", strings.Repeat("a", 64), basic(""), http.StatusBadRequest},
		{"share name of 16 on a basic tier", "", "", share(strings.Repeat("a", 16), 1024, ""), http.StatusOK},
		{"share name of 17 on a basic tier", "", "", share(strings.Repeat("a", 17), 1024, ""), http.StatusBadRequest},
		{"share name of 32 on zonal", "", "", tierShare("ZONAL", strings.Repeat("a", 32), 1024, ""), http.StatusOK},
		{"share name of 33 on zonal", "", "", tierShare("ZONAL", strings.Repeat("a", 33), 1024, ""), http.StatusBadRequest},
		{"share name starting with a digit", "", "", share("1vol", 1024, ""), http.StatusBadRequest},
		{"share name ending with an underscore", "", "", share("vol_", 1024, ""), http.StatusBadRequest},
		{"share name with capitals and an underscore", "", "", share("Vol_1", 1024, ""), http.StatusOK},
		{"share name with a hyphen", "", "", share("vol-1", 1024, ""), http.StatusBadRequest},
		{"no capacity", "", "", share("vol1", 0, ""), http.StatusBadRequest},
		{"no file share", "", "", `{"tier":"BASIC_HDD","fileShares":[],"networks":[{"network":"default"}]}`, http.StatusBadRequest},
		{"two file shares", "", "", `{"tier":"BASIC_HDD","fileShares":[{"name":"a","capacityGb":"1024"},{"name":"b","capacityGb":"1024"}],"networks":[{"network":"default"}]}`, http.StatusBadRequest},
		{"a share restored from a backup", "", "", share("vol1", 1024, `,"sourceBackup":"projects/p/locations/us-central1/backups/b"`), http.StatusBadRequest},
		{"an admin export", "", "", exports(admin), http.StatusOK},
		{"export enums by number", "", "", exports(`{"ipRanges":["10.0.0.0/16"],"accessMode":2,"squashMode":1}`), http.StatusOK},
		{"export defaults grant admin", "", "", exports(`{"ipRanges":["10.0.0.1"]}`), http.StatusOK},
		{"no admin export", "", "", exports(`{"ipRanges":["10.0.0.0/16"],"accessMode":"READ_ONLY"}`), http.StatusBadRequest},
		{"an export without ranges", "", "", exports(`{"accessMode":"READ_WRITE"}`), http.StatusBadRequest},
		{"anon uid without root squash", "", "", exports(`{"ipRanges":["10.0.0.0/16"],"anonUid":"1000"}`), http.StatusBadRequest},
		{"anon uid with root squash", "", "", exports(admin + `,{"ipRanges":["10.1.0.0/16"],"squashMode":"ROOT_SQUASH","anonUid":"1000","anonGid":1000}`), http.StatusOK},
		{"overlapping exports on a basic tier", "", "", exports(admin + `,{"ipRanges":["10.0.3.4"],"accessMode":"READ_ONLY"}`), http.StatusBadRequest},
		{"overlapping exports on zonal", "", "", zonalExports(admin + `,{"ipRanges":["10.0.3.4"],"accessMode":"READ_ONLY"}`), http.StatusOK},
		{"an IPv6 export", "", "", exports(`{"ipRanges":["fd00::/64"]}`), http.StatusBadRequest},
		{"an export that is no address", "", "", exports(`{"ipRanges":["somewhere"]}`), http.StatusBadRequest},
		{"eleven exports", "", "", zonalExports(strings.Repeat(admin+",", 10) + admin), http.StatusBadRequest},
		{"65 export ranges", "", "", exports(`{"ipRanges":[` + strings.Repeat(`"10.0.0.1",`, 64) + `"10.0.0.1"]}`), http.StatusBadRequest},
		{"an export network", "", "", exports(`{"ipRanges":["10.0.0.0/16"],"network":"default"}`), http.StatusBadRequest},
		{"no network", "", "", `{"tier":"BASIC_HDD","fileShares":[{"name":"vol1","capacityGb":"1024"}]}`, http.StatusBadRequest},
		{"two networks", "", "", body("BASIC_HDD", 1024, defaultNet+","+defaultNet, ""), http.StatusBadRequest},
		{"an empty network", "", "", network(`{"network":""}`), http.StatusBadRequest},
		{"a network with a capital", "", "", network(`{"network":"Default"}`), http.StatusBadRequest},
		{"a shared VPC network", "", "", network(`{"network":"projects/host/global/networks/shared"}`), http.StatusOK},
		{"a network in a domain-scoped project", "", "", network(`{"network":"projects/example.com:host/global/networks/shared"}`), http.StatusOK},
		{"a network in a project by number", "", "", network(`{"network":"projects/123456789/global/networks/shared"}`), http.StatusOK},
		{"a network name with a quote", "", "", network(`{"network":"def'ault"}`), http.StatusBadRequest},
		{"a network in a project with a quote", "", "", network(`{"network":"projects/p'x/global/networks/default"}`), http.StatusBadRequest},
		{"a network in a project with a capital", "", "", network(`{"network":"projects/Host/global/networks/shared"}`), http.StatusBadRequest},
		{"a network in a project ending with a hyphen", "", "", network(`{"network":"projects/host-/global/networks/shared"}`), http.StatusBadRequest},
		{"a network in no project", "", "", network(`{"network":"projects//global/networks/shared"}`), http.StatusBadRequest},
		{"a network name with a quote in a project", "", "", network(`{"network":"projects/host/global/networks/sha'red"}`), http.StatusBadRequest},
		{"a network in a nested project", "", "", network(`{"network":"projects/a/b/global/networks/shared"}`), http.StatusBadRequest},
		{"a network URL", "", "", network(`{"network":"https://www.googleapis.com/compute/v1/projects/p/global/networks/default"}`), http.StatusBadRequest},
		{"IPv4 by number", "", "", network(`{"network":"default","modes":[1]}`), http.StatusOK},
		{"an unspecified address mode", "", "", network(`{"network":"default","modes":["ADDRESS_MODE_UNSPECIFIED"]}`), http.StatusBadRequest},
		{"private service connect", "", "", network(`{"network":"default","connectMode":"PRIVATE_SERVICE_CONNECT"}`), http.StatusBadRequest},
		{"private service connect by number", "", "", network(`{"network":"default","connectMode":3}`), http.StatusBadRequest},
		{"a connect mode the API lacks", "", "", network(`{"network":"default","connectMode":9}`), http.StatusBadRequest},
		{"a /29 for a basic tier", "", "", network(`{"network":"default","reservedIpRange":"10.9.0.0/29"}`), http.StatusOK},
		{"a /24 for a basic tier", "", "", network(`{"network":"default","reservedIpRange":"10.9.0.0/24"}`), http.StatusBadRequest},
		{"a /29 off its boundary", "", "", network(`{"network":"default","reservedIpRange":"10.9.0.1/29"}`), http.StatusBadRequest},
		{"a /26 for zonal", "", "", body("ZONAL", 1024, `{"network":"default","reservedIpRange":"10.9.0.64/26"}`, ""), http.StatusOK},
		{"a CIDR for private services access", "", "", network(`{"network":"default","connectMode":"PRIVATE_SERVICE_ACCESS","reservedIpRange":"10.9.0.0/29"}`), http.StatusBadRequest},
		{"a range name for private services access", "", "", network(`{"network":"default","connectMode":2,"reservedIpRange":"psa-range"}`), http.StatusOK},
		{"NFSv4.1 on a basic tier", "", "", basic(`,"protocol":"NFS_V4_1"`), http.StatusBadRequest},
		{"NFSv4.1 on zonal", "", "", body("ZONAL", 1024, defaultNet, `,"protocol":2`), http.StatusOK},
		{"a KMS key on a basic tier", "", "", basic(`,"kmsKeyName":"projects/p/locations/us-central1/keyRings/r/cryptoKeys/k"`), http.StatusBadRequest},
		{"a KMS key on zonal", "", "", body("ZONAL", 1024, defaultNet, `,"kmsKeyName":"projects/p/locations/us-central1/keyRings/r/cryptoKeys/k"`), http.StatusOK},
		{"a description of 2048", "", "", basic(`,"description":"` + strings.Repeat("d", 2048) + `"`), http.StatusOK},
		{"a description of 2049", "", "", basic(`,"description":"` + strings.Repeat("d", 2049) + `"`), http.StatusBadRequest},
		{"a bad label", "", "", basic(`,"labels":{"Owner":"x"}`), http.StatusBadRequest},
		{"performance config", "", "", body("ZONAL", 1024, defaultNet, `,"performanceConfig":{"fixedIops":{"maxIops":"2000"}}`), http.StatusBadRequest},
		{"deletion protection", "", "", basic(`,"deletionProtectionEnabled":true`), http.StatusBadRequest},
		{"deletion protection off", "", "", basic(`,"deletionProtectionEnabled":false`), http.StatusOK},
		{"tags", "", "", basic(`,"tags":{"123/env":"prod"}`), http.StatusBadRequest},
		{"replication", "", "", basic(`,"replication":{"role":"ACTIVE"}`), http.StatusBadRequest},
		{"private service connect config", "", "", network(`{"network":"default","pscConfig":{"endpointProject":"p"}}`), http.StatusBadRequest},
		{"an unknown field", "", "", basic(`,"size":1`), http.StatusBadRequest},
		{"an unknown nested field", "", "", share("vol1", 1024, `,"size":1`), http.StatusBadRequest},
		{"output-only fields are ignored", "", "", basic(`,"state":"READY","createTime":"2026-01-01T00:00:00Z","statusMessage":"x","etag":"e","satisfiesPzi":true,"minCapacityGb":"1024","suspensionReasons":["KMS_KEY_ISSUE"]`), http.StatusOK},
		{"an output-only state that is no state", "", "", basic(`,"state":"BOGUS"`), http.StatusBadRequest},
		{"output-only addresses are ignored", "", "", network(`{"network":"default","ipAddresses":["10.0.0.2"]}`), http.StatusOK},
	} {
		location := zone
		if tc.location != "" {
			location = tc.location
		}
		id := "a"
		switch tc.id {
		case "":
		case "-":
			id = ""
		default:
			id = tc.id
		}
		path := "/v1/projects/p/locations/" + location + "/instances?instanceId=" + id
		if code, out := do(t, filestore.New(), http.MethodPost, path, tc.body); code != tc.want {
			t.Errorf("%s: create = %d %v, want %d", tc.name, code, out, tc.want)
		}
	}
}

func TestCreateFillsTheDefaultsFilestoreReadsBack(t *testing.T) {
	s := filestore.New()
	_, op := create(t, s, "a",
		`{"tier":"BASIC_HDD","fileShares":[{"name":"vol1","capacityGb":"1024","nfsExportOptions":[{"ipRanges":["10.0.0.0/16"]}]}],"networks":[{"network":"default"}],"labels":{"owner":"me"}}`)
	resp := op["response"].(map[string]any)
	share := resp["fileShares"].([]any)[0].(map[string]any)
	export := share["nfsExportOptions"].([]any)[0].(map[string]any)
	network := resp["networks"].([]any)[0].(map[string]any)
	if resp["protocol"] != "NFS_V3" || resp["tier"] != "BASIC_HDD" || resp["state"] != "READY" || share["capacityGb"] != "1024" ||
		export["accessMode"] != "READ_WRITE" || export["squashMode"] != "NO_ROOT_SQUASH" || export["anonUid"] != nil ||
		network["connectMode"] != "DIRECT_PEERING" || network["modes"].([]any)[0] != "MODE_IPV4" ||
		network["reservedIpRange"] != "10.0.0.0/29" || network["ipAddresses"].([]any)[0] != "10.0.0.2" {
		t.Errorf("created = %v", resp)
	}
}

func TestErrorsCarryTheirStatus(t *testing.T) {
	s := filestore.New()
	create(t, s, "a", basic(""))
	code, out := create(t, s, "a", basic(""))
	if e := errorOf(out); code != http.StatusConflict || e["status"] != "ALREADY_EXISTS" || e["code"] != 409.0 {
		t.Errorf("duplicate create = %d %v", code, out)
	}
	code, out = do(t, s, http.MethodGet, instances+"/missing", "")
	if e := errorOf(out); code != http.StatusNotFound || e["status"] != "NOT_FOUND" {
		t.Errorf("get missing = %d %v", code, out)
	}
	if code, _ := do(t, s, http.MethodGet, instances+"?bogus=1", ""); code != http.StatusBadRequest {
		t.Errorf("list with an unknown parameter = %d, want 400", code)
	}
	if code, _ := do(t, s, http.MethodPost, "/v1/projects/p/locations/-/instances?instanceId=b", basic("")); code != http.StatusBadRequest {
		t.Errorf("create in every location = %d, want 400", code)
	}
	for _, call := range [][2]string{
		{http.MethodPatch, instances + "/a?updateMask=description"},
		{http.MethodPost, instances + "/a:restore"},
		{http.MethodPost, instances + "/a:revert"},
		{http.MethodGet, instances + "/a/snapshots"},
		{http.MethodGet, "/v1/projects/p/locations/us-central1/backups"},
		{http.MethodGet, instances + "/a:get"},
	} {
		if code, _ := do(t, s, call[0], call[1], `{}`); code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", call[0], call[1], code)
		}
	}
	if code, out := do(t, s, http.MethodDelete, instances+"/a?force=maybe", ""); code != http.StatusBadRequest {
		t.Errorf("delete with force=maybe = %d %v, want 400", code, out)
	}
	if code, out := do(t, s, http.MethodDelete, instances+"/a?force=true", ""); code != http.StatusOK || out["done"] != true {
		t.Errorf("delete with force = %d %v", code, out)
	}
}

func TestEnumsAreNumbersWhenAskedFor(t *testing.T) {
	s := filestore.New()
	create(t, s, "a", basic(""))
	_, out := do(t, s, http.MethodGet, instances+"/a", "")
	if out["state"] != "READY" || out["tier"] != "BASIC_HDD" {
		t.Errorf("state %v and tier %v, want READY and BASIC_HDD", out["state"], out["tier"])
	}
	_, out = do(t, s, http.MethodGet, instances+"/a?%24alt=json%3Benum-encoding%3Dint", "")
	network := out["networks"].([]any)[0].(map[string]any)
	if out["state"] != 2.0 || out["tier"] != 3.0 || out["protocol"] != 1.0 || network["connectMode"] != 1.0 || network["modes"].([]any)[0] != 1.0 {
		t.Errorf("with enum-encoding=int = %v", out)
	}
	if _, err := s.PutInstance("p", zone, "e", filestore.Instance{
		Tier: "BASIC_HDD", State: filestore.StateError, FileShares: []filestore.FileShareConfig{{Name: "v", CapacityGb: 1024}},
		Networks: []filestore.NetworkConfig{{Network: "default"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, out := do(t, s, http.MethodGet, instances+"/e?%24alt=json%3Benum-encoding%3Dint", ""); out["state"] != 6.0 {
		t.Errorf("ERROR with enum-encoding=int = %v, want 6", out["state"])
	}
}

func TestOperationsCarryTheResultOrTheError(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.delete", Fault: fault.FailOperation(http.StatusInternalServerError)})
	s := filestore.New(filestore.WithFaults(faults))
	_, op := create(t, s, "a", basic(`,"labels":{"owner":"me"}`))
	resp := op["response"].(map[string]any)
	meta := op["metadata"].(map[string]any)
	if op["done"] != true || resp["@type"] != "type.googleapis.com/google.cloud.filestore.v1.Instance" || resp["state"] != "READY" ||
		meta["@type"] != "type.googleapis.com/google.cloud.common.OperationMetadata" || meta["verb"] != "create" ||
		meta["target"] != "projects/p/locations/us-central1-a/instances/a" || meta["endTime"] == nil {
		t.Fatalf("create operation = %v", op)
	}
	_, op = do(t, s, http.MethodDelete, instances+"/a", "")
	if e := errorOf(op); op["done"] != true || e["code"] != 13.0 {
		t.Fatalf("failed delete operation = %v, want code 13", op)
	}
	if got, ok := s.LookupInstance("p", zone, "a"); !ok || got.State != filestore.StateReady {
		t.Errorf("after a failed delete = %+v, %v; want READY", got, ok)
	}
}

func TestAFailedCreateLeavesAnInstanceInError(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.create", Nth: 1, Fault: fault.FailOperation(http.StatusInternalServerError).WithMessage("an internal error has occurred")})
	s := filestore.New(filestore.WithFaults(faults))
	code, op := create(t, s, "a", basic(""))
	if e := errorOf(op); code != http.StatusOK || op["done"] != true || e["code"] != 13.0 || op["response"] != nil {
		t.Fatalf("create = %d %v, want an operation that ends in INTERNAL", code, op)
	}
	got, ok := s.LookupInstance("p", zone, "a")
	if !ok || got.State != filestore.StateError || got.StatusMessage != "an internal error has occurred" || len(got.Networks[0].IPAddresses) != 0 {
		t.Fatalf("instance = %+v, %v; want it in ERROR", got, ok)
	}
	if code, _ := create(t, s, "a", basic("")); code != http.StatusConflict {
		t.Errorf("create again = %d, want 409", code)
	}
	if _, op := do(t, s, http.MethodDelete, instances+"/a", ""); op["done"] != true || op["error"] != nil {
		t.Errorf("delete = %v", op)
	}
	if code, _ := create(t, s, "a", basic("")); code != http.StatusOK {
		t.Errorf("create after the delete = %d", code)
	}
}

func TestSettleAfterHoldsChangesForReads(t *testing.T) {
	s := filestore.New(filestore.WithSettleAfter(2))
	_, op := create(t, s, "a", basic(""))
	opPath := "/v1/" + op["name"].(string)
	if op["done"] == true {
		t.Fatalf("create = %v, want in progress", op)
	}
	for range 2 {
		_, inst := do(t, s, http.MethodGet, instances+"/a", "")
		if network := inst["networks"].([]any)[0].(map[string]any); inst["state"] != "CREATING" || network["ipAddresses"] != nil || network["reservedIpRange"] == nil {
			t.Fatalf("instance = %v, want CREATING with its range and no address", inst)
		}
	}
	if _, op := do(t, s, http.MethodGet, opPath, ""); op["done"] != true {
		t.Fatalf("operation after 3 reads = %v, want done", op)
	}
	do(t, s, http.MethodDelete, instances+"/a", "")
	if _, inst := do(t, s, http.MethodGet, instances+"/a", ""); inst["state"] != "DELETING" {
		t.Fatalf("instance = %v, want DELETING", inst)
	}
	s.Settle()
	if code, _ := do(t, s, http.MethodGet, instances+"/a", ""); code != http.StatusNotFound {
		t.Errorf("get after Settle = %d, want 404", code)
	}
}

func TestSettleHoldsAFailureToo(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.create", Fault: fault.FailOperation(http.StatusServiceUnavailable)})
	s := filestore.New(filestore.WithFaults(faults), filestore.WithSettleAfter(-1))
	_, op := create(t, s, "a", basic(""))
	if got, _ := s.LookupInstance("p", zone, "a"); op["done"] == true || got.State != filestore.StateCreating {
		t.Fatalf("create = %v, instance %+v; want it CREATING", op, got)
	}
	s.Settle()
	if got, _ := s.LookupInstance("p", zone, "a"); got.State != filestore.StateError {
		t.Errorf("after Settle = %+v, want ERROR", got)
	}
	if _, op := do(t, s, http.MethodGet, "/v1/"+op["name"].(string), ""); errorOf(op)["code"] != 14.0 {
		t.Errorf("operation = %v, want UNAVAILABLE", op)
	}
}

func TestADeleteFinishesTheCreateInProgress(t *testing.T) {
	s := filestore.New(filestore.WithSettleAfter(-1))
	_, op := create(t, s, "a", basic(""))
	if code, del := do(t, s, http.MethodDelete, instances+"/a", ""); code != http.StatusOK || del["done"] == true {
		t.Fatalf("delete = %d %v", code, del)
	}
	if _, got := do(t, s, http.MethodGet, "/v1/"+op["name"].(string), ""); got["done"] != true || got["response"].(map[string]any)["state"] != "READY" {
		t.Errorf("create's operation = %v, want done", got)
	}
}

func TestListAcrossLocationsAndPages(t *testing.T) {
	s := filestore.New()
	for _, id := range []string{"a", "b", "c"} {
		create(t, s, id, basic(""))
	}
	if code, out := do(t, s, http.MethodPost, "/v1/projects/p/locations/us-east1-b/instances?instanceId=d", basic("")); code != http.StatusOK {
		t.Fatalf("create in us-east1-b = %d %v", code, out)
	}
	do(t, s, http.MethodPost, "/v1/projects/q/locations/us-east1-b/instances?instanceId=e", basic(""))
	names := func(path string) []string {
		var got []string
		token := ""
		for {
			_, page := do(t, s, http.MethodGet, path+"&pageToken="+token, "")
			for _, item := range page["instances"].([]any) {
				name := item.(map[string]any)["name"].(string)
				got = append(got, name[strings.LastIndex(name, "/")+1:])
			}
			if token, _ = page["nextPageToken"].(string); token == "" {
				return got
			}
		}
	}
	if got := strings.Join(names("/v1/projects/p/locations/-/instances?pageSize=1"), ","); got != "a,b,c,d" {
		t.Errorf("every location = %s, want a,b,c,d", got)
	}
	if got := strings.Join(names(instances+"?pageSize=2&orderBy=name+desc"), ","); got != "c,b,a" {
		t.Errorf("one zone, descending = %s, want c,b,a", got)
	}
	if code, _ := do(t, s, http.MethodGet, instances+"?filter=labels.a%3Db", ""); code != http.StatusBadRequest {
		t.Errorf("list with a filter = %d, want 400", code)
	}
	if code, _ := do(t, s, http.MethodGet, instances+"?orderBy=createTime", ""); code != http.StatusBadRequest {
		t.Errorf("list ordered by createTime = %d, want 400", code)
	}
	if code, _ := do(t, s, http.MethodGet, instances+"?pageToken=%21", ""); code != http.StatusBadRequest {
		t.Errorf("list with a bad page token = %d, want 400", code)
	}
}

func TestListCountsReadsOnlyOfWhatItReturns(t *testing.T) {
	s := filestore.New(filestore.WithSettleAfter(1))
	create(t, s, "a", basic(""))
	create(t, s, "b", basic(""))
	do(t, s, http.MethodGet, instances+"?pageSize=1", "")
	for id, want := range map[string]string{"a": "READY", "b": "CREATING"} {
		if _, got := do(t, s, http.MethodGet, instances+"/"+id, ""); got["state"] != want {
			t.Errorf("%s after the list = %v, want %s", id, got["state"], want)
		}
	}
}

func TestListDropsAnInstanceItsReadFinishesDeleting(t *testing.T) {
	s := filestore.New(filestore.WithSettleAfter(1))
	create(t, s, "a", basic(""))
	s.Settle()
	do(t, s, http.MethodDelete, instances+"/a", "")
	if _, got := do(t, s, http.MethodGet, instances, ""); got["instances"] == nil {
		t.Fatalf("first list = %v, want the instance DELETING", got)
	}
	if _, got := do(t, s, http.MethodGet, instances, ""); got["instances"] != nil {
		t.Errorf("second list = %v, want none", got)
	}
}

func TestOperationsListDeleteAndCancel(t *testing.T) {
	s := filestore.New(filestore.WithSettleAfter(-1))
	_, op := create(t, s, "a", basic(""))
	create(t, s, "b", basic(""))
	name := op["name"].(string)
	if code, _ := do(t, s, http.MethodPost, "/v1/"+name+":cancel", ""); code != http.StatusOK {
		t.Fatalf("cancel = %d", code)
	}
	_, list := do(t, s, http.MethodGet, "/v1/projects/p/locations/-/operations?pageSize=1", "")
	if ops := list["operations"].([]any); len(ops) != 1 || list["nextPageToken"] == nil {
		t.Fatalf("first page = %v", list)
	}
	_, got := do(t, s, http.MethodGet, "/v1/"+name, "")
	if meta := got["metadata"].(map[string]any); meta["cancelRequested"] != true || got["done"] == true {
		t.Errorf("canceled operation = %v, want cancelRequested and still running", got)
	}
	if code, _ := do(t, s, http.MethodDelete, "/v1/"+name, ""); code != http.StatusOK {
		t.Fatalf("delete operation = %d", code)
	}
	if code, _ := do(t, s, http.MethodGet, "/v1/"+name, ""); code != http.StatusNotFound {
		t.Errorf("get deleted operation = %d, want 404", code)
	}
	s.Settle()
	if inst, _ := s.LookupInstance("p", zone, "a"); inst.State != filestore.StateReady {
		t.Errorf("instance after its operation was deleted and Settle = %+v, want READY", inst)
	}
	for q, want := range map[string]int{
		"-/operations?returnPartialSuccess=true":         http.StatusNotImplemented,
		"-/operations?return_partial_success=false":      http.StatusOK,
		"-/operations?returnPartialSuccess=yes":          http.StatusBadRequest,
		zone + "/operations?filter=done%3Dtrue":          http.StatusBadRequest,
		zone + "/operations/operation-1:cancel":          http.StatusNotFound,
		zone + "/operations/operation-1?pageSize=1":      http.StatusBadRequest,
		zone + "/operations?pageSize=1&pageToken=%7E%7E": http.StatusBadRequest,
	} {
		if code, out := do(t, s, http.MethodGet, "/v1/projects/p/locations/"+q, ""); code != want {
			t.Errorf("GET %s = %d %v, want %d", q, code, out, want)
		}
	}
}

func TestFailOperationOnAReadRejectsIt(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.get", Fault: fault.FailOperation(http.StatusInternalServerError)})
	s := filestore.New(filestore.WithFaults(faults))
	create(t, s, "a", basic(""))
	if code, _ := do(t, s, http.MethodGet, instances+"/a", ""); code != http.StatusInternalServerError {
		t.Errorf("get = %d, want 500", code)
	}
}

func TestAFaultRuleCanTargetTheCreateOfOneInstance(t *testing.T) {
	faults := fault.New().Add(fault.Rule{
		Method: "file.projects.locations.instances.create", Resource: "projects/p/locations/us-central1-a/instances/target", Fault: fault.Unavailable(),
	})
	s := filestore.New(filestore.WithFaults(faults))
	if code, _ := create(t, s, "other", basic("")); code != http.StatusOK {
		t.Errorf("create of another instance = %d", code)
	}
	if code, out := create(t, s, "target", basic("")); code != http.StatusServiceUnavailable || errorOf(out)["status"] != "UNAVAILABLE" {
		t.Errorf("create of the targeted instance = %d %v, want 503", code, out)
	}
	if _, ok := s.LookupInstance("p", zone, "target"); ok {
		t.Error("a rejected create left an instance")
	}
}

func TestPutInstanceSetsUpState(t *testing.T) {
	s := filestore.New()
	in := filestore.Instance{
		Tier: "BASIC_HDD", FileShares: []filestore.FileShareConfig{{Name: "vol1", CapacityGb: 1024}},
		Networks: []filestore.NetworkConfig{{Network: "default"}}, Labels: map[string]string{"run": "old"},
	}
	put, err := s.PutInstance("p", zone, "left", in)
	if err != nil {
		t.Fatal(err)
	}
	if put.Name != "projects/p/locations/us-central1-a/instances/left" || put.State != filestore.StateReady || put.Protocol != "NFS_V3" ||
		put.Networks[0].ReservedIPRange != "10.0.0.0/29" || put.Networks[0].IPAddresses[0] != "10.0.0.2" || put.CreateTime.IsZero() {
		t.Errorf("PutInstance = %+v", put)
	}
	in.State, in.StatusMessage = filestore.StateError, "could not make it"
	if got, err := s.PutInstance("p", zone, "broken", in); err != nil || got.Networks[0].ReservedIPRange != "10.0.0.8/29" {
		t.Errorf("PutInstance in ERROR = %+v, %v", got, err)
	}
	in.State = filestore.StateCreating
	if got, err := s.PutInstance("p", zone, "making", in); err != nil || len(got.Networks[0].IPAddresses) != 0 {
		t.Errorf("PutInstance CREATING = %+v, %v; want no address yet", got, err)
	}
	in.State = ""
	in.Networks = []filestore.NetworkConfig{{Network: "default", ReservedIPRange: "10.0.0.8/29"}}
	if _, err := s.PutInstance("p", zone, "clash", in); err == nil {
		t.Error("PutInstance took a block another instance holds")
	}
	for name, bad := range map[string]func(*filestore.Instance){
		"capacity": func(in *filestore.Instance) {
			in.FileShares = []filestore.FileShareConfig{{Name: "vol1", CapacityGb: 1}}
		},
		"state": func(in *filestore.Instance) { in.State = "BROKEN" },
		"tier":  func(in *filestore.Instance) { in.Tier = "basic_hdd" },
		"connect": func(in *filestore.Instance) {
			in.Networks = []filestore.NetworkConfig{{Network: "default", ConnectMode: "peering"}}
		},
		"access": func(in *filestore.Instance) {
			in.FileShares[0].NfsExportOptions = []filestore.NfsExportOptions{{IPRanges: []string{"10.0.0.0/8"}, AccessMode: "rw"}}
		},
		"range size": func(in *filestore.Instance) {
			in.Networks = []filestore.NetworkConfig{{Network: "default", ReservedIPRange: "10.5.0.0/24"}}
		},
		"region": func(in *filestore.Instance) { in.Tier = "REGIONAL" },
		"unspecified": func(in *filestore.Instance) {
			in.State = "STATE_UNSPECIFIED"
		},
	} {
		in := filestore.Instance{
			Tier: "BASIC_HDD", FileShares: []filestore.FileShareConfig{{Name: "vol1", CapacityGb: 1024}},
			Networks: []filestore.NetworkConfig{{Network: "default"}},
		}
		bad(&in)
		if _, err := s.PutInstance("p", zone, "bad", in); err == nil {
			t.Errorf("PutInstance took a bad %s", name)
		}
	}
	if _, list := do(t, s, http.MethodGet, "/v1/projects/p/locations/-/instances", ""); len(list["instances"].([]any)) != 3 {
		t.Errorf("list = %v", list)
	}
}

func TestBlocksOfAddressesDoNotOverlapOnANetwork(t *testing.T) {
	s := filestore.New()
	blockOf := func(id string) (string, string) {
		got, _ := s.LookupInstance("p", zone, id)
		return got.Networks[0].ReservedIPRange, strings.Join(got.Networks[0].IPAddresses, ",")
	}
	create(t, s, "a", basic(""))
	create(t, s, "b", basic(""))
	create(t, s, "z", body("ZONAL", 1024, defaultNet, ""))
	create(t, s, "other", body("BASIC_HDD", 1024, `{"network":"other"}`, ""))
	create(t, s, "shared", body("BASIC_HDD", 1024, `{"network":"projects/p/global/networks/default"}`, ""))
	for id, want := range map[string][2]string{
		"a":      {"10.0.0.0/29", "10.0.0.2"},
		"b":      {"10.0.0.8/29", "10.0.0.10"},
		"z":      {"10.0.0.64/26", "10.0.0.66"},
		"other":  {"10.0.0.0/29", "10.0.0.2"},
		"shared": {"10.0.0.16/29", "10.0.0.18"},
	} {
		if block, ip := blockOf(id); block != want[0] || ip != want[1] {
			t.Errorf("%s holds %s at %s, want %s at %s", id, block, ip, want[0], want[1])
		}
	}
	code, op := create(t, s, "clash", body("BASIC_HDD", 1024, `{"network":"default","reservedIpRange":"10.0.0.8/29"}`, ""))
	if e := errorOf(op); code != http.StatusOK || e["code"] != 9.0 || !strings.Contains(e["message"].(string), "overlaps") {
		t.Errorf("create on a block another holds = %d %v, want an operation that ends in FAILED_PRECONDITION", code, op)
	}
	if _, ok := s.LookupInstance("p", zone, "clash"); ok {
		t.Error("a create its network ruled out left an instance")
	}
	do(t, s, http.MethodDelete, instances+"/b", "")
	create(t, s, "c", basic(""))
	if block, _ := blockOf("c"); block != "10.0.0.8/29" {
		t.Errorf("c took %s, want the block b freed", block)
	}
}

// computeWith serves a compute server holding the network vpc with a subnetwork on 10.0.0.0/20
// and the private services access range psa on 10.100.0.0/20.
func computeWith(t *testing.T) *compute.Server {
	t.Helper()
	c := compute.New()
	const vpc = `"https://www.googleapis.com/compute/v1/projects/p/global/networks/vpc"`
	for _, call := range [][2]string{
		{"/compute/v1/projects/p/global/networks", `{"name":"vpc","autoCreateSubnetworks":false}`},
		{"/compute/v1/projects/p/regions/us-central1/subnetworks", `{"name":"sub","network":` + vpc + `,"ipCidrRange":"10.0.0.0/20"}`},
		{"/compute/v1/projects/p/global/addresses", `{"name":"psa","purpose":"VPC_PEERING","addressType":"INTERNAL","address":"10.100.0.0","prefixLength":20,"network":` + vpc + `}`},
	} {
		if code, out := do(t, c, http.MethodPost, call[0], call[1]); code != http.StatusOK {
			t.Fatalf("POST %s = %d %v", call[0], code, out)
		}
	}
	return c
}

func TestWithComputeChecksAndPeersTheNetwork(t *testing.T) {
	c := computeWith(t)
	s := filestore.New(filestore.WithCompute(c))
	code, op := create(t, s, "lost", body("BASIC_HDD", 1024, `{"network":"missing"}`, ""))
	if e := errorOf(op); code != http.StatusOK || e["code"] != 9.0 {
		t.Errorf("create on a missing network = %d %v, want an operation that ends in FAILED_PRECONDITION", code, op)
	}
	if _, ok := s.LookupInstance("p", zone, "lost"); ok {
		t.Error("a create on a missing network left an instance")
	}
	_, op = create(t, s, "a", body("BASIC_HDD", 1024, `{"network":"vpc"}`, ""))
	if network := op["response"].(map[string]any)["networks"].([]any)[0].(map[string]any); network["reservedIpRange"] != "10.0.16.0/29" {
		t.Errorf("block = %v, want the first one past the subnetwork", network["reservedIpRange"])
	}
	_, op = create(t, s, "b", body("BASIC_HDD", 1024, `{"network":"vpc","reservedIpRange":"10.0.4.0/29"}`, ""))
	if errorOf(op)["code"] != 9.0 {
		t.Errorf("create on a block in the subnetwork = %v, want FAILED_PRECONDITION", op)
	}
	create(t, s, "c", body("BASIC_HDD", 1024, `{"network":"vpc"}`, ""))
	peerings := func() []compute.NetworkPeering {
		n, _ := c.LookupNetwork("p", "vpc")
		return n.Peerings
	}
	if p := peerings(); len(p) != 1 || !strings.HasPrefix(p[0].Name, "filestore-peer-") || p[0].State != "ACTIVE" {
		t.Fatalf("peerings = %+v, want one filestore-peer-", p)
	}
	if code, _ := do(t, c, http.MethodDelete, "/compute/v1/projects/p/global/networks/vpc", ""); code == http.StatusOK {
		t.Error("compute deleted a network Filestore peers")
	}
	do(t, s, http.MethodDelete, instances+"/a", "")
	if len(peerings()) != 1 {
		t.Error("the peering went with one of two instances")
	}
	do(t, s, http.MethodDelete, instances+"/c", "")
	if p := peerings(); len(p) != 0 {
		t.Errorf("peerings after the last instance = %+v, want none", p)
	}
}

func TestANetworkComputeDoesNotHoldEndsTheCreate(t *testing.T) {
	c := computeWith(t)
	s := filestore.New(filestore.WithCompute(c))
	for _, network := range []string{"missing", "projects/p/global/networks/missing", "projects/other/global/networks/vpc"} {
		code, op := create(t, s, "lost", body("BASIC_HDD", 1024, `{"network":"`+network+`"}`, ""))
		e := errorOf(op)
		msg, _ := e["message"].(string)
		if code != http.StatusOK || op["done"] != true || e["code"] != 9.0 || !strings.HasPrefix(msg, "Network projects/") || strings.Contains(msg, "The resource") {
			t.Errorf("create on %s = %d %v, want an operation that ends in Filestore's FAILED_PRECONDITION", network, code, op)
		}
		if _, ok := s.LookupInstance("p", zone, "lost"); ok {
			t.Errorf("a create on %s left an instance", network)
		}
	}
	if n, _ := c.LookupNetwork("p", "vpc"); len(n.Peerings) != 0 {
		t.Errorf("peerings = %+v, want none", n.Peerings)
	}
	code, out := create(t, s, "bad", body("BASIC_HDD", 1024, `{"network":"projects/p'x/global/networks/vpc"}`, ""))
	if e := errorOf(out); code != http.StatusBadRequest || e["status"] != "INVALID_ARGUMENT" || !strings.Contains(e["message"].(string), "Invalid network") {
		t.Errorf("create on a malformed network = %d %v, want 400 INVALID_ARGUMENT", code, out)
	}
}

func TestSpellingsOfANetworkShareItsPeering(t *testing.T) {
	c := computeWith(t)
	s := filestore.New(filestore.WithCompute(c))
	create(t, s, "a", body("BASIC_HDD", 1024, `{"network":"vpc"}`, ""))
	create(t, s, "b", body("BASIC_HDD", 1024, `{"network":"projects/p/global/networks/vpc"}`, ""))
	if n, _ := c.LookupNetwork("p", "vpc"); len(n.Peerings) != 1 {
		t.Fatalf("peerings = %+v, want one for both instances", n.Peerings)
	}
	do(t, s, http.MethodDelete, instances+"/a", "")
	if n, _ := c.LookupNetwork("p", "vpc"); len(n.Peerings) != 1 {
		t.Errorf("peerings after one delete = %+v, want the other instance's", n.Peerings)
	}
	do(t, s, http.MethodDelete, instances+"/b", "")
	if n, _ := c.LookupNetwork("p", "vpc"); len(n.Peerings) != 0 {
		t.Errorf("peerings after both deletes = %+v, want none", n.Peerings)
	}
}

func TestWithServiceNetworkingRequiresAConnection(t *testing.T) {
	c := computeWith(t)
	sn := servicenetworking.New(servicenetworking.WithCompute(c))
	s := filestore.New(filestore.WithCompute(c), filestore.WithServiceNetworking(sn))
	psa := func(rangeName string) string {
		nc := `{"network":"vpc","connectMode":"PRIVATE_SERVICE_ACCESS"`
		if rangeName != "" {
			nc += `,"reservedIpRange":"` + rangeName + `"`
		}
		return body("BASIC_HDD", 1024, nc+"}", "")
	}
	if _, op := create(t, s, "a", psa("")); errorOf(op)["code"] != 9.0 {
		t.Fatalf("create without a connection = %v, want FAILED_PRECONDITION", op)
	}
	if code, out := do(t, sn, http.MethodPost, "/v1/services/servicenetworking.googleapis.com/connections",
		`{"network":"projects/p/global/networks/vpc","reservedPeeringRanges":["psa"]}`); code != http.StatusOK || out["error"] != nil {
		t.Fatalf("connect = %d %v", code, out)
	}
	_, op := create(t, s, "a", psa(""))
	if network := op["response"].(map[string]any)["networks"].([]any)[0].(map[string]any); network["reservedIpRange"] != "10.100.0.0/29" {
		t.Errorf("block = %v, want the first in psa", network["reservedIpRange"])
	}
	_, op = create(t, s, "b", psa("psa"))
	if network := op["response"].(map[string]any)["networks"].([]any)[0].(map[string]any); network["reservedIpRange"] != "10.100.0.8/29" || network["ipAddresses"].([]any)[0] != "10.100.0.10" {
		t.Errorf("network = %v, want the next block in psa", network)
	}
	if _, op := create(t, s, "c", psa("elsewhere")); errorOf(op)["code"] != 9.0 {
		t.Errorf("create naming a range the connection lacks = %v, want FAILED_PRECONDITION", op)
	}
	if n, _ := c.LookupNetwork("p", "vpc"); len(n.Peerings) != 1 || n.Peerings[0].Name != "servicenetworking-googleapis-com" {
		t.Errorf("peerings = %+v, want only the connection's", n.Peerings)
	}
}

func TestWithServiceUsageRefusesADisabledAPI(t *testing.T) {
	u := serviceusage.New(serviceusage.WithProject("p", 123))
	s := filestore.New(filestore.WithServiceUsage(u))
	code, out := create(t, s, "a", basic(""))
	e := errorOf(out)
	details, _ := e["details"].([]any)
	if code != http.StatusForbidden || e["status"] != "PERMISSION_DENIED" || len(details) != 1 ||
		details[0].(map[string]any)["reason"] != "SERVICE_DISABLED" || !strings.Contains(e["message"].(string), "project 123") {
		t.Fatalf("create with the API disabled = %d %v", code, out)
	}
	if code, _ := do(t, s, http.MethodGet, "/v1/projects/unknown/locations/-/instances", ""); code != http.StatusForbidden {
		t.Errorf("list in a project Service Usage does not hold = %d, want 403", code)
	}
	if err := u.EnableService("p", "file.googleapis.com"); err != nil {
		t.Fatal(err)
	}
	if code, out := create(t, s, "a", basic("")); code != http.StatusOK {
		t.Errorf("create with the API enabled = %d %v", code, out)
	}
}

func TestStandardParametersAreAccepted(t *testing.T) {
	s := filestore.New()
	create(t, s, "a", basic(""))
	for _, q := range []string{"oauth_token=t", "access_token=t", "%24.xgafv=2", "callback=f", "upload_protocol=raw", "uploadType=media", "key=k", "quotaUser=u", "prettyPrint=false", "fields=name", "alt=json"} {
		if code, out := do(t, s, http.MethodGet, instances+"/a?"+q, ""); code != http.StatusOK {
			t.Errorf("get with %s = %d %v", q, code, out)
		}
	}
	for _, q := range []string{"alt=proto", "%24alt=json%3Benum-encoding%3Dstring"} {
		if code, _ := do(t, s, http.MethodGet, instances+"/a?"+q, ""); code != http.StatusBadRequest {
			t.Errorf("get with %s = %d, want 400", q, code)
		}
	}
}

func TestSnakeCaseNamesMatchExactly(t *testing.T) {
	s := filestore.New()
	if code, out := do(t, s, http.MethodPost, instances+"?instance_id=a",
		`{"tier":"BASIC_HDD","file_shares":[{"name":"vol1","capacity_gb":"1024","nfs_export_options":[{"ip_ranges":["10.0.0.0/8"]}]}],"networks":[{"network":"default","connect_mode":1}]}`); code != http.StatusOK {
		t.Fatalf("create in snake_case = %d %v", code, out)
	}
	create(t, s, "b", basic(""))
	if _, out := do(t, s, http.MethodGet, instances+"?page_size=1&order_by=name", ""); len(out["instances"].([]any)) != 1 {
		t.Errorf("list with page_size=1 = %v", out)
	}
	for _, q := range []string{"page_size=1&pageSize=2", "page__size=1", "pageSize_=1", "page_Size=1"} {
		if code, _ := do(t, s, http.MethodGet, instances+"?"+q, ""); code != http.StatusBadRequest {
			t.Errorf("list with %s = %d, want 400", q, code)
		}
	}
	for _, b := range []string{
		`{"Tier":"BASIC_HDD"}`,
		`{"tier":"BASIC_HDD","file__shares":[]}`,
		`{"tier":"BASIC_HDD","fileShares":[],"file_shares":[]}`,
		`{"tier":"BASIC_HDD","labels":{"a":"1","a":"2"}}`,
		`{"tier":"BASIC_HDD","tier":"ZONAL"}`,
	} {
		if code, out := create(t, filestore.New(), "c", b); code != http.StatusBadRequest {
			t.Errorf("create %s = %d %v, want 400", b, code, out)
		}
	}
}

func TestIntegersReadAsProtojsonReadsThem(t *testing.T) {
	for value, want := range map[string]int{
		`1024`:       http.StatusOK,
		`"1024"`:     http.StatusOK,
		`1024.0`:     http.StatusOK,
		`1.024e3`:    http.StatusOK,
		`"+1024"`:    http.StatusBadRequest,
		`"01024"`:    http.StatusBadRequest,
		`1024.5`:     http.StatusBadRequest,
		`" 1024"`:    http.StatusBadRequest,
		`9e999`:      http.StatusBadRequest,
		`"0x400"`:    http.StatusBadRequest,
		`true`:       http.StatusBadRequest,
		`[1024]`:     http.StatusBadRequest,
		`{"v":1024}`: http.StatusBadRequest,
	} {
		b := `{"tier":"BASIC_HDD","fileShares":[{"name":"vol1","capacityGb":` + value + `}],"networks":[{"network":"default"}]}`
		if code, out := create(t, filestore.New(), "a", b); code != want {
			t.Errorf("capacityGb %s = %d %v, want %d", value, code, out, want)
		}
	}
}

func TestFaultsCanChooseTheirRPCCode(t *testing.T) {
	for _, tc := range []struct {
		method   string
		f        fault.Fault
		wantCode float64
	}{
		{"create", fault.FailOperation(http.StatusConflict), 6},
		{"create", fault.FailOperation(http.StatusConflict).WithRPCCode(fault.CodeAborted), 10},
		{"create", fault.FailOperation(http.StatusInternalServerError), 13},
		{"create", fault.FailOperation(http.StatusInternalServerError).WithRPCCode(fault.CodeUnknown), 2},
		{"create", fault.Fault{Mode: fault.ModeFailOperation}.WithRPCCode(fault.CodeOK), 14},
		{"create", fault.FailOperation(http.StatusInternalServerError).WithRPCCode(17), 2},
		{"delete", fault.FailOperation(http.StatusConflict).WithRPCCode(fault.CodeAborted), 10},
	} {
		faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances." + tc.method, Fault: tc.f})
		s := filestore.New(filestore.WithFaults(faults))
		_, op := create(t, s, "a", basic(""))
		if tc.method == "delete" {
			_, op = do(t, s, http.MethodDelete, instances+"/a", "")
		}
		if e := errorOf(op); op["done"] != true || e["code"] != tc.wantCode {
			t.Errorf("%s %v: operation = %v, want error code %v", tc.method, tc.f, op, tc.wantCode)
		}
	}
	for _, tc := range []struct {
		f          fault.Fault
		wantStatus int
		wantName   string
	}{
		{fault.Reject(http.StatusConflict, "aborted"), http.StatusConflict, "ALREADY_EXISTS"},
		{fault.Reject(http.StatusConflict, "aborted").WithRPCCode(fault.CodeAborted), http.StatusConflict, "ABORTED"},
		{fault.Reject(http.StatusInternalServerError, "backendError").WithRPCCode(fault.CodeUnknown), http.StatusInternalServerError, "UNKNOWN"},
		{fault.FailAfter(http.StatusInternalServerError).WithRPCCode(fault.CodeDataLoss), http.StatusInternalServerError, "DATA_LOSS"},
		{fault.Fault{Mode: fault.ModeReject}.WithRPCCode(fault.CodeAborted), http.StatusConflict, "ABORTED"},
		{fault.Fault{Mode: fault.ModeReject}.WithRPCCode(fault.CodeOK), http.StatusServiceUnavailable, "UNAVAILABLE"},
		{fault.Reject(http.StatusInternalServerError, "backendError").WithRPCCode(17), http.StatusInternalServerError, "UNKNOWN"},
	} {
		faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.create", Fault: tc.f})
		code, out := create(t, filestore.New(filestore.WithFaults(faults)), "a", basic(""))
		if e := errorOf(out); code != tc.wantStatus || e["status"] != tc.wantName || e["code"] != float64(tc.wantStatus) {
			t.Errorf("%v: create = %d %v, want %d %s", tc.f, code, out, tc.wantStatus, tc.wantName)
		}
	}
}

func TestFaultReasonsAreUpperSnakeCase(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.create", Fault: fault.RateLimited()})
	_, out := create(t, filestore.New(filestore.WithFaults(faults)), "a", basic(""))
	details := errorOf(out)["details"].([]any)
	if r := details[0].(map[string]any); r["reason"] != "RATE_LIMIT_EXCEEDED" || r["domain"] != "file.googleapis.com" {
		t.Errorf("details = %v, want RATE_LIMIT_EXCEEDED from file.googleapis.com", r)
	}
}

func TestDomainScopedProjects(t *testing.T) {
	s := filestore.New()
	const path = "/v1/projects/example.com:proj/locations/us-central1-a/instances"
	if code, out := do(t, s, http.MethodPost, path+"?instanceId=a", basic("")); code != http.StatusOK {
		t.Fatalf("create = %d %v", code, out)
	}
	if code, out := do(t, s, http.MethodGet, path+"/a", ""); code != http.StatusOK {
		t.Errorf("get = %d %v", code, out)
	}
}

func TestOldestOperationIsForgotten(t *testing.T) {
	s := filestore.New()
	_, first := create(t, s, "a", basic(""))
	for i := range 5_000 {
		if code, out := do(t, s, http.MethodDelete, instances+"/a", ""); code != http.StatusOK {
			t.Fatalf("delete %d = %d %v", i, code, out)
		}
		if code, out := create(t, s, "a", basic("")); code != http.StatusOK {
			t.Fatalf("create %d = %d %v", i, code, out)
		}
	}
	if code, _ := do(t, s, http.MethodGet, "/v1/"+first["name"].(string), ""); code != http.StatusNotFound {
		t.Errorf("the oldest operation = %d, want 404 once 10,000 newer ones exist", code)
	}
}

func TestBodiesNestedTooDeeplyAreRejected(t *testing.T) {
	deep := strings.Repeat("[", 101) + strings.Repeat("]", 101)
	code, out := create(t, filestore.New(), "a", basic(`,"labels":{"a":`+deep+`}`))
	if msg, _ := errorOf(out)["message"].(string); code != http.StatusBadRequest || !strings.Contains(msg, "nested too deeply") {
		t.Errorf("create = %d %v, want 400 nested too deeply", code, out)
	}
}
