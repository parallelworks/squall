package compute_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"cloud.google.com/go/compute/apiv1/computepb"
	"google.golang.org/api/iterator"

	"github.com/parallelworks/squall/gcp/compute"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

// seeded is an instance for PutInstance, with graceful shutdown enabled.
func seeded(name, status string) compute.Instance {
	return compute.Instance{
		Name: name, MachineType: "n2-standard-2", Status: status,
		Disks: []compute.AttachedDisk{{Boot: true, AutoDelete: true, InitializeParams: &compute.InitializeParams{
			SourceImage: "projects/debian-cloud/global/images/family/debian-12",
		}}},
		NetworkInterfaces: []compute.NetworkInterface{{}},
		Scheduling:        compute.Scheduling{GracefulShutdown: &compute.GracefulShutdown{Enabled: true}},
	}
}

func (c *clients) aggregatedStatuses(t *testing.T, filter string) map[string]string {
	t.Helper()
	it := c.instances.AggregatedList(t.Context(), &computepb.AggregatedListInstancesRequest{Project: project, Filter: new(filter)})
	out := map[string]string{}
	for {
		pair, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, inst := range pair.Value.GetInstances() {
			out[inst.GetName()] = inst.GetStatus()
		}
	}
}

func TestSeededInstancesListAsPendingStopAndDeprovisioning(t *testing.T) {
	c := setup(t)
	for _, inst := range []compute.Instance{seeded("draining", "PENDING_STOP"), seeded("halted", "DEPROVISIONING")} {
		if _, err := c.server.PutInstance(project, zone, inst); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := c.list(t, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, inst := range listed {
		got[inst.GetName()] = inst.GetStatus()
	}
	want := map[string]string{"draining": computepb.Instance_PENDING_STOP.String(), "halted": computepb.Instance_DEPROVISIONING.String()}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("listed statuses = %v, want %v", got, want)
	}
	for status, name := range map[string]string{"PENDING_STOP": "draining", "DEPROVISIONING": "halted"} {
		if insts, err := c.list(t, "status = "+status, 0); err != nil || names(insts) != "["+name+"]" {
			t.Errorf("list with status = %s: %s, %v", status, names(insts), err)
		}
		if got := c.aggregatedStatuses(t, "status = "+status); len(got) != 1 || got[name] != status {
			t.Errorf("aggregatedList with status = %s: %v", status, got)
		}
	}

	draining, err := c.get(t, "draining")
	sd := draining.GetResourceStatus().GetShutdownDetails()
	if err != nil || draining.GetStatus() != "PENDING_STOP" || sd.GetStopState() != "PENDING_STOP" || sd.GetTargetState() != "STOPPED" ||
		sd.GetMaxDuration().GetSeconds() != 600 || sd.GetRequestTimestamp() == "" {
		t.Fatalf("instance in its graceful shutdown = %v, %v", draining, err)
	}
	start, err := c.instances.Start(t.Context(), &computepb.StartInstanceRequest{Project: project, Zone: zone, Instance: "draining"})
	if err == nil {
		err = start.Wait(t.Context())
	}
	if sdkerr.GoogleCode(err) != http.StatusBadRequest {
		t.Errorf("starting an instance in its graceful shutdown = %v, want HTTP 400", err)
	}
	if halted, err := c.get(t, "halted"); err != nil || halted.GetStatus() != "DEPROVISIONING" || halted.GetResourceStatus() != nil {
		t.Fatalf("DEPROVISIONING instance = %v, %v", halted, err)
	}

	c.server.Settle()
	if got := c.aggregatedStatuses(t, "status = TERMINATED"); fmt.Sprint(got) != "map[draining:TERMINATED halted:TERMINATED]" {
		t.Fatalf("statuses once settled = %v", got)
	}
}

func TestGracefulShutdownThroughTheClient(t *testing.T) {
	c := setup(t, compute.WithSettleAfter(2))
	inst := single("vm-1", "s")
	inst.Scheduling.GracefulShutdown = &computepb.SchedulingGracefulShutdown{
		Enabled: new(true), MaxDuration: &computepb.Duration{Seconds: new(int64(90))},
	}
	insert, err := c.instances.Insert(t.Context(), &computepb.InsertInstanceRequest{Project: project, Zone: zone, InstanceResource: inst})
	if err != nil {
		t.Fatal(err)
	}
	c.server.Settle()
	if err := insert.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.get(t, "vm-1"); got.GetScheduling().GetGracefulShutdown().GetMaxDuration().GetSeconds() != 90 {
		t.Fatalf("scheduling = %v", got.GetScheduling())
	}
	stop, err := c.instances.Stop(t.Context(), &computepb.StopInstanceRequest{Project: project, Zone: zone, Instance: "vm-1"})
	if err != nil {
		t.Fatal(err)
	}
	var statuses []string
	for range 3 {
		got, err := c.get(t, "vm-1")
		if err != nil {
			t.Fatal(err)
		}
		statuses = append(statuses, got.GetStatus())
	}
	if fmt.Sprint(statuses) != "[PENDING_STOP STOPPING TERMINATED]" {
		t.Errorf("statuses while stopping = %v", statuses)
	}
	if err := stop.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}

	start, err := c.instances.Start(t.Context(), &computepb.StartInstanceRequest{Project: project, Zone: zone, Instance: "vm-1"})
	if err != nil {
		t.Fatal(err)
	}
	c.server.Settle()
	if err := start.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	del, err := c.instances.Delete(t.Context(), &computepb.DeleteInstanceRequest{Project: project, Zone: zone, Instance: "vm-1", NoGracefulShutdown: new(true)})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := c.get(t, "vm-1"); got.GetStatus() != "STOPPING" || got.GetResourceStatus() != nil {
		t.Errorf("instance deleted with noGracefulShutdown = %v", got)
	}
	c.server.Settle()
	if err := del.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.get(t, "vm-1"); sdkerr.GoogleCode(err) != http.StatusNotFound {
		t.Fatalf("get once deleted = %v", err)
	}
}
