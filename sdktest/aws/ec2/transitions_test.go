package ec2_test

import (
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsec2 "github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/parallelworks/squall/aws/ec2"
)

const attachedTo = "i-0123456789abcdef0"

func describeInterface(t *testing.T, c *awsec2.Client, id string) types.NetworkInterface {
	t.Helper()
	got, err := describeInterfaces(t, c, &awsec2.DescribeNetworkInterfacesInput{NetworkInterfaceIds: []string{id}})
	if err != nil || len(got) != 1 {
		t.Fatalf("describe interface %s = %+v, %v", id, got, err)
	}
	return got[0]
}

func interfaceIDs(t *testing.T, c *awsec2.Client, filters ...types.Filter) []string {
	t.Helper()
	got, err := describeInterfaces(t, c, &awsec2.DescribeNetworkInterfacesInput{Filters: filters})
	if err != nil {
		t.Fatalf("describe interfaces: %v", err)
	}
	var out []string
	for _, ni := range got {
		out = append(out, aws.ToString(ni.NetworkInterfaceId))
	}
	return out
}

func wantInterface(t *testing.T, ni types.NetworkInterface, status types.NetworkInterfaceStatus, attachment types.AttachmentStatus) {
	t.Helper()
	switch {
	case ni.Status != status:
		t.Fatalf("interface status = %s, want %s", ni.Status, status)
	case attachment == "" && ni.Attachment != nil:
		t.Fatalf("interface attachment = %+v, want none", ni.Attachment)
	case attachment != "" && (ni.Attachment == nil || ni.Attachment.Status != attachment):
		t.Fatalf("interface attachment = %+v, want %s", ni.Attachment, attachment)
	}
}

func TestInterfaceAttachmentsCompleteAtOnceByDefault(t *testing.T) {
	s := ec2.New()
	c := newClient(t, s)
	id := aws.ToString(createInterface(t, c).NetworkInterfaceId)

	if err := s.AttachNetworkInterface(region, id, attachedTo); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.LookupNetworkInterface(region, id); got.Status != "in-use" {
		t.Fatalf("status right after attaching = %s, want in-use", got.Status)
	}
	wantInterface(t, describeInterface(t, c, id), types.NetworkInterfaceStatusInUse, types.AttachmentStatusAttached)
	if err := s.DetachNetworkInterface(region, id); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.LookupNetworkInterface(region, id); got.Status != "available" || got.InstanceID != "" {
		t.Fatalf("interface right after detaching = %+v, want available", got)
	}

	inst := run(t, c, runInput(putImage(t, s, ec2.Image{})))[0]
	if ni := inst.NetworkInterfaces[0]; ni.Status != types.NetworkInterfaceStatusInUse || ni.Attachment.Status != types.AttachmentStatusAttached {
		t.Errorf("a launch's interface = %s, attachment %s; want in-use and attached at once", ni.Status, ni.Attachment.Status)
	}
}

func TestInterfaceAttachingAndDetaching(t *testing.T) {
	s := ec2.New(ec2.WithSettleAfter(1))
	c := newClient(t, s)
	ctx := t.Context()
	id := aws.ToString(createInterface(t, c).NetworkInterfaceId)

	if err := s.AttachNetworkInterface(region, id, attachedTo); err != nil {
		t.Fatal(err)
	}
	held := func(status string) types.NetworkInterface {
		t.Helper()
		got, err := describeInterfaces(t, c, &awsec2.DescribeNetworkInterfacesInput{
			Filters: []types.Filter{filter("status", status), filter("attachment.status", status)},
		})
		if err != nil || len(got) != 1 || aws.ToString(got[0].NetworkInterfaceId) != id {
			t.Fatalf("interfaces %s = %+v, %v; want %s", status, got, err, id)
		}
		return got[0]
	}
	wantInterface(t, held("attaching"), types.NetworkInterfaceStatusAttaching, types.AttachmentStatusAttaching)
	_, err := c.DeleteNetworkInterface(ctx, &awsec2.DeleteNetworkInterfaceInput{NetworkInterfaceId: aws.String(id)})
	wantCode(t, "delete an attaching interface", err, "InvalidNetworkInterface.InUse")
	wantInterface(t, describeInterface(t, c, id), types.NetworkInterfaceStatusInUse, types.AttachmentStatusAttached)

	if err := s.DetachNetworkInterface(region, id); err != nil {
		t.Fatal(err)
	}
	wantInterface(t, held("detaching"), types.NetworkInterfaceStatusDetaching, types.AttachmentStatusDetaching)
	wantInterface(t, describeInterface(t, c, id), types.NetworkInterfaceStatusAvailable, "")
	if _, err := c.DeleteNetworkInterface(ctx, &awsec2.DeleteNetworkInterfaceInput{NetworkInterfaceId: aws.String(id)}); err != nil {
		t.Errorf("delete the detached interface: %v", err)
	}
}

func TestLaunchAttachmentsSettleWithTheInstance(t *testing.T) {
	s := ec2.New(ec2.WithSettleAfter(1))
	c := newClient(t, s)
	image := putImage(t, s, ec2.Image{})
	inst := run(t, c, runInput(image))[0]
	if ni := inst.NetworkInterfaces[0]; ni.Status != types.NetworkInterfaceStatusAttaching || ni.Attachment.Status != types.AttachmentStatusAttaching {
		t.Fatalf("a launch's interface = %s, attachment %s; want attaching", ni.Status, ni.Attachment.Status)
	}
	id := aws.ToString(inst.InstanceId)
	describeInstance(t, c, id)
	got := describeInstance(t, c, id)
	if got.State.Name != types.InstanceStateNameRunning {
		t.Fatalf("instance = %s, want running", got.State.Name)
	}
	if ni := got.NetworkInterfaces[0]; ni.Status != types.NetworkInterfaceStatusInUse || ni.Attachment.Status != types.AttachmentStatusAttached {
		t.Errorf("a running instance's interface = %s, attachment %s; want in-use and attached", ni.Status, ni.Attachment.Status)
	}

	s = ec2.New(ec2.WithSettleAfter(-1))
	c = newClient(t, s)
	existing := aws.ToString(createInterface(t, c).NetworkInterfaceId)
	in := runInput(putImage(t, s, ec2.Image{}))
	in.SubnetId = nil
	in.NetworkInterfaces = []types.InstanceNetworkInterfaceSpecification{{DeviceIndex: aws.Int32(0), NetworkInterfaceId: aws.String(existing)}}
	run(t, c, in)
	for range 3 {
		wantInterface(t, describeInterface(t, c, existing), types.NetworkInterfaceStatusAttaching, types.AttachmentStatusAttaching)
	}
	s.Settle()
	wantInterface(t, describeInterface(t, c, existing), types.NetworkInterfaceStatusInUse, types.AttachmentStatusAttached)
}

func TestSeededInterfaceStatuses(t *testing.T) {
	s := ec2.New(ec2.WithSettleAfter(-1))
	c := newClient(t, s)
	put := func(ni ec2.NetworkInterface) string {
		t.Helper()
		ni.SubnetID = subnet
		stored, err := s.PutNetworkInterface(region, ni)
		if err != nil {
			t.Fatalf("PutNetworkInterface(%+v): %v", ni, err)
		}
		return stored.NetworkInterfaceID
	}
	attaching := put(ec2.NetworkInterface{Status: "attaching", InstanceID: attachedTo})
	detaching := put(ec2.NetworkInterface{Status: "detaching", InstanceID: attachedTo})
	associated := put(ec2.NetworkInterface{Status: "associated"})

	wantInterface(t, describeInterface(t, c, attaching), types.NetworkInterfaceStatusAttaching, types.AttachmentStatusAttaching)
	wantInterface(t, describeInterface(t, c, detaching), types.NetworkInterfaceStatusDetaching, types.AttachmentStatusDetaching)
	wantInterface(t, describeInterface(t, c, associated), types.NetworkInterfaceStatusAssociated, "")
	if got := interfaceIDs(t, c, filter("status", "associated")); !slices.Equal(got, []string{associated}) {
		t.Errorf("associated interfaces = %v", got)
	}
	_, err := c.DeleteNetworkInterface(t.Context(), &awsec2.DeleteNetworkInterfaceInput{NetworkInterfaceId: aws.String(associated)})
	wantCode(t, "delete an associated interface", err, "InvalidNetworkInterface.InUse")

	s.Settle()
	wantInterface(t, describeInterface(t, c, attaching), types.NetworkInterfaceStatusInUse, types.AttachmentStatusAttached)
	wantInterface(t, describeInterface(t, c, detaching), types.NetworkInterfaceStatusAvailable, "")
	wantInterface(t, describeInterface(t, c, associated), types.NetworkInterfaceStatusAssociated, "")

	for name, ni := range map[string]ec2.NetworkInterface{
		"attaching with no instance":  {SubnetID: subnet, Status: "attaching"},
		"detaching with no instance":  {SubnetID: subnet, Status: "detaching"},
		"associated with an instance": {SubnetID: subnet, Status: "associated", InstanceID: attachedTo},
		"available with an instance":  {SubnetID: subnet, Status: "available", InstanceID: attachedTo},
		"a status EC2 does not have":  {SubnetID: subnet, Status: "attached"},
	} {
		if _, err := s.PutNetworkInterface(region, ni); err == nil {
			t.Errorf("PutNetworkInterface %s succeeded", name)
		}
	}
}

func createPlacementGroup(t *testing.T, c *awsec2.Client, name string) types.PlacementGroup {
	t.Helper()
	out, err := c.CreatePlacementGroup(t.Context(), &awsec2.CreatePlacementGroupInput{GroupName: aws.String(name), Strategy: types.PlacementStrategyCluster})
	if err != nil {
		t.Fatalf("create placement group %s: %v", name, err)
	}
	return *out.PlacementGroup
}

func placementGroupState(t *testing.T, c *awsec2.Client, name string) (types.PlacementGroupState, error) {
	t.Helper()
	out, err := c.DescribePlacementGroups(t.Context(), &awsec2.DescribePlacementGroupsInput{GroupNames: []string{name}})
	if err != nil {
		return "", err
	}
	if len(out.PlacementGroups) != 1 {
		t.Fatalf("placement groups named %s = %+v", name, out.PlacementGroups)
	}
	return out.PlacementGroups[0].State, nil
}

func wantGroupState(t *testing.T, c *awsec2.Client, name string, want types.PlacementGroupState) {
	t.Helper()
	if got, err := placementGroupState(t, c, name); err != nil || got != want {
		t.Fatalf("placement group %s = %s, %v; want %s", name, got, err, want)
	}
}

func groupNames(t *testing.T, c *awsec2.Client, filters ...types.Filter) []string {
	t.Helper()
	out, err := c.DescribePlacementGroups(t.Context(), &awsec2.DescribePlacementGroupsInput{Filters: filters})
	if err != nil {
		t.Fatalf("describe placement groups: %v", err)
	}
	var names []string
	for _, g := range out.PlacementGroups {
		names = append(names, aws.ToString(g.GroupName))
	}
	return names
}

func deletePlacementGroup(t *testing.T, c *awsec2.Client, name string) error {
	t.Helper()
	_, err := c.DeletePlacementGroup(t.Context(), &awsec2.DeletePlacementGroupInput{GroupName: aws.String(name)})
	return err
}

func TestPlacementGroupsCompleteAtOnceByDefault(t *testing.T) {
	s := ec2.New()
	c := newClient(t, s)
	if g := createPlacementGroup(t, c, "pack"); g.State != types.PlacementGroupStateAvailable {
		t.Fatalf("created group = %s, want available", g.State)
	}
	if err := deletePlacementGroup(t, c, "pack"); err != nil {
		t.Fatal(err)
	}
	if got := s.PlacementGroups(); len(got) != 0 {
		t.Fatalf("PlacementGroups() right after the delete = %+v", got)
	}
	_, err := placementGroupState(t, c, "pack")
	wantCode(t, "describe a deleted group", err, "InvalidPlacementGroup.Unknown")
	createPlacementGroup(t, c, "pack")
}

func TestPlacementGroupPendingAndDeleting(t *testing.T) {
	s := ec2.New(ec2.WithSettleAfter(1))
	c := newClient(t, s)
	image := putImage(t, s, ec2.Image{})

	if g := createPlacementGroup(t, c, "pack"); g.State != types.PlacementGroupStatePending {
		t.Fatalf("created group = %s, want pending", g.State)
	}
	if got := groupNames(t, c, filter("state", "pending")); !slices.Equal(got, []string{"pack"}) {
		t.Fatalf("pending groups = %v", got)
	}
	wantGroupState(t, c, "pack", types.PlacementGroupStateAvailable)

	if err := deletePlacementGroup(t, c, "pack"); err != nil {
		t.Fatal(err)
	}
	if got := groupNames(t, c, filter("state", "deleting")); !slices.Equal(got, []string{"pack"}) {
		t.Fatalf("deleting groups = %v", got)
	}
	_, err := c.CreatePlacementGroup(t.Context(), &awsec2.CreatePlacementGroupInput{GroupName: aws.String("pack"), Strategy: types.PlacementStrategySpread})
	wantCode(t, "create a group of the name being deleted", err, "InvalidPlacementGroup.Duplicate")
	if err := deletePlacementGroup(t, c, "pack"); err != nil {
		t.Errorf("delete a group that is deleting = %v, want it to succeed", err)
	}
	in := runInput(image)
	in.Placement = &types.Placement{GroupName: aws.String("pack")}
	_, err = c.RunInstances(t.Context(), in)
	wantCode(t, "launch into a group being deleted", err, "InvalidPlacementGroup.Unknown")

	_, err = placementGroupState(t, c, "pack")
	wantCode(t, "describe the group as its delete completes", err, "InvalidPlacementGroup.Unknown")
	if g := createPlacementGroup(t, c, "pack"); g.State != types.PlacementGroupStatePending {
		t.Errorf("recreated group = %s, want pending", g.State)
	}

	s = ec2.New(ec2.WithSettleAfter(-1))
	c = newClient(t, s)
	image = putImage(t, s, ec2.Image{})
	createPlacementGroup(t, c, "held")
	for range 3 {
		wantGroupState(t, c, "held", types.PlacementGroupStatePending)
	}
	in = runInput(image)
	in.Placement = &types.Placement{GroupName: aws.String("held")}
	if _, err := c.RunInstances(t.Context(), in); err != nil {
		t.Errorf("launch into a pending group: %v", err)
	}
	s.Settle()
	wantGroupState(t, c, "held", types.PlacementGroupStateAvailable)

	createPlacementGroup(t, c, "empty")
	s.Settle()
	if err := deletePlacementGroup(t, c, "empty"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		wantGroupState(t, c, "empty", types.PlacementGroupStateDeleting)
	}
	s.Settle()
	_, err = placementGroupState(t, c, "empty")
	wantCode(t, "describe the group after Settle", err, "InvalidPlacementGroup.Unknown")
}

func TestSeededPlacementGroupStates(t *testing.T) {
	s := ec2.New(ec2.WithSettleAfter(-1))
	c := newClient(t, s)
	for _, state := range []string{"pending", "available", "deleting", "deleted"} {
		stored, err := s.PutPlacementGroup(region, ec2.PlacementGroup{GroupName: state, Strategy: "spread", State: state})
		if err != nil || stored.State != state || stored.SpreadLevel != "rack" || stored.GroupID == "" {
			t.Fatalf("PutPlacementGroup %s = %+v, %v", state, stored, err)
		}
		wantGroupState(t, c, state, types.PlacementGroupState(state))
		if got := groupNames(t, c, filter("state", state)); !slices.Equal(got, []string{state}) {
			t.Errorf("groups in state %s = %v", state, got)
		}
	}

	err := deletePlacementGroup(t, c, "deleted")
	wantCode(t, "delete a deleted group", err, "InvalidPlacementGroup.Unknown")
	in := runInput(putImage(t, s, ec2.Image{}))
	in.Placement = &types.Placement{GroupName: aws.String("deleted")}
	_, err = c.RunInstances(t.Context(), in)
	wantCode(t, "launch into a deleted group", err, "InvalidPlacementGroup.Unknown")
	deleted := slices.IndexFunc(s.PlacementGroups(), func(g ec2.PlacementGroup) bool { return g.GroupName == "deleted" })
	_, err = c.CreateTags(t.Context(), &awsec2.CreateTagsInput{
		Resources: []string{s.PlacementGroups()[deleted].GroupID}, Tags: []types.Tag{{Key: aws.String("k"), Value: aws.String("v")}},
	})
	wantCode(t, "tag a deleted group", err, "InvalidPlacementGroup.Unknown")

	s.Settle()
	wantGroupState(t, c, "pending", types.PlacementGroupStateAvailable)
	wantGroupState(t, c, "deleted", types.PlacementGroupStateDeleted)
	_, err = placementGroupState(t, c, "deleting")
	wantCode(t, "describe a seeded deleting group after Settle", err, "InvalidPlacementGroup.Unknown")
	if g := createPlacementGroup(t, c, "deleted"); g.State != types.PlacementGroupStatePending {
		t.Errorf("a group created over a deleted one = %s, want pending", g.State)
	}

	for name, pg := range map[string]ec2.PlacementGroup{
		"no name":          {Strategy: "cluster"},
		"no strategy":      {GroupName: "x"},
		"an unknown state": {GroupName: "x", Strategy: "cluster", State: "failed"},
		"a malformed ID":   {GroupName: "x", Strategy: "cluster", GroupID: "group-1"},
	} {
		if _, err := s.PutPlacementGroup(region, pg); err == nil {
			t.Errorf("PutPlacementGroup with %s succeeded", name)
		}
	}
}

func TestAttachedInterfaceJoinsTheInstance(t *testing.T) {
	s := ec2.New()
	c := newClient(t, s)
	id := aws.ToString(run(t, c, runInput(putImage(t, s, ec2.Image{})))[0].InstanceId)
	extra := aws.ToString(createInterface(t, c).NetworkInterfaceId)
	if err := s.AttachNetworkInterface(region, extra, id); err != nil {
		t.Fatal(err)
	}
	inst := describeInstance(t, c, id)
	if len(inst.NetworkInterfaces) != 2 || aws.ToString(inst.NetworkInterfaces[1].NetworkInterfaceId) != extra {
		t.Fatalf("instance interfaces = %+v, want the primary and %s", inst.NetworkInterfaces, extra)
	}
	if _, err := c.TerminateInstances(t.Context(), &awsec2.TerminateInstancesInput{InstanceIds: []string{id}}); err != nil {
		t.Fatal(err)
	}
	s.Settle()
	wantInterface(t, describeInterface(t, c, extra), types.NetworkInterfaceStatusAvailable, "")
	if _, err := c.DeleteNetworkInterface(t.Context(), &awsec2.DeleteNetworkInterfaceInput{NetworkInterfaceId: aws.String(extra)}); err != nil {
		t.Errorf("delete the interface the terminated instance released: %v", err)
	}
}
