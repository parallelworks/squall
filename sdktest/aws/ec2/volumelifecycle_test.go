package ec2_test

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsec2 "github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/ec2"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

func describeVolume(t *testing.T, c *awsec2.Client, id string) types.Volume {
	t.Helper()
	out, err := c.DescribeVolumes(t.Context(), &awsec2.DescribeVolumesInput{VolumeIds: []string{id}})
	if err != nil || len(out.Volumes) != 1 {
		t.Fatalf("describe volume %s = %+v, %v", id, out, err)
	}
	return out.Volumes[0]
}

func volumeIDs(t *testing.T, c *awsec2.Client, filters ...types.Filter) []string {
	t.Helper()
	out, err := c.DescribeVolumes(t.Context(), &awsec2.DescribeVolumesInput{Filters: filters})
	if err != nil {
		t.Fatalf("describe volumes: %v", err)
	}
	var got []string
	for _, v := range out.Volumes {
		got = append(got, aws.ToString(v.VolumeId))
	}
	return got
}

func TestDeletedVolumeListedUntilForgotten(t *testing.T) {
	s := ec2.New(ec2.WithSettleAfter(-1), ec2.WithDeletedVolumesVisible(-1))
	c := newClient(t, s)
	ctx := t.Context()
	created, err := c.CreateVolume(ctx, &awsec2.CreateVolumeInput{
		AvailabilityZone: aws.String(region + "a"), Size: aws.Int32(10), TagSpecifications: tagSpec(types.ResourceTypeVolume, "session", "s1"),
	})
	if err != nil {
		t.Fatal(err)
	}
	vol := aws.ToString(created.VolumeId)
	s.Settle()

	if _, err := c.DeleteVolume(ctx, &awsec2.DeleteVolumeInput{VolumeId: aws.String(vol)}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	for range 3 {
		if got := describeVolume(t, c, vol); got.State != types.VolumeStateDeleting {
			t.Fatalf("volume while deleting = %s", got.State)
		}
	}
	_, err = c.DeleteVolume(ctx, &awsec2.DeleteVolumeInput{VolumeId: aws.String(vol)})
	wantCode(t, "delete a deleting volume", err, "IncorrectState")
	if got := volumeIDs(t, c, filter("status", "deleting"), filter("tag:session", "s1")); !slices.Equal(got, []string{vol}) {
		t.Errorf("volumes deleting with tag session=s1 = %v", got)
	}

	s.Settle()
	if got := describeVolume(t, c, vol); got.State != types.VolumeStateDeleted || tags(got.Tags)["session"] != "s1" {
		t.Fatalf("volume after Settle = %s %v, want deleted with its tags", got.State, tags(got.Tags))
	}
	if got := volumeIDs(t, c, filter("status", "deleted")); !slices.Equal(got, []string{vol}) {
		t.Errorf("deleted volumes = %v", got)
	}
	for name, call := range map[string]func() error{
		"delete it again": func() error {
			_, err := c.DeleteVolume(ctx, &awsec2.DeleteVolumeInput{VolumeId: aws.String(vol)})
			return err
		},
		"tag it": func() error {
			_, err := c.CreateTags(ctx, &awsec2.CreateTagsInput{Resources: []string{vol}, Tags: []types.Tag{{Key: aws.String("k"), Value: aws.String("v")}}})
			return err
		},
		"snapshot it": func() error {
			_, err := c.CreateSnapshot(ctx, &awsec2.CreateSnapshotInput{VolumeId: aws.String(vol)})
			return err
		},
		"copy it": func() error {
			_, err := c.CopyVolumes(ctx, &awsec2.CopyVolumesInput{SourceVolumeId: aws.String(vol)})
			return err
		},
	} {
		wantCode(t, name+" once deleted", call(), "InvalidVolume.NotFound")
	}

	if err := s.ForgetVolume(region, vol); err != nil {
		t.Fatalf("ForgetVolume: %v", err)
	}
	_, err = c.DescribeVolumes(ctx, &awsec2.DescribeVolumesInput{VolumeIds: []string{vol}})
	wantCode(t, "describe a forgotten volume", err, "InvalidVolume.NotFound")
	if err := s.ForgetVolume(region, createVolume(t, c, 1)); err == nil {
		t.Error("ForgetVolume forgot a volume that is not deleted")
	}
}

func TestDeletedVolumeIsGone(t *testing.T) {
	s := ec2.New()
	c := newClient(t, s)
	ctx := t.Context()
	vol, kept := createVolume(t, c, 10), createVolume(t, c, 10)
	describeVolume(t, c, vol)
	if _, err := c.DeleteVolume(ctx, &awsec2.DeleteVolumeInput{VolumeId: aws.String(vol)}); err != nil {
		t.Fatal(err)
	}
	if got := s.Volumes(); len(got) != 1 || got[0].VolumeID != kept {
		t.Fatalf("Volumes() after the delete = %+v, want only %s", got, kept)
	}
	_, err := c.DescribeVolumes(ctx, &awsec2.DescribeVolumesInput{VolumeIds: []string{vol}})
	wantCode(t, "describe a deleted volume", err, "InvalidVolume.NotFound")
	if got := volumeIDs(t, c); !slices.Equal(got, []string{kept}) {
		t.Errorf("volumes = %v, want only %s", got, kept)
	}
	waiter := awsec2.NewVolumeDeletedWaiter(c, func(o *awsec2.VolumeDeletedWaiterOptions) {
		o.MinDelay, o.MaxDelay = time.Millisecond, 5*time.Millisecond
	})
	if err := waiter.Wait(ctx, &awsec2.DescribeVolumesInput{VolumeIds: []string{vol}}, 5*time.Second); err != nil {
		t.Fatalf("waiting for deletion: %v", err)
	}
	if err := s.ForgetVolume(region, vol); !errors.Is(err, ec2.ErrNotFound) {
		t.Errorf("ForgetVolume of a volume already gone = %v, want ErrNotFound", err)
	}

	seeded, err := s.PutVolume(region, ec2.Volume{State: "deleted"})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if got := describeVolume(t, c, seeded.VolumeID); got.State != types.VolumeStateDeleted {
			t.Fatalf("seeded deleted volume = %s", got.State)
		}
	}
	if err := s.ForgetVolume(region, seeded.VolumeID); err != nil {
		t.Fatalf("ForgetVolume of a seeded deleted volume: %v", err)
	}
	_, err = c.DescribeVolumes(ctx, &awsec2.DescribeVolumesInput{VolumeIds: []string{seeded.VolumeID}})
	wantCode(t, "describe a forgotten seeded volume", err, "InvalidVolume.NotFound")
}

func TestHeldDeleteEndsWithTheVolumeGone(t *testing.T) {
	s := ec2.New(ec2.WithSettleAfter(1))
	c := newClient(t, s)
	ctx := t.Context()
	vol := createVolume(t, c, 10)
	s.Settle()
	if _, err := c.DeleteVolume(ctx, &awsec2.DeleteVolumeInput{VolumeId: aws.String(vol)}); err != nil {
		t.Fatal(err)
	}
	if got := s.Volumes(); len(got) != 1 || got[0].State != "deleting" {
		t.Fatalf("Volumes() while the delete is held = %+v", got)
	}
	if got := describeVolume(t, c, vol); got.State != types.VolumeStateDeleting {
		t.Fatalf("volume while deleting = %s", got.State)
	}
	_, err := c.DescribeVolumes(ctx, &awsec2.DescribeVolumesInput{VolumeIds: []string{vol}})
	wantCode(t, "describe the volume as its delete completes", err, "InvalidVolume.NotFound")

	s = ec2.New(ec2.WithSettleAfter(-1))
	c = newClient(t, s)
	vol = createVolume(t, c, 10)
	s.Settle()
	if _, err := c.DeleteVolume(ctx, &awsec2.DeleteVolumeInput{VolumeId: aws.String(vol)}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if got := describeVolume(t, c, vol); got.State != types.VolumeStateDeleting {
			t.Fatalf("volume while deleting = %s", got.State)
		}
	}
	s.Settle()
	_, err = c.DescribeVolumes(ctx, &awsec2.DescribeVolumesInput{VolumeIds: []string{vol}})
	wantCode(t, "describe the volume after Settle", err, "InvalidVolume.NotFound")
	if got := s.Volumes(); len(got) != 0 {
		t.Errorf("Volumes() after Settle = %+v, want none", got)
	}
}

func TestDeletedVolumesVisibleForSomeReads(t *testing.T) {
	s := ec2.New(ec2.WithDeletedVolumesVisible(2))
	c := newClient(t, s)
	ctx := t.Context()
	vol, other := createVolume(t, c, 10), createVolume(t, c, 10)
	describeVolume(t, c, vol)
	if _, err := c.DeleteVolume(ctx, &awsec2.DeleteVolumeInput{VolumeId: aws.String(vol)}); err != nil {
		t.Fatal(err)
	}
	describeVolume(t, c, other)
	if got := describeVolume(t, c, vol); got.State != types.VolumeStateDeleted {
		t.Fatalf("first read = %s, want deleted", got.State)
	}
	if got := volumeIDs(t, c, filter("status", "deleted")); !slices.Equal(got, []string{vol}) {
		t.Fatalf("second read, a listing = %v, want %s", got, vol)
	}
	_, err := c.DescribeVolumes(ctx, &awsec2.DescribeVolumesInput{VolumeIds: []string{vol}})
	wantCode(t, "a third read", err, "InvalidVolume.NotFound")
	if got := s.Volumes(); len(got) != 1 || got[0].VolumeID != other {
		t.Errorf("Volumes() = %+v, want only %s", got, other)
	}

	s = ec2.New(ec2.WithSettleAfter(1), ec2.WithDeletedVolumesVisible(1))
	c = newClient(t, s)
	vol = createVolume(t, c, 10)
	s.Settle()
	if _, err := c.DeleteVolume(ctx, &awsec2.DeleteVolumeInput{VolumeId: aws.String(vol)}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []types.VolumeState{types.VolumeStateDeleting, types.VolumeStateDeleted} {
		if got := describeVolume(t, c, vol); got.State != want {
			t.Fatalf("volume = %s, want %s", got.State, want)
		}
	}
	_, err = c.DescribeVolumes(ctx, &awsec2.DescribeVolumesInput{VolumeIds: []string{vol}})
	wantCode(t, "the read after the one that saw it deleted", err, "InvalidVolume.NotFound")
}

func TestDeleteOnTerminationReclaimsTheVolume(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    []ec2.Option
		visible bool
	}{
		{"by default", nil, false},
		{"kept visible for one read", []ec2.Option{ec2.WithDeletedVolumesVisible(1)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := ec2.New(tc.opts...)
			c := newClient(t, s)
			id := aws.ToString(run(t, c, runInput(putImage(t, s, ec2.Image{})))[0].InstanceId)
			root := aws.ToString(describeInstance(t, c, id).BlockDeviceMappings[0].Ebs.VolumeId)
			if _, err := c.TerminateInstances(t.Context(), &awsec2.TerminateInstancesInput{InstanceIds: []string{id}}); err != nil {
				t.Fatal(err)
			}
			describeInstance(t, c, id)
			if tc.visible {
				if got := describeVolume(t, c, root); got.State != types.VolumeStateDeleted || len(got.Attachments) != 0 {
					t.Fatalf("root volume after termination = %s %+v, want deleted and detached", got.State, got.Attachments)
				}
			}
			_, err := c.DescribeVolumes(t.Context(), &awsec2.DescribeVolumesInput{VolumeIds: []string{root}})
			wantCode(t, "describe the reclaimed root volume", err, "InvalidVolume.NotFound")
			if got := s.Volumes(); len(got) != 0 {
				t.Errorf("Volumes() = %+v, want none", got)
			}
		})
	}
}

func TestVolumeCreateFailsIntoError(t *testing.T) {
	faults := fault.New()
	s := ec2.New(ec2.WithFaults(faults), ec2.WithSettleAfter(-1))
	c := newClient(t, s)
	ctx := t.Context()
	faults.Add(fault.Rule{Method: "ec2.CreateVolume", Nth: 1, Fault: fault.FailOperation(http.StatusInternalServerError)})

	created, err := c.CreateVolume(ctx, &awsec2.CreateVolumeInput{
		AvailabilityZone: aws.String(region + "a"), Size: aws.Int32(10), TagSpecifications: tagSpec(types.ResourceTypeVolume, "session", "s1"),
	})
	if err != nil || created.State != types.VolumeStateCreating {
		t.Fatalf("a create that will fail = %+v, %v; want it accepted and creating", created, err)
	}
	failed := aws.ToString(created.VolumeId)
	good := createVolume(t, c, 10)
	s.Settle()

	if got := describeVolume(t, c, failed); got.State != types.VolumeStateError {
		t.Fatalf("failed volume = %s, want error", got.State)
	}
	for _, tc := range []struct {
		filters []types.Filter
		want    []string
	}{
		{[]types.Filter{filter("status", "error")}, []string{failed}},
		{[]types.Filter{filter("status", "creating", "available", "in-use", "error")}, []string{failed, good}},
		{[]types.Filter{filter("status", "error"), filter("tag:session", "s1")}, []string{failed}},
		{[]types.Filter{filter("status", "available")}, []string{good}},
	} {
		got := volumeIDs(t, c, tc.filters...)
		slices.Sort(got)
		want := slices.Sorted(slices.Values(tc.want))
		if !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", describe(tc.filters), got, want)
		}
	}
	id := ids(run(t, c, runInput(putImage(t, s, ec2.Image{}))))[0]
	s.Settle()
	_, err = c.AttachVolume(ctx, &awsec2.AttachVolumeInput{Device: aws.String("/dev/sdf"), InstanceId: aws.String(id), VolumeId: aws.String(failed)})
	wantCode(t, "attach a volume in error", err, "IncorrectState")
	if _, err := c.DeleteVolume(ctx, &awsec2.DeleteVolumeInput{VolumeId: aws.String(failed)}); err != nil {
		t.Errorf("delete a volume in error: %v", err)
	}
	if injected := faults.Injected(); len(injected) != 1 || injected[0].Call.Resource != region+"/"+failed {
		t.Errorf("injected = %v", injected)
	}
}

func TestCopyVolumes(t *testing.T) {
	s := ec2.New()
	c := newClient(t, s)
	ctx := t.Context()
	created, err := c.CreateVolume(ctx, &awsec2.CreateVolumeInput{
		AvailabilityZone: aws.String(region + "b"), Size: aws.Int32(20), VolumeType: types.VolumeTypeGp3, Encrypted: aws.Bool(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	source := aws.ToString(created.VolumeId)
	describeVolume(t, c, source)

	out, err := c.CopyVolumes(ctx, &awsec2.CopyVolumesInput{
		SourceVolumeId: aws.String(source), TagSpecifications: tagSpec(types.ResourceTypeVolume, "copy", "yes"), ClientToken: aws.String("copy-1"),
	})
	if err != nil || len(out.Volumes) != 1 {
		t.Fatalf("copy volumes = %+v, %v", out, err)
	}
	copied := out.Volumes[0]
	id := aws.ToString(copied.VolumeId)
	if id == source || aws.ToString(copied.SourceVolumeId) != source || aws.ToInt32(copied.Size) != 20 || copied.State != types.VolumeStateCreating ||
		aws.ToString(copied.AvailabilityZone) != region+"b" || !aws.ToBool(copied.Encrypted) || copied.VolumeType != types.VolumeTypeGp2 ||
		tags(copied.Tags)["copy"] != "yes" {
		t.Fatalf("copy = %+v", copied)
	}
	if got := describeVolume(t, c, id); aws.ToString(got.SourceVolumeId) != source || got.State != types.VolumeStateAvailable {
		t.Errorf("described copy = source %q state %s", aws.ToString(got.SourceVolumeId), got.State)
	}
	if got := describeVolume(t, c, source); got.SourceVolumeId != nil {
		t.Errorf("the source reports a source volume %q", aws.ToString(got.SourceVolumeId))
	}
	again, err := c.CopyVolumes(ctx, &awsec2.CopyVolumesInput{
		SourceVolumeId: aws.String(source), TagSpecifications: tagSpec(types.ResourceTypeVolume, "copy", "yes"), ClientToken: aws.String("copy-1"),
	})
	if err != nil || aws.ToString(again.Volumes[0].VolumeId) != id {
		t.Errorf("repeating the token = %+v, %v; want the first copy", again, err)
	}

	bigger, err := c.CopyVolumes(ctx, &awsec2.CopyVolumesInput{SourceVolumeId: aws.String(source), Size: aws.Int32(50), VolumeType: types.VolumeTypeGp3})
	if err != nil || aws.ToInt32(bigger.Volumes[0].Size) != 50 || bigger.Volumes[0].VolumeType != types.VolumeTypeGp3 {
		t.Errorf("a larger gp3 copy = %+v, %v", bigger, err)
	}
	for _, tc := range []struct {
		name string
		in   *awsec2.CopyVolumesInput
		code string
	}{
		{"a smaller copy", &awsec2.CopyVolumesInput{SourceVolumeId: aws.String(source), Size: aws.Int32(10)}, "InvalidParameterValue"},
		{"an unknown source", &awsec2.CopyVolumesInput{SourceVolumeId: aws.String("vol-0000000000000dead")}, "InvalidVolume.NotFound"},
		{"throughput on gp2", &awsec2.CopyVolumesInput{SourceVolumeId: aws.String(source), Throughput: aws.Int32(200)}, "InvalidParameterCombination"},
		{"the token with other parameters", &awsec2.CopyVolumesInput{SourceVolumeId: aws.String(source), Size: aws.Int32(30), ClientToken: aws.String("copy-1")}, "IdempotentParameterMismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.CopyVolumes(t.Context(), tc.in)
			wantCode(t, "copy", err, tc.code)
		})
	}
	if got := len(s.Volumes()); got != 3 {
		t.Errorf("%d volumes, want the source and two copies", got)
	}

	seeded, err := s.PutVolume(region, ec2.Volume{SourceVolumeID: source, Size: 20, State: "error"})
	if err != nil {
		t.Fatal(err)
	}
	if got := describeVolume(t, c, seeded.VolumeID); aws.ToString(got.SourceVolumeId) != source || got.State != types.VolumeStateError {
		t.Errorf("seeded copy = source %q state %s", aws.ToString(got.SourceVolumeId), got.State)
	}
	if _, err := s.PutVolume(region, ec2.Volume{State: "in-use"}); err == nil {
		t.Error("PutVolume stored an in-use volume it cannot attach")
	}
}

func TestCopyVolumesFailsIntoErrorAndNeedsItsPermission(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "ec2.CopyVolumes", Fault: fault.FailOperation(http.StatusInternalServerError)})
	s := ec2.New(ec2.WithFaults(faults))
	c := newClient(t, s)
	source := createVolume(t, c, 10)
	describeVolume(t, c, source)
	out, err := c.CopyVolumes(t.Context(), &awsec2.CopyVolumesInput{SourceVolumeId: aws.String(source)})
	if err != nil {
		t.Fatalf("a copy that will fail = %v, want it accepted", err)
	}
	if got := describeVolume(t, c, aws.ToString(out.Volumes[0].VolumeId)); got.State != types.VolumeStateError {
		t.Errorf("failed copy = %s, want error", got.State)
	}

	policy := access.Allow("ec2:CreateVolume", "ec2:DescribeVolumes", "ec2:CopyVolumes")
	s = ec2.New(ec2.WithPolicy(policy))
	c = newClient(t, s)
	source = createVolume(t, c, 10)
	_, err = c.CopyVolumes(t.Context(), &awsec2.CopyVolumesInput{
		SourceVolumeId: aws.String(source), TagSpecifications: tagSpec(types.ResourceTypeVolume, "k", "v"),
	})
	if sdkerr.AWSCode(err) != "UnauthorizedOperation" || !strings.Contains(err.Error(), "ec2:CreateTags") {
		t.Errorf("a tagged copy without ec2:CreateTags = %v", err)
	}
}

func TestSnapshotFailsIntoError(t *testing.T) {
	failure := fault.FailOperation(http.StatusInternalServerError).WithMessage("The KMS key for the snapshot is disabled.")
	faults := fault.New().Add(fault.Rule{Method: "ec2.CreateSnapshot", Nth: 1, Fault: failure})
	s := ec2.New(ec2.WithFaults(faults), ec2.WithSettleAfter(-1))
	c := newClient(t, s)
	ctx := t.Context()
	vol := createVolume(t, c, 10)
	s.Settle()

	created, err := c.CreateSnapshot(ctx, &awsec2.CreateSnapshotInput{VolumeId: aws.String(vol)})
	if err != nil || created.State != types.SnapshotStatePending {
		t.Fatalf("a snapshot that will fail = %+v, %v; want it accepted and pending", created, err)
	}
	failed := aws.ToString(created.SnapshotId)
	good := createSnapshot(t, c, vol)
	s.Settle()

	out, err := c.DescribeSnapshots(ctx, &awsec2.DescribeSnapshotsInput{SnapshotIds: []string{failed}})
	if err != nil || len(out.Snapshots) != 1 {
		t.Fatalf("describe the failed snapshot = %+v, %v", out, err)
	}
	if snap := out.Snapshots[0]; snap.State != types.SnapshotStateError || aws.ToString(snap.StateMessage) != "The KMS key for the snapshot is disabled." {
		t.Fatalf("failed snapshot = %s %q", snap.State, aws.ToString(snap.StateMessage))
	}
	if got, err := describeSnapshots(t, c, &awsec2.DescribeSnapshotsInput{Filters: []types.Filter{filter("status", "error")}}); err != nil || !slices.Equal(got, []string{failed}) {
		t.Errorf("snapshots in error = %v, %v", got, err)
	}
	if got, err := describeSnapshots(t, c, &awsec2.DescribeSnapshotsInput{Filters: []types.Filter{filter("status", "completed")}}); err != nil || !slices.Equal(got, []string{good}) {
		t.Errorf("completed snapshots = %v, %v", got, err)
	}
	if out, _ := c.DescribeSnapshots(ctx, &awsec2.DescribeSnapshotsInput{SnapshotIds: []string{good}}); out.Snapshots[0].StateMessage != nil {
		t.Errorf("a completed snapshot has the state message %q", aws.ToString(out.Snapshots[0].StateMessage))
	}
	_, err = c.CopySnapshot(ctx, &awsec2.CopySnapshotInput{SourceRegion: aws.String(region), SourceSnapshotId: aws.String(failed)})
	wantCode(t, "copy a snapshot in error", err, "IncorrectState")

	seeded, err := s.PutSnapshot(region, ec2.Snapshot{VolumeID: vol, State: "error", StateMessage: "seeded failure"})
	if err != nil {
		t.Fatal(err)
	}
	out, err = c.DescribeSnapshots(ctx, &awsec2.DescribeSnapshotsInput{SnapshotIds: []string{seeded.SnapshotID}})
	if err != nil || out.Snapshots[0].State != types.SnapshotStateError || aws.ToString(out.Snapshots[0].StateMessage) != "seeded failure" {
		t.Errorf("seeded snapshot = %+v, %v", out, err)
	}
	if _, err := s.PutSnapshot(region, ec2.Snapshot{StateMessage: "only for errors"}); err == nil {
		t.Error("PutSnapshot stored a state message on a completed snapshot")
	}
}

func TestSnapshotWithReservedTags(t *testing.T) {
	s := ec2.New()
	c := newClient(t, s)
	ctx := t.Context()
	vol := createVolume(t, c, 10)
	seeded := map[string]string{
		"aws:backup:source-resource":  "arn:aws:ec2:us-east-1::volume/" + vol,
		"aws:dlm:lifecycle-policy-id": "policy-0123456789abcdef0",
		"Name":                        "nightly",
	}
	snap, err := s.PutSnapshot(region, ec2.Snapshot{VolumeID: vol, Tags: seeded})
	if err != nil {
		t.Fatalf("PutSnapshot with reserved tags: %v", err)
	}
	id := snap.SnapshotID
	other := createSnapshot(t, c, vol, "Name", "manual")

	for _, tc := range []struct {
		filters []types.Filter
		want    []string
	}{
		{[]types.Filter{filter("tag:aws:backup:source-resource", "*"+vol)}, []string{id}},
		{[]types.Filter{filter("tag-key", "aws:dlm:lifecycle-policy-id")}, []string{id}},
		{[]types.Filter{filter("tag:Name", "*")}, []string{id, other}},
	} {
		got, err := describeSnapshots(t, c, &awsec2.DescribeSnapshotsInput{Filters: tc.filters})
		slices.Sort(got)
		if want := slices.Sorted(slices.Values(tc.want)); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s = %v, %v; want %v", describe(tc.filters), got, err, want)
		}
	}

	described, err := c.DescribeTags(ctx, &awsec2.DescribeTagsInput{Filters: []types.Filter{filter("resource-id", id)}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, d := range described.Tags {
		if d.ResourceType != types.ResourceTypeSnapshot || aws.ToString(d.ResourceId) != id {
			t.Errorf("tag description = %+v", d)
		}
		got[aws.ToString(d.Key)] = aws.ToString(d.Value)
	}
	if !maps.Equal(got, seeded) {
		t.Errorf("DescribeTags for the snapshot = %v, want %v", got, seeded)
	}

	change := func(t *testing.T, name string, call func() error) {
		t.Helper()
		if err := call(); sdkerr.AWSCode(err) != "InvalidParameterValue" || !strings.Contains(err.Error(), "aws:") {
			t.Errorf("%s = %v, want InvalidParameterValue for the reserved prefix", name, err)
		}
	}
	change(t, "set a reserved tag", func() error {
		_, err := c.CreateTags(ctx, &awsec2.CreateTagsInput{Resources: []string{id}, Tags: []types.Tag{{Key: aws.String("aws:backup:source-resource"), Value: aws.String("x")}}})
		return err
	})
	change(t, "delete a reserved tag", func() error {
		_, err := c.DeleteTags(ctx, &awsec2.DeleteTagsInput{Resources: []string{id}, Tags: []types.Tag{{Key: aws.String("aws:dlm:lifecycle-policy-id")}}})
		return err
	})
	change(t, "tag a new snapshot with a reserved key", func() error {
		_, err := c.CreateSnapshot(ctx, &awsec2.CreateSnapshotInput{VolumeId: aws.String(vol), TagSpecifications: tagSpec(types.ResourceTypeSnapshot, "aws:backup:x", "y")})
		return err
	})

	user := make([]types.Tag, 0, 49)
	for i := range 49 {
		user = append(user, types.Tag{Key: aws.String("k" + strconv.Itoa(i)), Value: aws.String("v")})
	}
	if _, err := c.CreateTags(ctx, &awsec2.CreateTagsInput{Resources: []string{id}, Tags: user}); err != nil {
		t.Fatalf("fill the snapshot to 50 tags of its own beside the reserved ones: %v", err)
	}
	if _, err := c.DeleteTags(ctx, &awsec2.DeleteTagsInput{Resources: []string{id}}); err != nil {
		t.Fatalf("delete every tag: %v", err)
	}
	stored := s.Snapshots()
	i := slices.IndexFunc(stored, func(snap ec2.Snapshot) bool { return snap.SnapshotID == id })
	want := map[string]string{"aws:backup:source-resource": seeded["aws:backup:source-resource"], "aws:dlm:lifecycle-policy-id": seeded["aws:dlm:lifecycle-policy-id"]}
	if !maps.Equal(stored[i].Tags, want) {
		t.Errorf("tags after deleting every tag = %v, want only the reserved ones %v", stored[i].Tags, want)
	}
}

func TestDescribeTags(t *testing.T) {
	s := ec2.New()
	c := newClient(t, s)
	ctx := t.Context()
	vpc := createVPC(t, c, "10.0.0.0/16", "env", "prod", "Name", "net")
	sub := createSubnet(t, c, vpc, "10.0.0.0/24", "", "env", "prod")
	vol := createVolume(t, c, 1)
	if _, err := c.CreateTags(ctx, &awsec2.CreateTagsInput{Resources: []string{vol}, Tags: []types.Tag{{Key: aws.String("env"), Value: aws.String("dev")}}}); err != nil {
		t.Fatal(err)
	}
	inst := ids(run(t, c, runInput(putImage(t, s, ec2.Image{}), "env", "prod", "role", "web")))[0]

	for _, tc := range []struct {
		filters []types.Filter
		want    []string
	}{
		{nil, []string{inst + "/env", inst + "/role", sub + "/env", vol + "/env", vpc + "/Name", vpc + "/env"}},
		{[]types.Filter{filter("key", "env"), filter("value", "prod")}, []string{inst + "/env", sub + "/env", vpc + "/env"}},
		{[]types.Filter{filter("resource-type", "vpc", "subnet")}, []string{sub + "/env", vpc + "/Name", vpc + "/env"}},
		{[]types.Filter{filter("resource-id", inst)}, []string{inst + "/env", inst + "/role"}},
		{[]types.Filter{filter("tag:role", "web")}, []string{inst + "/env", inst + "/role"}},
		{[]types.Filter{filter("key", "r*")}, []string{inst + "/role"}},
	} {
		out, err := c.DescribeTags(ctx, &awsec2.DescribeTagsInput{Filters: tc.filters})
		if err != nil {
			t.Fatalf("%s: %v", describe(tc.filters), err)
		}
		var got []string
		for _, d := range out.Tags {
			got = append(got, aws.ToString(d.ResourceId)+"/"+aws.ToString(d.Key))
		}
		if want := slices.Sorted(slices.Values(tc.want)); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", describe(tc.filters), got, want)
		}
	}
	out, err := c.DescribeTags(ctx, &awsec2.DescribeTagsInput{Filters: []types.Filter{filter("resource-id", vol)}})
	if err != nil || len(out.Tags) != 1 || out.Tags[0].ResourceType != types.ResourceTypeVolume || aws.ToString(out.Tags[0].Value) != "dev" {
		t.Errorf("volume tags = %+v, %v", out, err)
	}

	pages := awsec2.NewDescribeTagsPaginator(c, &awsec2.DescribeTagsInput{MaxResults: aws.Int32(5)})
	var seen []string
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range page.Tags {
			seen = append(seen, aws.ToString(d.ResourceId)+"/"+aws.ToString(d.Key))
		}
	}
	if len(seen) != 6 || !slices.IsSorted(seen) {
		t.Errorf("paged through %v, want all six tags once", seen)
	}
	_, err = c.DescribeTags(ctx, &awsec2.DescribeTagsInput{Filters: []types.Filter{filter("tag-key", "env")}})
	wantCode(t, "a filter DescribeTags does not take", err, "InvalidParameterValue")

	policy := access.Allow("ec2:DescribeVolumes")
	_, err = newClient(t, ec2.New(ec2.WithPolicy(policy))).DescribeTags(ctx, &awsec2.DescribeTagsInput{})
	if sdkerr.AWSCode(err) != "UnauthorizedOperation" || !strings.Contains(err.Error(), "ec2:DescribeTags") {
		t.Errorf("describe tags without ec2:DescribeTags = %v", err)
	}
}
