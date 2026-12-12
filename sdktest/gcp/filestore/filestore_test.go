package filestore_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gfilestore "cloud.google.com/go/filestore/apiv1"
	"cloud.google.com/go/filestore/apiv1/filestorepb"
	"cloud.google.com/go/longrunning/autogen/longrunningpb"
	"github.com/googleapis/gax-go/v2/apierror"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/filestore"
	"github.com/parallelworks/squall/gcp/serviceusage"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

const (
	project  = "p"
	zone     = "us-central1-a"
	parent   = "projects/" + project + "/locations/" + zone
	every    = "projects/" + project + "/locations/-"
	sessions = "session-id"
)

func setup(t *testing.T, opts ...filestore.Option) (*filestore.Server, *gfilestore.CloudFilestoreManagerClient) {
	t.Helper()
	s := filestore.New(opts...)
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c, err := gfilestore.NewCloudFilestoreManagerRESTClient(t.Context(), option.WithEndpoint(srv.URL), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return s, c
}

// createRequest asks for a basic HDD instance with one share, exported read-write to the network's range, as a provisioning service would.
func createRequest(id, session string) *filestorepb.CreateInstanceRequest {
	return &filestorepb.CreateInstanceRequest{
		Parent:     parent,
		InstanceId: id,
		Instance: &filestorepb.Instance{
			Tier:   filestorepb.Instance_BASIC_HDD,
			Labels: map[string]string{sessions: session},
			FileShares: []*filestorepb.FileShareConfig{{
				Name:       "data",
				CapacityGb: 1024,
				NfsExportOptions: []*filestorepb.NfsExportOptions{{
					IpRanges:   []string{"10.0.0.0/16"},
					AccessMode: filestorepb.NfsExportOptions_READ_WRITE,
					SquashMode: filestorepb.NfsExportOptions_NO_ROOT_SQUASH,
				}},
			}},
			Networks: []*filestorepb.NetworkConfig{{
				Network:     "vpc",
				Modes:       []filestorepb.NetworkConfig_AddressMode{filestorepb.NetworkConfig_MODE_IPV4},
				ConnectMode: filestorepb.NetworkConfig_DIRECT_PEERING,
			}},
		},
	}
}

func create(t *testing.T, c *gfilestore.CloudFilestoreManagerClient, id, session string) *filestorepb.Instance {
	t.Helper()
	op, err := c.CreateInstance(t.Context(), createRequest(id, session))
	if err != nil {
		t.Fatalf("create %s: %v", id, err)
	}
	inst, err := op.Wait(t.Context())
	if err != nil {
		t.Fatalf("wait for %s: %v", id, err)
	}
	return inst
}

func list(t *testing.T, c *gfilestore.CloudFilestoreManagerClient, req *filestorepb.ListInstancesRequest) []*filestorepb.Instance {
	t.Helper()
	var out []*filestorepb.Instance
	it := c.ListInstances(t.Context(), req)
	for {
		inst, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return out
		}
		if err != nil {
			t.Fatalf("list %v: %v", req, err)
		}
		out = append(out, inst)
	}
}

func names(instances []*filestorepb.Instance) []string {
	var out []string
	for _, inst := range instances {
		out = append(out, inst.GetName())
	}
	return out
}

// code is an error's gRPC code; the client maps HTTP 409 to Aborted, so 409s are checked by status instead.
func code(err error) codes.Code {
	if e, ok := errors.AsType[*apierror.APIError](err); ok {
		return e.GRPCStatus().Code()
	}
	return codes.Unknown
}

// conflict reports a 409 as a caller that adopts an existing instance checks for it.
func conflict(err error) bool {
	e, ok := errors.AsType[*googleapi.Error](err)
	return ok && e.Code == http.StatusConflict
}

func TestLifecycle(t *testing.T) {
	_, c := setup(t)
	inst := create(t, c, "shared-1", "a")
	if inst.GetName() != parent+"/instances/shared-1" || inst.GetState() != filestorepb.Instance_READY ||
		inst.GetTier() != filestorepb.Instance_BASIC_HDD || inst.GetLabels()[sessions] != "a" || inst.GetCreateTime() == nil ||
		inst.GetFileShares()[0].GetName() != "data" || inst.GetFileShares()[0].GetCapacityGb() != 1024 ||
		inst.GetFileShares()[0].GetNfsExportOptions()[0].GetSquashMode() != filestorepb.NfsExportOptions_NO_ROOT_SQUASH {
		t.Fatalf("created %+v", inst)
	}
	network := inst.GetNetworks()[0]
	if network.GetNetwork() != "vpc" || network.GetConnectMode() != filestorepb.NetworkConfig_DIRECT_PEERING ||
		network.GetReservedIpRange() != "10.0.0.0/29" || !slices.Equal(network.GetIpAddresses(), []string{"10.0.0.2"}) {
		t.Errorf("network = %+v", network)
	}
	got, err := c.GetInstance(t.Context(), &filestorepb.GetInstanceRequest{Name: inst.GetName()})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.GetNetworks()[0].GetIpAddresses()[0] != "10.0.0.2" || got.GetProtocol() != filestorepb.Instance_NFS_V3 {
		t.Errorf("get = %+v", got)
	}

	op, err := c.DeleteInstance(t.Context(), &filestorepb.DeleteInstanceRequest{Name: inst.GetName()})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := op.Wait(t.Context()); err != nil {
		t.Fatalf("wait for delete: %v", err)
	}
	if meta, err := op.Metadata(); err != nil || meta.GetVerb() != "delete" || meta.GetTarget() != inst.GetName() || meta.GetApiVersion() != "v1" {
		t.Errorf("delete metadata = %+v, %v", meta, err)
	}
	if _, err := c.GetInstance(t.Context(), &filestorepb.GetInstanceRequest{Name: inst.GetName()}); code(err) != codes.NotFound || sdkerr.GoogleCode(err) != http.StatusNotFound {
		t.Errorf("get after delete = %v, want NotFound", err)
	}
}

func TestListEveryLocation(t *testing.T) {
	s, c := setup(t)
	for _, id := range []string{"a-1", "a-2", "b-1"} {
		create(t, c, id, id[:1])
	}
	if _, err := s.PutInstance(project, "us-east1-b", "a-3", filestore.Instance{
		Tier: "BASIC_SSD", FileShares: []filestore.FileShareConfig{{Name: "old", CapacityGb: 2560}},
		Networks: []filestore.NetworkConfig{{Network: "vpc"}}, Labels: map[string]string{sessions: "a"},
	}); err != nil {
		t.Fatal(err)
	}
	got := list(t, c, &filestorepb.ListInstancesRequest{Parent: every, PageSize: 1})
	want := []string{parent + "/instances/a-1", parent + "/instances/a-2", parent + "/instances/b-1", "projects/p/locations/us-east1-b/instances/a-3"}
	if !slices.Equal(names(got), want) {
		t.Errorf("every location, a page at a time = %v, want %v", names(got), want)
	}
	if got := list(t, c, &filestorepb.ListInstancesRequest{Parent: parent, OrderBy: "name desc"}); !slices.Equal(names(got), []string{want[2], want[1], want[0]}) {
		t.Errorf("one zone, descending = %v", names(got))
	}
	if got[3].GetTier() != filestorepb.Instance_BASIC_SSD || got[3].GetLabels()[sessions] != "a" {
		t.Errorf("seeded instance = %+v", got[3])
	}
	it := c.ListInstances(t.Context(), &filestorepb.ListInstancesRequest{Parent: every, Filter: "labels.session-id=a"})
	if _, err := it.Next(); code(err) != codes.InvalidArgument {
		t.Errorf("list with a filter = %v, want InvalidArgument", err)
	}
}

func TestCreateChecks(t *testing.T) {
	_, c := setup(t)
	create(t, c, "dup", "a")
	if _, err := c.CreateInstance(t.Context(), createRequest("dup", "b")); !conflict(err) {
		t.Errorf("duplicate create = %v, want 409", err)
	}
	for name, set := range map[string]func(*filestorepb.CreateInstanceRequest){
		"an unspecified tier":     func(r *filestorepb.CreateInstanceRequest) { r.Instance.Tier = filestorepb.Instance_TIER_UNSPECIFIED },
		"basic SSD below 2.5 TiB": func(r *filestorepb.CreateInstanceRequest) { r.Instance.Tier = filestorepb.Instance_BASIC_SSD },
		"basic HDD below 1 TiB":   func(r *filestorepb.CreateInstanceRequest) { r.Instance.FileShares[0].CapacityGb = 1000 },
		"a regional tier in a zone": func(r *filestorepb.CreateInstanceRequest) {
			r.Instance.Tier = filestorepb.Instance_REGIONAL
		},
		"no instance ID":    func(r *filestorepb.CreateInstanceRequest) { r.InstanceId = "" },
		"an upper-case ID":  func(r *filestorepb.CreateInstanceRequest) { r.InstanceId = "Shared" },
		"a long share name": func(r *filestorepb.CreateInstanceRequest) { r.Instance.FileShares[0].Name = "a_share_name_of_17" },
		"a range of the wrong size": func(r *filestorepb.CreateInstanceRequest) {
			r.Instance.Networks[0].ReservedIpRange = "10.9.0.0/24"
		},
		"two networks": func(r *filestorepb.CreateInstanceRequest) {
			r.Instance.Networks = append(r.Instance.Networks, r.Instance.Networks[0])
		},
		"deletion protection": func(r *filestorepb.CreateInstanceRequest) { r.Instance.DeletionProtectionEnabled = true },
	} {
		req := createRequest("bad", "a")
		set(req)
		if _, err := c.CreateInstance(t.Context(), req); code(err) != codes.InvalidArgument || sdkerr.GoogleCode(err) != http.StatusBadRequest {
			t.Errorf("create with %s = %v, want InvalidArgument", name, err)
		}
	}
	if _, err := c.DeleteInstance(t.Context(), &filestorepb.DeleteInstanceRequest{Name: parent + "/instances/missing"}); code(err) != codes.NotFound {
		t.Errorf("delete missing = %v, want NotFound", err)
	}
	if _, err := c.UpdateInstance(t.Context(), &filestorepb.UpdateInstanceRequest{Instance: &filestorepb.Instance{Name: parent + "/instances/dup"}}); code(err) != codes.NotFound {
		t.Errorf("update = %v, want NotFound, as the stand-in does not model it", err)
	}
}

func TestRejectedCreateTakesNoEffect(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.create", Nth: 1, Fault: fault.RateLimited()})
	s, c := setup(t, filestore.WithFaults(faults))
	if _, err := c.CreateInstance(t.Context(), createRequest("x", "a")); code(err) != codes.ResourceExhausted || sdkerr.GoogleCode(err) != http.StatusTooManyRequests {
		t.Fatalf("create = %v, want ResourceExhausted", err)
	}
	if n := len(s.Instances()); n != 0 {
		t.Errorf("a rejected create left %d instances", n)
	}
}

func TestLostCreateLeavesAnInstanceToAdopt(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.create", Nth: 1, Fault: fault.LoseResponse()})
	_, c := setup(t, filestore.WithFaults(faults))
	if _, err := c.CreateInstance(t.Context(), createRequest("lost", "a")); err == nil {
		t.Fatal("create succeeded, want its response lost")
	}
	if _, err := c.CreateInstance(t.Context(), createRequest("lost", "a")); !conflict(err) {
		t.Fatalf("retried create = %v, want 409", err)
	}
	got, err := c.GetInstance(t.Context(), &filestorepb.GetInstanceRequest{Name: parent + "/instances/lost"})
	if err != nil || got.GetState() != filestorepb.Instance_READY || got.GetLabels()[sessions] != "a" || len(got.GetNetworks()[0].GetIpAddresses()) != 1 {
		t.Fatalf("the instance to adopt = %+v, %v", got, err)
	}
}

func TestLostDeleteStillDeletes(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.delete", Nth: 1, Fault: fault.LoseResponse()})
	_, c := setup(t, filestore.WithFaults(faults))
	inst := create(t, c, "gone", "a")
	if _, err := c.DeleteInstance(t.Context(), &filestorepb.DeleteInstanceRequest{Name: inst.GetName()}); err == nil {
		t.Fatal("delete succeeded, want its response lost")
	}
	if got := list(t, c, &filestorepb.ListInstancesRequest{Parent: every}); len(got) != 0 {
		t.Errorf("instances = %v, want none", names(got))
	}
	if _, err := c.DeleteInstance(t.Context(), &filestorepb.DeleteInstanceRequest{Name: inst.GetName()}); code(err) != codes.NotFound {
		t.Errorf("retried delete = %v, want NotFound", err)
	}
}

func TestFailedCreateEndsWithTheChosenCode(t *testing.T) {
	for _, tc := range []struct {
		f    fault.Fault
		want codes.Code
	}{
		{fault.FailOperation(http.StatusConflict).WithRPCCode(fault.CodeAborted), codes.Aborted},
		{fault.FailOperation(http.StatusInternalServerError).WithRPCCode(fault.CodeUnknown), codes.Unknown},
		{fault.FailOperation(http.StatusConflict), codes.AlreadyExists},
		{fault.FailOperation(http.StatusInternalServerError), codes.Internal},
	} {
		faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.create", Fault: tc.f})
		_, c := setup(t, filestore.WithFaults(faults))
		op, err := c.CreateInstance(t.Context(), createRequest("retried", "a"))
		if err != nil {
			t.Fatalf("%v: create = %v, want an operation", tc.f, err)
		}
		if _, err := op.Wait(t.Context()); code(err) != tc.want {
			t.Errorf("%v: wait = %v, want %v", tc.f, err, tc.want)
		}
		if got, err := c.GetOperation(t.Context(), &longrunningpb.GetOperationRequest{Name: op.Name()}); err != nil || got.GetError().GetCode() != int32(tc.want) {
			t.Errorf("%v: operation = %v, %v; want error.code %d", tc.f, got, err, tc.want)
		}
	}
}

func TestFailedOperations(t *testing.T) {
	faults := fault.New().Add(
		fault.Rule{Method: "file.projects.locations.instances.create", Resource: parent + "/instances/fails", Fault: fault.FailOperation(http.StatusInternalServerError)},
		fault.Rule{Method: "file.projects.locations.instances.delete", Nth: 1, Fault: fault.FailOperation(http.StatusServiceUnavailable)},
	)
	_, c := setup(t, filestore.WithFaults(faults))
	op, err := c.CreateInstance(t.Context(), createRequest("fails", "a"))
	if err != nil {
		t.Fatalf("create = %v, want an operation", err)
	}
	if _, err := op.Wait(t.Context()); code(err) != codes.Internal {
		t.Errorf("wait = %v, want Internal", err)
	}
	got, err := c.GetInstance(t.Context(), &filestorepb.GetInstanceRequest{Name: parent + "/instances/fails"})
	if err != nil || got.GetState() != filestorepb.Instance_ERROR || got.GetStatusMessage() == "" {
		t.Errorf("after a failed create = %+v, %v; want it in ERROR", got, err)
	}
	if _, err := c.CreateInstance(t.Context(), createRequest("fails", "a")); !conflict(err) {
		t.Errorf("retried create = %v, want 409 on the instance left in ERROR", err)
	}

	inst := create(t, c, "kept", "a")
	del, err := c.DeleteInstance(t.Context(), &filestorepb.DeleteInstanceRequest{Name: inst.GetName()})
	if err != nil {
		t.Fatal(err)
	}
	if err := del.Wait(t.Context()); code(err) != codes.Unavailable {
		t.Errorf("wait for delete = %v, want Unavailable", err)
	}
	if got, err := c.GetInstance(t.Context(), &filestorepb.GetInstanceRequest{Name: inst.GetName()}); err != nil || got.GetState() != filestorepb.Instance_READY {
		t.Errorf("after a failed delete = %v, %v; want READY", got, err)
	}
}

func TestSlowSettling(t *testing.T) {
	s, c := setup(t, filestore.WithSettleAfter(2))
	op, err := c.CreateInstance(t.Context(), createRequest("slow", "a"))
	if err != nil {
		t.Fatal(err)
	}
	name := parent + "/instances/slow"
	got, err := c.GetInstance(t.Context(), &filestorepb.GetInstanceRequest{Name: name})
	if err != nil || got.GetState() != filestorepb.Instance_CREATING || len(got.GetNetworks()[0].GetIpAddresses()) != 0 {
		t.Fatalf("get while creating = %+v, %v", got, err)
	}
	polls := 0
	for !op.Done() {
		polls++
		inst, err := op.Poll(t.Context())
		if err != nil {
			t.Fatalf("poll: %v", err)
		}
		if op.Done() && (inst.GetState() != filestorepb.Instance_READY || len(inst.GetNetworks()[0].GetIpAddresses()) != 1) {
			t.Errorf("finished create = %+v, want READY with an address", inst)
		}
	}
	if polls != 2 {
		t.Errorf("create took %d polls after a get, want 2", polls)
	}

	// Discard the delete's operation and poll the instance until it is gone.
	if _, err := c.DeleteInstance(t.Context(), &filestorepb.DeleteInstanceRequest{Name: name}); err != nil {
		t.Fatal(err)
	}
	var seen []filestorepb.Instance_State
	for {
		got, err := c.GetInstance(t.Context(), &filestorepb.GetInstanceRequest{Name: name})
		if code(err) == codes.NotFound {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, got.GetState())
	}
	if want := []filestorepb.Instance_State{filestorepb.Instance_DELETING, filestorepb.Instance_DELETING}; !slices.Equal(seen, want) {
		t.Errorf("states while deleting = %v, want %v", seen, want)
	}
	if n := len(s.Instances()); n != 0 {
		t.Errorf("%d instances left", n)
	}
}

func TestSettleFinishesWhatOnlyItCan(t *testing.T) {
	s, c := setup(t, filestore.WithSettleAfter(-1))
	op, err := c.CreateInstance(t.Context(), createRequest("held", "a"))
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := op.Poll(t.Context()); err != nil || op.Done() {
			t.Fatalf("poll = %v, done %v; want still creating", err, op.Done())
		}
	}
	s.Settle()
	if inst, err := op.Poll(t.Context()); err != nil || !op.Done() || inst.GetState() != filestorepb.Instance_READY {
		t.Fatalf("poll after Settle = %+v, %v, done %v", inst, err, op.Done())
	}
}

func TestOperationsListAndDelete(t *testing.T) {
	_, c := setup(t, filestore.WithSettleAfter(-1))
	op, err := c.CreateInstance(t.Context(), createRequest("a", "a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CancelOperation(t.Context(), &longrunningpb.CancelOperationRequest{Name: op.Name()}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	it := c.ListOperations(t.Context(), &longrunningpb.ListOperationsRequest{Name: parent})
	got, err := it.Next()
	if err != nil || got.GetName() != op.Name() || got.GetDone() {
		t.Fatalf("list = %v, %v", got, err)
	}
	if err := c.DeleteOperation(t.Context(), &longrunningpb.DeleteOperationRequest{Name: op.Name()}); err != nil {
		t.Fatalf("delete operation: %v", err)
	}
	if _, err := c.GetOperation(t.Context(), &longrunningpb.GetOperationRequest{Name: op.Name()}); code(err) != codes.NotFound {
		t.Errorf("get deleted operation = %v, want NotFound", err)
	}
}

func TestServiceUsageRefusesTheAPIUntilItIsEnabled(t *testing.T) {
	u := serviceusage.New(serviceusage.WithProject(project, 123))
	_, c := setup(t, filestore.WithServiceUsage(u))
	_, err := c.CreateInstance(t.Context(), createRequest("a", "a"))
	e, ok := errors.AsType[*apierror.APIError](err)
	if !ok || e.GRPCStatus().Code() != codes.PermissionDenied || e.Reason() != "SERVICE_DISABLED" || e.Metadata()["service"] != "file.googleapis.com" ||
		!strings.Contains(err.Error(), "Cloud Filestore API has not been used in project 123") {
		t.Fatalf("create with the API disabled = %v", err)
	}
	if err := u.EnableService(project, "file.googleapis.com"); err != nil {
		t.Fatal(err)
	}
	create(t, c, "a", "a")
}
