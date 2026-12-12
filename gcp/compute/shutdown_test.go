package compute_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/parallelworks/squall/gcp/compute"
)

const instances = "/compute/v1/projects/p/zones/us-east1-b/instances"

func withImage(t *testing.T, opts ...compute.Option) *compute.Server {
	t.Helper()
	s := compute.New(opts...)
	if _, err := s.PutImage("debian-cloud", compute.Image{Name: "debian-12-v1", Family: "debian-12"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func instanceBody(name, scheduling string) string {
	return fmt.Sprintf(`{"name":%q,"machineType":"n2-standard-2","networkInterfaces":[{"accessConfigs":[{}]}],`+
		`"disks":[{"boot":true,"autoDelete":true,"initializeParams":{"sourceImage":"projects/debian-cloud/global/images/family/debian-12"}}],`+
		`"scheduling":%s}`, name, scheduling)
}

const graceful = `{"gracefulShutdown":{"enabled":true,"maxDuration":{"seconds":"30"}}}`

func seed(name, status string) compute.Instance {
	return compute.Instance{
		Name: name, MachineType: "n2-standard-2", Status: status,
		Disks: []compute.AttachedDisk{{Boot: true, AutoDelete: true, InitializeParams: &compute.InitializeParams{
			SourceImage: "projects/debian-cloud/global/images/family/debian-12",
		}}},
		NetworkInterfaces: []compute.NetworkInterface{{}},
		Scheduling:        compute.Scheduling{GracefulShutdown: &compute.GracefulShutdown{Enabled: true}},
	}
}

func shutdownDetails(inst map[string]any) map[string]any {
	rs, _ := inst["resourceStatus"].(map[string]any)
	sd, _ := rs["shutdownDetails"].(map[string]any)
	return sd
}

func TestAGracefulStopIsPendingStopAndThenStopping(t *testing.T) {
	s := withImage(t, compute.WithSettleAfter(2))
	if code, body := do(t, s, http.MethodPost, instances, instanceBody("vm", graceful)); code != http.StatusOK {
		t.Fatalf("insert = %d %v", code, body)
	}
	s.Settle()
	if code, op := do(t, s, http.MethodPost, instances+"/vm/stop", ""); code != http.StatusOK || op["status"] != "RUNNING" {
		t.Fatalf("stop = %d %v", code, op)
	}
	_, pending := do(t, s, http.MethodGet, instances+"/vm", "")
	sd := shutdownDetails(pending)
	if pending["status"] != "PENDING_STOP" || sd["stopState"] != "PENDING_STOP" || sd["targetState"] != "STOPPED" ||
		fmt.Sprint(sd["maxDuration"]) != "map[seconds:30]" || sd["requestTimestamp"] == nil {
		t.Fatalf("instance in its graceful shutdown = %v", pending)
	}
	_, stopping := do(t, s, http.MethodGet, instances+"/vm", "")
	if sd := shutdownDetails(stopping); stopping["status"] != "STOPPING" || sd["stopState"] != "STOPPING" || sd["maxDuration"] != nil {
		t.Fatalf("instance once its graceful shutdown ended = %v", stopping)
	}
	_, stopped := do(t, s, http.MethodGet, instances+"/vm", "")
	if stopped["status"] != "TERMINATED" || stopped["resourceStatus"] != nil {
		t.Fatalf("stopped instance = %v", stopped)
	}
}

func TestAGracefulDeleteRefusesARestart(t *testing.T) {
	s := withImage(t, compute.WithSettleAfter(-1))
	do(t, s, http.MethodPost, instances, instanceBody("vm", `{"gracefulShutdown":{"enabled":true}}`))
	s.Settle()
	do(t, s, http.MethodDelete, instances+"/vm", "")
	_, pending := do(t, s, http.MethodGet, instances+"/vm", "")
	if sd := shutdownDetails(pending); pending["status"] != "PENDING_STOP" || sd["targetState"] != "DELETED" || fmt.Sprint(sd["maxDuration"]) != "map[seconds:600]" {
		t.Fatalf("instance being deleted = %v; want PENDING_STOP for the default 10 minutes", pending)
	}
	for _, verb := range []string{"start", "suspend", "resume"} {
		_, op := do(t, s, http.MethodPost, instances+"/vm/"+verb, "")
		if op["status"] != "DONE" || op["httpErrorStatusCode"] != float64(http.StatusBadRequest) || !strings.Contains(fmt.Sprint(op["error"]), "RESOURCE_NOT_READY") {
			t.Errorf("%s during a graceful shutdown = %v, want an operation that fails with RESOURCE_NOT_READY", verb, op)
		}
	}
	if _, got := do(t, s, http.MethodGet, instances+"/vm", ""); got["status"] != "PENDING_STOP" {
		t.Fatalf("instance after refused calls = %v", got["status"])
	}
	s.Settle()
	if code, _ := do(t, s, http.MethodGet, instances+"/vm", ""); code != http.StatusNotFound {
		t.Fatalf("get once deleted = %d", code)
	}
}

func TestNoGracefulShutdownSkipsIt(t *testing.T) {
	s := withImage(t, compute.WithSettleAfter(-1))
	do(t, s, http.MethodPost, instances, instanceBody("vm", graceful))
	s.Settle()
	if code, _ := do(t, s, http.MethodPost, instances+"/vm/stop?noGracefulShutdown=maybe", ""); code != http.StatusBadRequest {
		t.Errorf("stop with noGracefulShutdown=maybe = %d, want 400", code)
	}
	do(t, s, http.MethodPost, instances+"/vm/stop?noGracefulShutdown=true", "")
	if _, got := do(t, s, http.MethodGet, instances+"/vm", ""); got["status"] != "STOPPING" || got["resourceStatus"] != nil {
		t.Fatalf("instance stopped without its graceful shutdown = %v", got)
	}
	s.Settle()
	// A stopped instance has no guest OS to shut down.
	do(t, s, http.MethodDelete, instances+"/vm", "")
	if _, got := do(t, s, http.MethodGet, instances+"/vm", ""); got["status"] != "STOPPING" {
		t.Fatalf("stopped instance being deleted = %v", got["status"])
	}
}

func TestGracefulShutdownMaxDurationIsChecked(t *testing.T) {
	s := withImage(t)
	for _, d := range []string{`{"seconds":"0"}`, `{"nanos":500000000}`, `{"seconds":"21601"}`, `{"seconds":"21600","nanos":1}`} {
		body := instanceBody("vm", `{"gracefulShutdown":{"enabled":true,"maxDuration":`+d+`}}`)
		if code, _ := do(t, s, http.MethodPost, instances, body); code != http.StatusBadRequest {
			t.Errorf("maxDuration %s = %d, want 400", d, code)
		}
	}
	if code, body := do(t, s, http.MethodPost, instances, instanceBody("vm", `{"gracefulShutdown":{"enabled":true,"maxDuration":{"seconds":"21600"}}}`)); code != http.StatusOK {
		t.Fatalf("maxDuration of 6 hours = %d %v", code, body)
	}
}

func TestPutInstanceSeedsShutdownStatuses(t *testing.T) {
	s := withImage(t, compute.WithSettleAfter(1))
	running := seed("running", "")
	running.Scheduling = compute.Scheduling{}
	deleting := seed("deleting", "PENDING_STOP")
	deleting.ResourceStatus = &compute.ResourceStatus{ShutdownDetails: &compute.ShutdownDetails{TargetState: "DELETED"}}
	for _, inst := range []compute.Instance{running, seed("draining", "PENDING_STOP"), deleting, seed("halted", "DEPROVISIONING")} {
		put, err := s.PutInstance("p", "us-east1-b", inst)
		if err != nil || put.Status != inst.Status && inst.Status != "" || put.ID == 0 {
			t.Fatalf("PutInstance(%s) = %+v, %v", inst.Name, put, err)
		}
	}
	for range 3 {
		_, list := do(t, s, http.MethodGet, instances, "")
		if got := statuses(list["items"]); got != "[deleting:PENDING_STOP draining:PENDING_STOP halted:DEPROVISIONING running:RUNNING]" {
			t.Fatalf("listed = %s; want the seeded statuses until Settle", got)
		}
	}
	for filter, want := range map[string]string{
		"status = PENDING_STOP":                        "[deleting:PENDING_STOP draining:PENDING_STOP]",
		"status = DEPROVISIONING":                      "[halted:DEPROVISIONING]",
		"status != RUNNING AND status != PENDING_STOP": "[halted:DEPROVISIONING]",
	} {
		q := "?filter=" + strings.ReplaceAll(filter, " ", "%20")
		if _, list := do(t, s, http.MethodGet, instances+q, ""); statuses(list["items"]) != want {
			t.Errorf("list with %q = %s, want %s", filter, statuses(list["items"]), want)
		}
		_, agg := do(t, s, http.MethodGet, "/compute/v1/projects/p/aggregated/instances"+q, "")
		scope, _ := agg["items"].(map[string]any)["zones/us-east1-b"].(map[string]any)
		if statuses(scope["instances"]) != want {
			t.Errorf("aggregatedList with %q = %v, want %s", filter, agg, want)
		}
	}
	if _, got := do(t, s, http.MethodGet, instances+"/deleting", ""); shutdownDetails(got)["targetState"] != "DELETED" {
		t.Errorf("seeded delete = %v", got)
	}
	if _, got := do(t, s, http.MethodGet, instances+"/halted", ""); got["resourceStatus"] != nil {
		t.Errorf("DEPROVISIONING instance = %v, want no shutdownDetails", got)
	}

	s.Settle()
	_, list := do(t, s, http.MethodGet, instances, "")
	if got := statuses(list["items"]); got != "[draining:TERMINATED halted:TERMINATED running:RUNNING]" {
		t.Fatalf("listed once settled = %s", got)
	}
	if _, ok := s.LookupDisk("p", "us-east1-b", "deleting"); ok {
		t.Error("the seeded delete left its auto-delete boot disk")
	}
}

func TestPutInstanceRejectsWhatItCannotSeed(t *testing.T) {
	s := withImage(t)
	if _, err := s.PutInstance("p", "us-east1-b", seed("vm", "")); err != nil {
		t.Fatal(err)
	}
	notGraceful := seed("abrupt", "PENDING_STOP")
	notGraceful.Scheduling = compute.Scheduling{}
	deletedTarget := seed("deleted", "DEPROVISIONING")
	deletedTarget.ResourceStatus = &compute.ResourceStatus{ShutdownDetails: &compute.ShutdownDetails{TargetState: "DELETED"}}
	unknownTarget := seed("suspended", "PENDING_STOP")
	unknownTarget.ResourceStatus = &compute.ResourceStatus{ShutdownDetails: &compute.ShutdownDetails{TargetState: "SUSPENDED"}}
	imageless := seed("imageless", "")
	imageless.Disks[0].InitializeParams.SourceImage = "projects/p/global/images/missing"
	for name, c := range map[string]struct {
		zone string
		inst compute.Instance
	}{
		"a name already taken":                     {"us-east1-b", seed("vm", "")},
		"a status no seed has":                     {"us-east1-b", seed("stopping", "STOPPING")},
		"PENDING_STOP without graceful shutdown":   {"us-east1-b", notGraceful},
		"a DEPROVISIONING instance being deleted":  {"us-east1-b", deletedTarget},
		"a target state shutdowns do not have":     {"us-east1-b", unknownTarget},
		"an unknown zone":                          {"mars-1a", seed("elsewhere", "")},
		"a boot disk from an image that is absent": {"us-east1-b", imageless},
	} {
		if _, err := s.PutInstance("p", c.zone, c.inst); err == nil {
			t.Errorf("PutInstance took %s", name)
		}
	}
	if got := s.Instances(); len(got) != 1 {
		t.Fatalf("instances = %+v", got)
	}
}

func TestChangesToSeededInstancesWaitForThem(t *testing.T) {
	s := withImage(t, compute.WithSettleAfter(-1))
	for _, inst := range []compute.Instance{seed("draining", "PENDING_STOP"), seed("halted", "DEPROVISIONING"), seed("gone", "DEPROVISIONING")} {
		if _, err := s.PutInstance("p", "us-east1-b", inst); err != nil {
			t.Fatal(err)
		}
	}
	// A stop waits for the stop in progress, which leaves nothing to do.
	if _, op := do(t, s, http.MethodPost, instances+"/draining/stop?noGracefulShutdown=true", ""); op["status"] != "DONE" || op["error"] != nil {
		t.Errorf("stop during a seeded graceful stop = %v", op)
	}
	if _, got := do(t, s, http.MethodGet, instances+"/draining", ""); got["status"] != "TERMINATED" {
		t.Errorf("instance stopped twice = %v", got["status"])
	}
	do(t, s, http.MethodPost, instances+"/halted/start", "")
	if _, got := do(t, s, http.MethodGet, instances+"/halted", ""); got["status"] != "STAGING" {
		t.Errorf("DEPROVISIONING instance started = %v, want STAGING once it halted", got["status"])
	}
	do(t, s, http.MethodDelete, instances+"/gone", "")
	if _, got := do(t, s, http.MethodGet, instances+"/gone", ""); got["status"] != "STOPPING" {
		t.Errorf("DEPROVISIONING instance deleted = %v", got["status"])
	}
	s.Settle()
	if code, _ := do(t, s, http.MethodGet, instances+"/gone", ""); code != http.StatusNotFound {
		t.Errorf("deleted instance = %d", code)
	}
}

func statuses(items any) string {
	var out []string
	list, _ := items.([]any)
	for _, item := range list {
		inst := item.(map[string]any)
		out = append(out, fmt.Sprintf("%s:%s", inst["name"], inst["status"]))
	}
	return fmt.Sprint(out)
}
