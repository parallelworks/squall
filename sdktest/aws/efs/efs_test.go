package efs_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awsefs "github.com/aws/aws-sdk-go-v2/service/efs"
	"github.com/aws/aws-sdk-go-v2/service/efs/types"

	"github.com/parallelworks/squall/aws/efs"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
	"github.com/parallelworks/squall/sdktest/internal/sdkhttp"
)

const region = "us-east-1"

// newClient returns a client for s in region that does not retry, so each call is one request.
func newClient(t *testing.T, s *efs.Server, region string) *awsefs.Client {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return awsefs.New(awsefs.Options{
		Region:           region,
		BaseEndpoint:     aws.String(srv.URL),
		Credentials:      credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
		HTTPClient:       sdkhttp.CopyBodies(awshttp.NewBuildableClient()),
		RetryMaxAttempts: 1,
	})
}

// newServer returns a server whose VPC vpc-1 has subnets in us-east-1a (two of them), us-east-1b and us-east-1d, and whose VPC vpc-2 has one in us-east-1c.
func newServer(t *testing.T, opts ...efs.Option) *efs.Server {
	t.Helper()
	s := efs.New(opts...)
	for _, sub := range []efs.Subnet{
		{SubnetID: "subnet-a", VPCID: "vpc-1", CIDRBlock: "10.0.0.0/24", AvailabilityZone: "us-east-1a", AvailabilityZoneID: "use1-az1"},
		{SubnetID: "subnet-a2", VPCID: "vpc-1", CIDRBlock: "10.0.2.0/24", AvailabilityZone: "us-east-1a", AvailabilityZoneID: "use1-az1"},
		{SubnetID: "subnet-b", VPCID: "vpc-1", CIDRBlock: "10.0.1.0/24", AvailabilityZone: "us-east-1b", AvailabilityZoneID: "use1-az2"},
		{SubnetID: "subnet-c", VPCID: "vpc-2", CIDRBlock: "10.1.0.0/24", AvailabilityZone: "us-east-1c", AvailabilityZoneID: "use1-az3"},
		{SubnetID: "subnet-d", VPCID: "vpc-1", CIDRBlock: "10.0.3.0/24", AvailabilityZone: "us-east-1d", AvailabilityZoneID: "use1-az4"},
	} {
		if err := s.PutSubnet(region, sub); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func createFileSystem(t *testing.T, c *awsefs.Client, token string) string {
	t.Helper()
	out, err := c.CreateFileSystem(t.Context(), &awsefs.CreateFileSystemInput{CreationToken: aws.String(token)})
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	return aws.ToString(out.FileSystemId)
}

func describeFileSystem(t *testing.T, c *awsefs.Client, id string) types.FileSystemDescription {
	t.Helper()
	out, err := c.DescribeFileSystems(t.Context(), &awsefs.DescribeFileSystemsInput{FileSystemId: aws.String(id)})
	if err != nil {
		t.Fatalf("describe %s: %v", id, err)
	}
	if len(out.FileSystems) != 1 {
		t.Fatalf("describe %s = %+v", id, out.FileSystems)
	}
	return out.FileSystems[0]
}

// byToken returns the IDs of the file systems DescribeFileSystems finds by token.
func byToken(t *testing.T, c *awsefs.Client, token string) []string {
	t.Helper()
	out, err := c.DescribeFileSystems(t.Context(), &awsefs.DescribeFileSystemsInput{CreationToken: aws.String(token)})
	if err != nil {
		t.Fatalf("describe by token %s: %v", token, err)
	}
	var ids []string
	for _, fs := range out.FileSystems {
		ids = append(ids, aws.ToString(fs.FileSystemId))
	}
	return ids
}

// availableFileSystem creates a file system and describes it, which makes it available.
func availableFileSystem(t *testing.T, c *awsefs.Client, token string) string {
	t.Helper()
	id := createFileSystem(t, c, token)
	if fs := describeFileSystem(t, c, id); fs.LifeCycleState != types.LifeCycleStateAvailable {
		t.Fatalf("file system %s is %s", id, fs.LifeCycleState)
	}
	return id
}

func createMountTarget(t *testing.T, c *awsefs.Client, fsID, subnet string) *awsefs.CreateMountTargetOutput {
	t.Helper()
	out, err := c.CreateMountTarget(t.Context(), &awsefs.CreateMountTargetInput{
		FileSystemId: aws.String(fsID), SubnetId: aws.String(subnet), SecurityGroups: []string{"sg-0123456789abcdef0"},
	})
	if err != nil {
		t.Fatalf("create mount target in %s: %v", subnet, err)
	}
	return out
}

func mountTargets(t *testing.T, c *awsefs.Client, fsID string) []types.MountTargetDescription {
	t.Helper()
	var all []types.MountTargetDescription
	p := awsefs.NewDescribeMountTargetsPaginator(c, &awsefs.DescribeMountTargetsInput{FileSystemId: aws.String(fsID)})
	for p.HasMorePages() {
		page, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatalf("describe mount targets of %s: %v", fsID, err)
		}
		all = append(all, page.MountTargets...)
	}
	return all
}

func TestCreateFileSystemIsIdempotentByCreationToken(t *testing.T) {
	c := newClient(t, newServer(t), region)
	in := &awsefs.CreateFileSystemInput{
		CreationToken:                aws.String("token-1"),
		PerformanceMode:              types.PerformanceModeGeneralPurpose,
		ThroughputMode:               types.ThroughputModeProvisioned,
		ProvisionedThroughputInMibps: aws.Float64(64),
		Encrypted:                    aws.Bool(true),
		Tags:                         []types.Tag{{Key: aws.String("Name"), Value: aws.String("scratch")}, {Key: aws.String("Owner"), Value: aws.String("team-a")}},
	}
	out, err := c.CreateFileSystem(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	id := aws.ToString(out.FileSystemId)
	if out.LifeCycleState != types.LifeCycleStateCreating || out.ThroughputMode != types.ThroughputModeProvisioned ||
		aws.ToFloat64(out.ProvisionedThroughputInMibps) != 64 || !aws.ToBool(out.Encrypted) || aws.ToString(out.KmsKeyId) == "" ||
		aws.ToString(out.Name) != "scratch" || aws.ToString(out.OwnerId) != "123456789012" || out.CreationTime == nil || out.CreationTime.IsZero() ||
		aws.ToString(out.FileSystemArn) != "arn:aws:elasticfilesystem:us-east-1:123456789012:file-system/"+id ||
		out.SizeInBytes == nil || out.SizeInBytes.Value == 0 || len(out.Tags) != 2 || aws.ToString(out.CreationToken) != "token-1" {
		t.Fatalf("create = %+v", out)
	}

	in.ThroughputMode, in.ProvisionedThroughputInMibps = types.ThroughputModeElastic, nil
	_, err = c.CreateFileSystem(t.Context(), in)
	exists, ok := errors.AsType[*types.FileSystemAlreadyExists](err)
	if !ok || aws.ToString(exists.FileSystemId) != id || sdkerr.AWSStatus(err) != http.StatusConflict {
		t.Fatalf("create again = %v, want 409 FileSystemAlreadyExists naming %s", err, id)
	}

	for range 2 {
		if _, err := c.CreateFileSystem(t.Context(), &awsefs.CreateFileSystemInput{}); err != nil {
			t.Fatalf("create with the SDK's token: %v", err)
		}
	}
	all, err := c.DescribeFileSystems(t.Context(), &awsefs.DescribeFileSystemsInput{})
	if err != nil || len(all.FileSystems) != 3 {
		t.Fatalf("describe all = %+v, %v; want the SDK to fill in a fresh token each time", all, err)
	}
}

func TestDescribeFileSystems(t *testing.T) {
	c := newClient(t, newServer(t), region)
	var ids []string
	for _, token := range []string{"t1", "t2", "t3", "t4", "t5"} {
		ids = append(ids, createFileSystem(t, c, token))
	}

	byToken, err := c.DescribeFileSystems(t.Context(), &awsefs.DescribeFileSystemsInput{CreationToken: aws.String("t3")})
	if err != nil || len(byToken.FileSystems) != 1 || aws.ToString(byToken.FileSystems[0].FileSystemId) != ids[2] ||
		byToken.FileSystems[0].LifeCycleState != types.LifeCycleStateAvailable {
		t.Fatalf("describe by token = %+v, %v", byToken, err)
	}
	none, err := c.DescribeFileSystems(t.Context(), &awsefs.DescribeFileSystemsInput{CreationToken: aws.String("t9")})
	if err != nil || len(none.FileSystems) != 0 {
		t.Fatalf("describe by an unused token = %+v, %v, want none", none, err)
	}
	_, err = c.DescribeFileSystems(t.Context(), &awsefs.DescribeFileSystemsInput{FileSystemId: aws.String("fs-0123456789abcdef0")})
	if _, ok := errors.AsType[*types.FileSystemNotFound](err); !ok || sdkerr.AWSStatus(err) != http.StatusNotFound {
		t.Fatalf("describe missing = %v, want 404 FileSystemNotFound", err)
	}
	arn := "arn:aws:elasticfilesystem:us-east-1:123456789012:file-system/" + ids[0]
	if fs := describeFileSystem(t, c, arn); aws.ToString(fs.FileSystemId) != ids[0] {
		t.Fatalf("describe by ARN = %+v", fs)
	}

	var got []string
	pages := 0
	p := awsefs.NewDescribeFileSystemsPaginator(c, &awsefs.DescribeFileSystemsInput{}, func(o *awsefs.DescribeFileSystemsPaginatorOptions) { o.Limit = 2 })
	for p.HasMorePages() {
		page, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, fs := range page.FileSystems {
			got = append(got, aws.ToString(fs.FileSystemId))
		}
	}
	if pages != 3 || !slices.Equal(got, ids) {
		t.Fatalf("paged describe = %v in %d pages, want %v in 3", got, pages, ids)
	}
}

func TestMountTargets(t *testing.T) {
	c := newClient(t, newServer(t), region)
	id := availableFileSystem(t, c, "token-1")

	a := createMountTarget(t, c, id, "subnet-a")
	if a.LifeCycleState != types.LifeCycleStateCreating || aws.ToString(a.IpAddress) != "10.0.0.4" || aws.ToString(a.AvailabilityZoneName) != "us-east-1a" ||
		aws.ToString(a.AvailabilityZoneId) != "use1-az1" || aws.ToString(a.VpcId) != "vpc-1" || aws.ToString(a.NetworkInterfaceId) == "" ||
		aws.ToString(a.FileSystemId) != id || aws.ToString(a.OwnerId) != "123456789012" {
		t.Fatalf("create in subnet-a = %+v", a)
	}

	for _, tc := range []struct {
		name   string
		in     *awsefs.CreateMountTargetInput
		code   string
		status int
	}{
		{"a second in the zone", &awsefs.CreateMountTargetInput{FileSystemId: aws.String(id), SubnetId: aws.String("subnet-a2")}, "MountTargetConflict", http.StatusConflict},
		{"another VPC", &awsefs.CreateMountTargetInput{FileSystemId: aws.String(id), SubnetId: aws.String("subnet-c")}, "MountTargetConflict", http.StatusConflict},
		{"an unknown subnet", &awsefs.CreateMountTargetInput{FileSystemId: aws.String(id), SubnetId: aws.String("subnet-z")}, "SubnetNotFound", http.StatusBadRequest},
		{"an unknown file system", &awsefs.CreateMountTargetInput{FileSystemId: aws.String("fs-0123456789abcdef0"), SubnetId: aws.String("subnet-b")}, "FileSystemNotFound", http.StatusNotFound},
		{"an address in use", &awsefs.CreateMountTargetInput{FileSystemId: aws.String(availableFileSystem(t, c, "other")), SubnetId: aws.String("subnet-a"), IpAddress: aws.String("10.0.0.4")}, "IpAddressInUse", http.StatusConflict},
		{"an address EC2 keeps", &awsefs.CreateMountTargetInput{FileSystemId: aws.String(id), SubnetId: aws.String("subnet-b"), IpAddress: aws.String("10.0.1.255")}, "BadRequest", http.StatusBadRequest},
		{"six security groups", &awsefs.CreateMountTargetInput{FileSystemId: aws.String(id), SubnetId: aws.String("subnet-b"), SecurityGroups: []string{"sg-1", "sg-2", "sg-3", "sg-4", "sg-5", "sg-6"}}, "SecurityGroupLimitExceeded", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.CreateMountTarget(t.Context(), tc.in)
			if sdkerr.AWSCode(err) != tc.code || sdkerr.AWSStatus(err) != tc.status {
				t.Fatalf("create = %v, want %d %s", err, tc.status, tc.code)
			}
		})
	}
	_, err := c.CreateMountTarget(t.Context(), &awsefs.CreateMountTargetInput{FileSystemId: aws.String(id), SubnetId: aws.String("subnet-a2")})
	if _, ok := errors.AsType[*types.MountTargetConflict](err); !ok {
		t.Fatalf("second in the zone = %v, want a MountTargetConflict", err)
	}

	b := createMountTarget(t, c, id, "subnet-b")
	got := mountTargets(t, c, id)
	if len(got) != 2 || aws.ToString(got[0].MountTargetId) != aws.ToString(a.MountTargetId) || aws.ToString(got[1].SubnetId) != "subnet-b" ||
		got[0].LifeCycleState != types.LifeCycleStateAvailable || got[1].LifeCycleState != types.LifeCycleStateAvailable {
		t.Fatalf("mount targets = %+v", got)
	}
	one, err := c.DescribeMountTargets(t.Context(), &awsefs.DescribeMountTargetsInput{MountTargetId: b.MountTargetId})
	if err != nil || len(one.MountTargets) != 1 || aws.ToString(one.MountTargets[0].IpAddress) != "10.0.1.4" {
		t.Fatalf("describe by ID = %+v, %v", one, err)
	}
	if fs := describeFileSystem(t, c, id); fs.NumberOfMountTargets != 2 {
		t.Fatalf("NumberOfMountTargets = %d, want 2", fs.NumberOfMountTargets)
	}
	_, err = c.DescribeMountTargets(t.Context(), &awsefs.DescribeMountTargetsInput{MountTargetId: aws.String("fsmt-0123456789abcdef0")})
	if _, ok := errors.AsType[*types.MountTargetNotFound](err); !ok {
		t.Fatalf("describe missing = %v, want MountTargetNotFound", err)
	}
}

func TestMountTargetsInPages(t *testing.T) {
	c := newClient(t, newServer(t), region)
	id := availableFileSystem(t, c, "token-1")
	var want []string
	for _, subnet := range []string{"subnet-a", "subnet-b", "subnet-d"} {
		want = append(want, aws.ToString(createMountTarget(t, c, id, subnet).MountTargetId))
	}
	var got, zones, markers []string
	p := awsefs.NewDescribeMountTargetsPaginator(c, &awsefs.DescribeMountTargetsInput{FileSystemId: aws.String(id)},
		func(o *awsefs.DescribeMountTargetsPaginatorOptions) { o.Limit = 1 })
	for p.HasMorePages() {
		page, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(page.MountTargets) != 1 {
			t.Fatalf("page %d = %+v, want one mount target", len(got)+1, page.MountTargets)
		}
		got = append(got, aws.ToString(page.MountTargets[0].MountTargetId))
		zones = append(zones, aws.ToString(page.MountTargets[0].AvailabilityZoneName))
		markers = append(markers, aws.ToString(page.Marker))
	}
	if !slices.Equal(got, want) || !slices.Equal(zones, []string{"us-east-1a", "us-east-1b", "us-east-1d"}) {
		t.Fatalf("paged mount targets = %v in %v, want %v", got, zones, want)
	}
	if markers[0] != "" || markers[1] == "" || markers[2] == "" || markers[1] == markers[2] {
		t.Fatalf("markers = %q, want none on the first page and a distinct one on each later page", markers)
	}
}

func TestDeleteFileSystemWaitsForItsMountTargets(t *testing.T) {
	s := newServer(t, efs.WithSettleAfter(1))
	c := newClient(t, s, region)
	id := createFileSystem(t, c, "token-1")
	describeFileSystem(t, c, id)
	if fs := describeFileSystem(t, c, id); fs.LifeCycleState != types.LifeCycleStateAvailable {
		t.Fatalf("file system is %s", fs.LifeCycleState)
	}
	mt := createMountTarget(t, c, id, "subnet-a")

	_, err := c.DeleteFileSystem(t.Context(), &awsefs.DeleteFileSystemInput{FileSystemId: aws.String(id)})
	if _, ok := errors.AsType[*types.FileSystemInUse](err); !ok || sdkerr.AWSStatus(err) != http.StatusConflict {
		t.Fatalf("delete with a mount target = %v, want 409 FileSystemInUse", err)
	}
	if _, err := c.DeleteMountTarget(t.Context(), &awsefs.DeleteMountTargetInput{MountTargetId: mt.MountTargetId}); err != nil {
		t.Fatal(err)
	}
	if got := mountTargets(t, c, id); len(got) != 1 || got[0].LifeCycleState != types.LifeCycleStateDeleting {
		t.Fatalf("mount targets while deleting = %+v", got)
	}
	_, err = c.DeleteFileSystem(t.Context(), &awsefs.DeleteFileSystemInput{FileSystemId: aws.String(id)})
	if _, ok := errors.AsType[*types.FileSystemInUse](err); !ok {
		t.Fatalf("delete with a deleting mount target = %v, want FileSystemInUse", err)
	}
	if got := mountTargets(t, c, id); len(got) != 0 {
		t.Fatalf("mount targets after deleting = %+v", got)
	}
	_, err = c.DeleteMountTarget(t.Context(), &awsefs.DeleteMountTargetInput{MountTargetId: mt.MountTargetId})
	if _, ok := errors.AsType[*types.MountTargetNotFound](err); !ok {
		t.Fatalf("delete a deleted mount target = %v, want MountTargetNotFound", err)
	}

	if _, err := c.DeleteFileSystem(t.Context(), &awsefs.DeleteFileSystemInput{FileSystemId: aws.String(id)}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeleteFileSystem(t.Context(), &awsefs.DeleteFileSystemInput{FileSystemId: aws.String(id)}); err != nil {
		t.Fatalf("delete while deleting: %v", err)
	}
	if fs := describeFileSystem(t, c, id); fs.LifeCycleState != types.LifeCycleStateDeleting {
		t.Fatalf("file system is %s, want deleting", fs.LifeCycleState)
	}
	_, err = c.DescribeFileSystems(t.Context(), &awsefs.DescribeFileSystemsInput{FileSystemId: aws.String(id)})
	if _, ok := errors.AsType[*types.FileSystemNotFound](err); !ok {
		t.Fatalf("describe after deleting = %v, want FileSystemNotFound", err)
	}
	if got := byToken(t, c, "token-1"); len(got) != 0 {
		t.Fatalf("the deleted file system's token still finds %v", got)
	}
	again := createFileSystem(t, c, "token-1")
	if got := byToken(t, c, "token-1"); !slices.Equal(got, []string{again}) {
		t.Fatalf("the freed token finds %v, want the new file system %s", got, again)
	}
}

func TestLifecycleHeldUntilSettle(t *testing.T) {
	s := newServer(t, efs.WithSettleAfter(-1))
	c := newClient(t, s, region)
	id := createFileSystem(t, c, "token-1")
	if fs := describeFileSystem(t, c, id); fs.LifeCycleState != types.LifeCycleStateCreating {
		t.Fatalf("held file system is %s", fs.LifeCycleState)
	}
	_, err := c.CreateMountTarget(t.Context(), &awsefs.CreateMountTargetInput{FileSystemId: aws.String(id), SubnetId: aws.String("subnet-a")})
	if _, ok := errors.AsType[*types.IncorrectFileSystemLifeCycleState](err); !ok || sdkerr.AWSStatus(err) != http.StatusConflict {
		t.Fatalf("mount target on a creating file system = %v, want 409 IncorrectFileSystemLifeCycleState", err)
	}
	s.Settle()
	mt := createMountTarget(t, c, id, "subnet-a")
	s.Settle()
	if _, err := c.DeleteMountTarget(t.Context(), &awsefs.DeleteMountTargetInput{MountTargetId: mt.MountTargetId}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if got := mountTargets(t, c, id); len(got) != 1 || got[0].LifeCycleState != types.LifeCycleStateDeleting {
			t.Fatalf("held mount target = %+v", got)
		}
	}
	if got, ok := s.LookupMountTarget(region, aws.ToString(mt.MountTargetId)); !ok || got.LifeCycleState != "deleting" {
		t.Fatalf("LookupMountTarget = %+v, %v", got, ok)
	}
	s.Settle()
	if got := mountTargets(t, c, id); len(got) != 0 {
		t.Fatalf("mount targets after Settle = %+v", got)
	}
}

func TestFailedCreatesEndInError(t *testing.T) {
	faults := fault.New().Add(
		fault.Rule{Method: "efs.CreateFileSystem", Nth: 2, Fault: fault.FailOperation(http.StatusInternalServerError).WithMessage("capacity")},
		fault.Rule{Method: "efs.CreateMountTarget", Nth: 1, Fault: fault.FailOperation(http.StatusInternalServerError).WithMessage("no interface")},
	)
	c := newClient(t, newServer(t, efs.WithFaults(faults)), region)
	id := availableFileSystem(t, c, "token-1")
	mt := createMountTarget(t, c, id, "subnet-a")
	got := mountTargets(t, c, id)
	if len(got) != 1 || got[0].LifeCycleState != types.LifeCycleStateError || aws.ToString(got[0].StatusMessage) != "no interface" ||
		aws.ToString(got[0].MountTargetId) != aws.ToString(mt.MountTargetId) {
		t.Fatalf("failed mount target = %+v", got)
	}
	other := createFileSystem(t, c, "token-2")
	if fs := describeFileSystem(t, c, other); fs.LifeCycleState != types.LifeCycleStateError {
		t.Fatalf("failed file system is %s", fs.LifeCycleState)
	}
	if _, err := c.DeleteFileSystem(t.Context(), &awsefs.DeleteFileSystemInput{FileSystemId: aws.String(other)}); err != nil {
		t.Fatalf("delete a failed file system: %v", err)
	}
}

// A create whose response is lost still took effect: the retry with the same
// token learns the file system's ID from FileSystemAlreadyExists, and a lost
// mount target shows up in the file system's mount targets.
func TestLostCreatesAreFoundAgain(t *testing.T) {
	faults := fault.New().Add(
		fault.Rule{Method: "efs.CreateFileSystem", Nth: 1, Fault: fault.LoseResponse()},
		fault.Rule{Method: "efs.CreateMountTarget", Nth: 1, Fault: fault.LoseResponse()},
	)
	s := newServer(t, efs.WithFaults(faults))
	c := newClient(t, s, region)
	in := &awsefs.CreateFileSystemInput{CreationToken: aws.String("token-1"), Tags: []types.Tag{{Key: aws.String("Owner"), Value: aws.String("team-a")}}}
	if _, err := c.CreateFileSystem(t.Context(), in); err == nil {
		t.Fatal("the lost create succeeded")
	}
	_, err := c.CreateFileSystem(t.Context(), in)
	exists, ok := errors.AsType[*types.FileSystemAlreadyExists](err)
	if !ok {
		t.Fatalf("retry = %v, want FileSystemAlreadyExists", err)
	}
	id := aws.ToString(exists.FileSystemId)
	if fs := describeFileSystem(t, c, id); fs.LifeCycleState != types.LifeCycleStateAvailable || len(fs.Tags) != 1 {
		t.Fatalf("the lost create's file system = %+v", fs)
	}
	if _, err := c.CreateMountTarget(t.Context(), &awsefs.CreateMountTargetInput{FileSystemId: aws.String(id), SubnetId: aws.String("subnet-a")}); err == nil {
		t.Fatal("the lost mount target create succeeded")
	}
	got := mountTargets(t, c, id)
	if len(got) != 1 || aws.ToString(got[0].SubnetId) != "subnet-a" || aws.ToString(got[0].IpAddress) != "10.0.0.4" {
		t.Fatalf("mount targets = %+v", got)
	}
	if got := s.FileSystems(); len(got) != 1 {
		t.Fatalf("FileSystems() = %+v, want the one", got)
	}
}

func TestTags(t *testing.T) {
	c := newClient(t, newServer(t), region)
	id := createFileSystem(t, c, "token-1")
	arn := "arn:aws:elasticfilesystem:us-east-1:123456789012:file-system/" + id
	if _, err := c.TagResource(t.Context(), &awsefs.TagResourceInput{ResourceId: aws.String(id), Tags: []types.Tag{
		{Key: aws.String("b"), Value: aws.String("2")}, {Key: aws.String("a"), Value: aws.String("1")},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.TagResource(t.Context(), &awsefs.TagResourceInput{ResourceId: aws.String(arn), Tags: []types.Tag{
		{Key: aws.String("c"), Value: aws.String("3")}, {Key: aws.String("a"), Value: aws.String("one")},
	}}); err != nil {
		t.Fatalf("tag by ARN: %v", err)
	}
	var got []string
	p := awsefs.NewListTagsForResourcePaginator(c, &awsefs.ListTagsForResourceInput{ResourceId: aws.String(arn)},
		func(o *awsefs.ListTagsForResourcePaginatorOptions) { o.Limit = 1 })
	for p.HasMorePages() {
		page, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, tag := range page.Tags {
			got = append(got, aws.ToString(tag.Key)+"="+aws.ToString(tag.Value))
		}
	}
	if want := []string{"a=one", "b=2", "c=3"}; !slices.Equal(got, want) {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	if _, err := c.UntagResource(t.Context(), &awsefs.UntagResourceInput{ResourceId: aws.String(id), TagKeys: []string{"a", "c", "missing"}}); err != nil {
		t.Fatal(err)
	}
	if fs := describeFileSystem(t, c, id); len(fs.Tags) != 1 || aws.ToString(fs.Tags[0].Key) != "b" {
		t.Fatalf("tags after untag = %+v", fs.Tags)
	}

	_, err := c.ListTagsForResource(t.Context(), &awsefs.ListTagsForResourceInput{ResourceId: aws.String("fsap-0123456789abcdef0")})
	if _, ok := errors.AsType[*types.AccessPointNotFound](err); !ok {
		t.Fatalf("tags of an access point = %v, want AccessPointNotFound", err)
	}
	_, err = c.TagResource(t.Context(), &awsefs.TagResourceInput{
		ResourceId: aws.String("arn:aws:elasticfilesystem:us-east-1:999999999999:file-system/" + id), Tags: []types.Tag{{Key: aws.String("k"), Value: aws.String("v")}},
	})
	if _, ok := errors.AsType[*types.FileSystemNotFound](err); !ok {
		t.Fatalf("tag another account's file system = %v, want FileSystemNotFound", err)
	}
	var tooMany []types.Tag
	for i := range 50 {
		tooMany = append(tooMany, types.Tag{Key: aws.String("k" + strconv.Itoa(i)), Value: aws.String("v")})
	}
	_, err = c.TagResource(t.Context(), &awsefs.TagResourceInput{ResourceId: aws.String(id), Tags: tooMany})
	if _, ok := errors.AsType[*types.BadRequest](err); !ok {
		t.Fatalf("a 51st tag = %v, want BadRequest", err)
	}
}

func TestRegionsKeepTheirOwnFileSystems(t *testing.T) {
	s := newServer(t)
	east, west := newClient(t, s, region), newClient(t, s, "us-west-2")
	id := createFileSystem(t, east, "token-1")
	_, err := west.DescribeFileSystems(t.Context(), &awsefs.DescribeFileSystemsInput{FileSystemId: aws.String(id)})
	if _, ok := errors.AsType[*types.FileSystemNotFound](err); !ok {
		t.Fatalf("describe in another region = %v, want FileSystemNotFound", err)
	}
	other := createFileSystem(t, west, "token-1")
	if got := byToken(t, west, "token-1"); !slices.Equal(got, []string{other}) {
		t.Fatalf("the token in us-west-2 finds %v, want %s", got, other)
	}
	if got := byToken(t, east, "token-1"); !slices.Equal(got, []string{id}) {
		t.Fatalf("the token in us-east-1 finds %v, want %s", got, id)
	}
	_, err = west.CreateMountTarget(t.Context(), &awsefs.CreateMountTargetInput{FileSystemId: aws.String(availableFileSystem(t, west, "w")), SubnetId: aws.String("subnet-a")})
	if _, ok := errors.AsType[*types.SubnetNotFound](err); !ok {
		t.Fatalf("mount target on another region's subnet = %v, want SubnetNotFound", err)
	}
}
