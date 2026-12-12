package fsx_test

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awsfsx "github.com/aws/aws-sdk-go-v2/service/fsx"
	"github.com/aws/aws-sdk-go-v2/service/fsx/types"

	"github.com/parallelworks/squall/aws/fsx"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
	"github.com/parallelworks/squall/sdktest/internal/sdkhttp"
)

const (
	region        = "us-east-1"
	subnet        = "subnet-0123456789abcdef0"
	securityGroup = "sg-0123456789abcdef0"
)

func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// clientAt returns a client for the server at url in region that does not retry, so each call is one request.
func clientAt(url, region string, opts ...func(*awsfsx.Options)) *awsfsx.Client {
	return awsfsx.New(awsfsx.Options{
		Region:           region,
		BaseEndpoint:     aws.String(url),
		Credentials:      credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
		HTTPClient:       sdkhttp.CopyBodies(awshttp.NewBuildableClient()),
		RetryMaxAttempts: 1,
	}, opts...)
}

func newClient(t *testing.T, s *fsx.Server) *awsfsx.Client {
	t.Helper()
	return clientAt(serve(t, s), region)
}

func tag(key, value string) types.Tag {
	return types.Tag{Key: aws.String(key), Value: aws.String(value)}
}

// persistent is a create of a PERSISTENT_2 file system with LZ4 compression
// and a few tags.
func persistent(token string) *awsfsx.CreateFileSystemInput {
	return &awsfsx.CreateFileSystemInput{
		ClientRequestToken: aws.String(token),
		FileSystemType:     types.FileSystemTypeLustre,
		SubnetIds:          []string{subnet},
		StorageCapacity:    aws.Int32(1200),
		LustreConfiguration: &types.CreateFileSystemLustreConfiguration{
			DeploymentType:           types.LustreDeploymentTypePersistent2,
			PerUnitStorageThroughput: aws.Int32(125),
			DataCompressionType:      types.DataCompressionTypeLz4,
		},
		SecurityGroupIds:      []string{securityGroup},
		FileSystemTypeVersion: aws.String("2.12"),
		Tags:                  []types.Tag{tag("Project", "genomics"), tag("Owner", "research-computing"), tag("Name", "scratch space")},
	}
}

func create(t *testing.T, c *awsfsx.Client, in *awsfsx.CreateFileSystemInput) types.FileSystem {
	t.Helper()
	out, err := c.CreateFileSystem(t.Context(), in)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return *out.FileSystem
}

func describe(t *testing.T, c *awsfsx.Client, id string) (types.FileSystem, error) {
	t.Helper()
	out, err := c.DescribeFileSystems(t.Context(), &awsfsx.DescribeFileSystemsInput{FileSystemIds: []string{id}})
	if err != nil {
		return types.FileSystem{}, err
	}
	if len(out.FileSystems) != 1 {
		t.Fatalf("describe %s = %d file systems", id, len(out.FileSystems))
	}
	return out.FileSystems[0], nil
}

// describeAll lists the IDs of every file system through the SDK's paginator, a page of size at a time.
func describeAll(t *testing.T, c *awsfsx.Client, size int32) (ids []string, pages int) {
	t.Helper()
	p := awsfsx.NewDescribeFileSystemsPaginator(c, &awsfsx.DescribeFileSystemsInput{MaxResults: aws.Int32(size)})
	for p.HasMorePages() {
		out, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatalf("describe: %v", err)
		}
		pages++
		for _, fs := range out.FileSystems {
			ids = append(ids, aws.ToString(fs.FileSystemId))
		}
	}
	return ids, pages
}

func tagMap(tags []types.Tag) map[string]string {
	out := map[string]string{}
	for _, t := range tags {
		out[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return out
}

func TestLustreLifecycle(t *testing.T) {
	s := fsx.New()
	c := newClient(t, s)
	created := create(t, c, persistent("create-1"))
	id := aws.ToString(created.FileSystemId)
	if created.Lifecycle != types.FileSystemLifecycleCreating || !strings.HasPrefix(id, "fs-") {
		t.Fatalf("created = %+v", created)
	}

	fs, err := describe(t, c, id)
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	l := fs.LustreConfiguration
	if fs.Lifecycle != types.FileSystemLifecycleAvailable || fs.FileSystemType != types.FileSystemTypeLustre ||
		aws.ToString(fs.FileSystemTypeVersion) != "2.12" || aws.ToInt32(fs.StorageCapacity) != 1200 || fs.StorageType != types.StorageTypeSsd ||
		!slices.Equal(fs.SubnetIds, []string{subnet}) || aws.ToString(fs.DNSName) != id+".fsx.us-east-1.amazonaws.com" ||
		aws.ToString(fs.OwnerId) != "123456789012" || aws.ToString(fs.ResourceARN) != "arn:aws:fsx:us-east-1:123456789012:file-system/"+id ||
		fs.CreationTime == nil || time.Since(*fs.CreationTime) > time.Minute || fs.FailureDetails != nil {
		t.Fatalf("described = %+v", fs)
	}
	if l == nil || l.DeploymentType != types.LustreDeploymentTypePersistent2 || aws.ToInt32(l.PerUnitStorageThroughput) != 125 ||
		l.DataCompressionType != types.DataCompressionTypeLz4 || len(aws.ToString(l.MountName)) != 8 ||
		aws.ToString(l.WeeklyMaintenanceStartTime) == "" || l.DataRepositoryConfiguration != nil {
		t.Fatalf("described Lustre configuration = %+v", l)
	}
	if tags := tagMap(fs.Tags); len(tags) != 3 || tags["Project"] != "genomics" || tags["Name"] != "scratch space" {
		t.Fatalf("described tags = %v", tags)
	}
	if got := s.FileSystems(); len(got) != 1 || !slices.Equal(got[0].SecurityGroupIDs, []string{securityGroup}) || got[0].Region != region {
		t.Fatalf("FileSystems() = %+v", got)
	}

	del, err := c.DeleteFileSystem(t.Context(), &awsfsx.DeleteFileSystemInput{
		FileSystemId:        aws.String(id),
		LustreConfiguration: &types.DeleteFileSystemLustreConfiguration{SkipFinalBackup: aws.Bool(true)},
	})
	if err != nil || aws.ToString(del.FileSystemId) != id || del.Lifecycle != types.FileSystemLifecycleDeleting {
		t.Fatalf("delete = %+v, %v", del, err)
	}
	if _, err := describe(t, c, id); !errors.As(err, new(*types.FileSystemNotFound)) || sdkerr.AWSStatus(err) != http.StatusBadRequest {
		t.Fatalf("describe after delete = %v, want FileSystemNotFound", err)
	}
	_, err = c.DeleteFileSystem(t.Context(), &awsfsx.DeleteFileSystemInput{FileSystemId: aws.String(id)})
	if nf, ok := errors.AsType[*types.FileSystemNotFound](err); !ok || nf.ErrorMessage() != "File system '"+id+"' does not exist." {
		t.Fatalf("delete again = %v, want FileSystemNotFound", err)
	}
}

func TestScratchDefaults(t *testing.T) {
	s := fsx.New()
	c := newClient(t, s)
	created := create(t, c, &awsfsx.CreateFileSystemInput{
		FileSystemType:  types.FileSystemTypeLustre,
		SubnetIds:       []string{subnet},
		StorageCapacity: aws.Int32(3600),
	})
	l := created.LustreConfiguration
	if aws.ToString(created.FileSystemTypeVersion) != "2.10" || created.StorageType != types.StorageTypeSsd || l == nil ||
		l.DeploymentType != types.LustreDeploymentTypeScratch1 || aws.ToString(l.MountName) != "fsx" ||
		l.DataCompressionType != types.DataCompressionTypeNone || l.PerUnitStorageThroughput != nil || len(created.Tags) != 0 {
		t.Fatalf("created = %+v, Lustre %+v", created, l)
	}
}

func TestDataRepository(t *testing.T) {
	s := fsx.New()
	c := newClient(t, s)
	in := &awsfsx.CreateFileSystemInput{
		FileSystemType:  types.FileSystemTypeLustre,
		SubnetIds:       []string{subnet},
		StorageCapacity: aws.Int32(2400),
		LustreConfiguration: &types.CreateFileSystemLustreConfiguration{
			DeploymentType: types.LustreDeploymentTypeScratch2,
			ImportPath:     aws.String("s3://datasets/inputs"),
		},
	}
	repo := create(t, c, in).LustreConfiguration.DataRepositoryConfiguration
	if repo == nil || aws.ToString(repo.ImportPath) != "s3://datasets/inputs" || !strings.HasPrefix(aws.ToString(repo.ExportPath), "s3://datasets/FSxLustre") ||
		aws.ToInt32(repo.ImportedFileChunkSize) != 1024 || repo.AutoImportPolicy != types.AutoImportPolicyTypeNone || repo.Lifecycle != types.DataRepositoryLifecycleCreating {
		t.Fatalf("data repository = %+v", repo)
	}
	in.ClientRequestToken = aws.String("with-export-path")
	in.LustreConfiguration.ExportPath = aws.String("s3://datasets/outputs")
	in.LustreConfiguration.AutoImportPolicy = types.AutoImportPolicyTypeNewChanged
	repo = create(t, c, in).LustreConfiguration.DataRepositoryConfiguration
	if aws.ToString(repo.ExportPath) != "s3://datasets/outputs" || repo.AutoImportPolicy != types.AutoImportPolicyTypeNewChanged {
		t.Fatalf("data repository with an export path = %+v", repo)
	}
}

func TestCreateChecksLustreRules(t *testing.T) {
	c := newClient(t, fsx.New())
	with := func(change func(*awsfsx.CreateFileSystemInput)) *awsfsx.CreateFileSystemInput {
		in := persistent("")
		in.ClientRequestToken = nil
		change(in)
		return in
	}
	hdd := func(in *awsfsx.CreateFileSystemInput) {
		in.StorageType = types.StorageTypeHdd
		in.StorageCapacity = aws.Int32(6000)
		in.FileSystemTypeVersion = nil
		in.LustreConfiguration = &types.CreateFileSystemLustreConfiguration{
			DeploymentType: types.LustreDeploymentTypePersistent1, PerUnitStorageThroughput: aws.Int32(12), DriveCacheType: types.DriveCacheTypeRead,
		}
	}
	if _, err := c.CreateFileSystem(t.Context(), with(hdd)); err != nil {
		t.Fatalf("create an HDD file system: %v", err)
	}
	for _, tc := range []struct {
		name    string
		change  func(*awsfsx.CreateFileSystemInput)
		code    string
		message string
	}{
		{"a capacity PERSISTENT_2 does not take", func(in *awsfsx.CreateFileSystemInput) { in.StorageCapacity = aws.Int32(3600) }, "BadRequest", "Storage capacity 3600 GiB"},
		{"a capacity SCRATCH_1 does not take", func(in *awsfsx.CreateFileSystemInput) {
			in.LustreConfiguration, in.FileSystemTypeVersion, in.StorageCapacity = nil, nil, aws.Int32(4800)
		}, "BadRequest", "multiple of 3600"},
		{"no capacity", func(in *awsfsx.CreateFileSystemInput) { in.StorageCapacity = nil }, "BadRequest", "StorageCapacity is required"},
		{"a PERSISTENT_1 throughput on PERSISTENT_2", func(in *awsfsx.CreateFileSystemInput) {
			in.LustreConfiguration.PerUnitStorageThroughput = aws.Int32(200)
		}, "InvalidPerUnitStorageThroughput", "valid values are 125, 250, 500 and 1000"},
		{"no throughput for a persistent type", func(in *awsfsx.CreateFileSystemInput) { in.LustreConfiguration.PerUnitStorageThroughput = nil }, "BadRequest", "is required"},
		{"a throughput for a scratch type", func(in *awsfsx.CreateFileSystemInput) {
			in.LustreConfiguration.DeploymentType, in.FileSystemTypeVersion = types.LustreDeploymentTypeScratch2, nil
		}, "BadRequest", "not supported for the SCRATCH_2"},
		{"Lustre 2.10 on PERSISTENT_2", func(in *awsfsx.CreateFileSystemInput) { in.FileSystemTypeVersion = aws.String("2.10") }, "BadRequest", "2.10"},
		{"an unknown Lustre version", func(in *awsfsx.CreateFileSystemInput) { in.FileSystemTypeVersion = aws.String("2.16") }, "BadRequest", "2.16"},
		{"HDD without a drive cache", func(in *awsfsx.CreateFileSystemInput) {
			hdd(in)
			in.LustreConfiguration.DriveCacheType = ""
		}, "BadRequest", "DriveCacheType is required"},
		{"an HDD capacity for 40 MB/s/TiB", func(in *awsfsx.CreateFileSystemInput) {
			hdd(in)
			in.LustreConfiguration.PerUnitStorageThroughput = aws.Int32(40)
		}, "BadRequest", "multiple of 1800"},
		{"HDD on PERSISTENT_2", func(in *awsfsx.CreateFileSystemInput) { in.StorageType = types.StorageTypeHdd }, "BadRequest", "only for the PERSISTENT_1"},
		{"an import path on PERSISTENT_2", func(in *awsfsx.CreateFileSystemInput) {
			in.LustreConfiguration.ImportPath = aws.String("s3://datasets")
		}, "BadRequest", "data repository association"},
		{"an import path outside S3", func(in *awsfsx.CreateFileSystemInput) {
			hdd(in)
			in.LustreConfiguration.ImportPath = aws.String("/datasets")
		}, "InvalidImportPath", "/datasets"},
		{"an export path in another bucket", func(in *awsfsx.CreateFileSystemInput) {
			hdd(in)
			in.LustreConfiguration.ImportPath, in.LustreConfiguration.ExportPath = aws.String("s3://datasets"), aws.String("s3://results/out")
		}, "InvalidExportPath", "datasets"},
		{"two subnets", func(in *awsfsx.CreateFileSystemInput) {
			in.SubnetIds = append(in.SubnetIds, "subnet-0123456789abcdef1")
		}, "BadRequest", "exactly one subnet"},
		{"a Windows file system", func(in *awsfsx.CreateFileSystemInput) { in.FileSystemType = types.FileSystemTypeWindows }, "BadRequest", "only LUSTRE"},
		{"Intelligent-Tiering", func(in *awsfsx.CreateFileSystemInput) { in.StorageType = types.StorageTypeIntelligentTiering }, "BadRequest", "INTELLIGENT_TIERING"},
		{"a duplicate tag key", func(in *awsfsx.CreateFileSystemInput) { in.Tags = append(in.Tags, tag("Name", "again")) }, "BadRequest", "Name appears more than once"},
		{"a reserved tag key", func(in *awsfsx.CreateFileSystemInput) { in.Tags = append(in.Tags, tag("aws:owner", "x")) }, "BadRequest", "reserved"},
		{"a malformed subnet", func(in *awsfsx.CreateFileSystemInput) { in.SubnetIds = []string{"subnet-a"} }, "ValidationException", "at 'subnetIds.1.member'"},
		{"a malformed security group", func(in *awsfsx.CreateFileSystemInput) { in.SecurityGroupIds = []string{"default"} }, "ValidationException", "^(sg-[0-9a-f]{8,})$"},
		{
			"a long request token", func(in *awsfsx.CreateFileSystemInput) { in.ClientRequestToken = aws.String(strings.Repeat("t", 64)) }, "ValidationException",
			"at 'clientRequestToken' failed to satisfy constraint: Member must have length less than or equal to 63",
		},
		{"51 tags", func(in *awsfsx.CreateFileSystemInput) {
			in.Tags = nil
			for i := range 51 {
				in.Tags = append(in.Tags, tag(fmt.Sprint("k", i), "v"))
			}
		}, "ValidationException", "Value at 'tags' failed to satisfy constraint: Member must have length less than or equal to 50"},
		{
			"a throughput out of range", func(in *awsfsx.CreateFileSystemInput) {
				in.LustreConfiguration.PerUnitStorageThroughput = aws.Int32(2000)
			}, "ValidationException",
			"Value '2000' at 'lustreConfiguration.perUnitStorageThroughput' failed to satisfy constraint: Member must have value less than or equal to 1000",
		},
		{
			"an unknown deployment type", func(in *awsfsx.CreateFileSystemInput) { in.LustreConfiguration.DeploymentType = "PERSISTENT_3" }, "ValidationException",
			"Member must satisfy enum value set: [SCRATCH_1, SCRATCH_2, PERSISTENT_1, PERSISTENT_2]",
		},
		{"a member the stand-in does not model", func(in *awsfsx.CreateFileSystemInput) {
			in.LustreConfiguration.LogConfiguration = &types.LustreLogCreateConfiguration{Level: types.LustreAccessAuditLogLevelWarnError}
		}, "SerializationException", "LogConfiguration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.CreateFileSystem(t.Context(), with(tc.change))
			if sdkerr.AWSCode(err) != tc.code || sdkerr.AWSStatus(err) != http.StatusBadRequest || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("create = %v, want 400 %s with %q", err, tc.code, tc.message)
			}
		})
	}
	_, err := c.CreateFileSystem(t.Context(), with(func(in *awsfsx.CreateFileSystemInput) {
		in.LustreConfiguration.PerUnitStorageThroughput = aws.Int32(50)
	}))
	if _, ok := errors.AsType[*types.InvalidPerUnitStorageThroughput](err); !ok {
		t.Fatalf("create = %v, want the SDK's InvalidPerUnitStorageThroughput", err)
	}
	_, err = c.CreateFileSystem(t.Context(), with(func(in *awsfsx.CreateFileSystemInput) { in.FileSystemType = types.FileSystemTypeOntap }))
	if _, ok := errors.AsType[*types.BadRequest](err); !ok {
		t.Fatalf("create = %v, want the SDK's BadRequest", err)
	}
}

func TestCreateReplaysItsClientRequestToken(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "fsx.CreateFileSystem", Nth: 1, Fault: fault.LoseResponse()})
	s := fsx.New(fsx.WithFaults(faults))
	c := newClient(t, s)
	in := persistent("create-1")
	if _, err := c.CreateFileSystem(t.Context(), in); err == nil || sdkerr.AWSCode(err) != "" {
		t.Fatalf("the first create = %v, want a transport error", err)
	}
	slices.Reverse(in.Tags)
	again := create(t, c, in)
	got := s.FileSystems()
	if len(got) != 1 || got[0].FileSystemID != aws.ToString(again.FileSystemId) {
		t.Fatalf("file systems = %+v, want only the one the retry returned", got)
	}
	if inj := faults.Injected(); inj[0].Call.Resource != region+"/"+got[0].FileSystemID {
		t.Fatalf("the fault named %s, want the file system it created", inj[0].Call.Resource)
	}

	in.StorageCapacity = aws.Int32(2400)
	_, err := c.CreateFileSystem(t.Context(), in)
	if e, ok := errors.AsType[*types.IncompatibleParameterError](err); !ok || aws.ToString(e.Parameter) != "ClientRequestToken" {
		t.Fatalf("create with other parameters = %v, want IncompatibleParameterError", err)
	}
	if other := create(t, c, persistent("create-2")); aws.ToString(other.FileSystemId) == got[0].FileSystemID {
		t.Fatal("another token got the same file system")
	}
}

func TestSDKRetriesReuseTheClientRequestToken(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "fsx.CreateFileSystem", Times: 2, Fault: fault.FailAfter(http.StatusInternalServerError)})
	s := fsx.New(fsx.WithFaults(faults))
	c := clientAt(serve(t, s), region, func(o *awsfsx.Options) { o.RetryMaxAttempts = 3 })
	in := persistent("")
	in.ClientRequestToken = nil
	out, err := c.CreateFileSystem(t.Context(), in)
	if err != nil {
		t.Fatalf("create with the SDK's retries: %v", err)
	}
	if got := s.FileSystems(); len(got) != 1 || got[0].FileSystemID != aws.ToString(out.FileSystem.FileSystemId) {
		t.Fatalf("file systems = %+v, want one from three attempts", got)
	}
	if got := len(faults.Injected()); got != 2 {
		t.Fatalf("%d faults injected, want 2", got)
	}
}

func TestFailedCreate(t *testing.T) {
	faults := fault.New().Add(fault.Rule{
		Method: "fsx.CreateFileSystem", Nth: 1,
		Fault: fault.FailOperation(http.StatusBadRequest).WithMessage("The file system could not be created in the requested subnet"),
	})
	s := fsx.New(fsx.WithFaults(faults), fsx.WithSettleAfter(1))
	c := newClient(t, s)
	created := create(t, c, persistent("create-1"))
	id := aws.ToString(created.FileSystemId)
	if created.Lifecycle != types.FileSystemLifecycleCreating {
		t.Fatalf("created = %+v, want CREATING", created)
	}
	var seen []types.FileSystemLifecycle
	for range 2 {
		fs, err := describe(t, c, id)
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, fs.Lifecycle)
	}
	fs, _ := describe(t, c, id)
	if !slices.Equal(seen, []types.FileSystemLifecycle{types.FileSystemLifecycleCreating, types.FileSystemLifecycleFailed}) ||
		fs.FailureDetails == nil || aws.ToString(fs.FailureDetails.Message) != "The file system could not be created in the requested subnet" {
		t.Fatalf("lifecycles = %v, then %+v", seen, fs)
	}
	if again := create(t, c, persistent("create-1")); aws.ToString(again.FileSystemId) != id || again.Lifecycle != types.FileSystemLifecycleFailed {
		t.Fatalf("a repeat with the token = %+v, want the failed file system", again)
	}
	if _, err := c.DeleteFileSystem(t.Context(), &awsfsx.DeleteFileSystemInput{FileSystemId: aws.String(id)}); err != nil {
		t.Fatalf("delete a failed file system: %v", err)
	}
	if fs, err := describe(t, c, id); err != nil || fs.Lifecycle != types.FileSystemLifecycleDeleting {
		t.Fatalf("describe after the delete = %+v, %v, want DELETING", fs, err)
	}
	if _, err := describe(t, c, id); !errors.As(err, new(*types.FileSystemNotFound)) {
		t.Fatalf("describe after the delete settled = %v", err)
	}
}

func TestHeldLifecycleSettles(t *testing.T) {
	s := fsx.New(fsx.WithSettleAfter(-1))
	c := newClient(t, s)
	id := aws.ToString(create(t, c, persistent("create-1")).FileSystemId)
	for range 3 {
		if fs, err := describe(t, c, id); err != nil || fs.Lifecycle != types.FileSystemLifecycleCreating {
			t.Fatalf("describe = %+v, %v, want CREATING", fs, err)
		}
	}
	s.Settle()
	if fs, _ := describe(t, c, id); fs.Lifecycle != types.FileSystemLifecycleAvailable {
		t.Fatalf("after Settle = %s", fs.Lifecycle)
	}
	if _, err := c.DeleteFileSystem(t.Context(), &awsfsx.DeleteFileSystemInput{FileSystemId: aws.String(id)}); err != nil {
		t.Fatal(err)
	}
	if fs, _ := describe(t, c, id); fs.Lifecycle != types.FileSystemLifecycleDeleting {
		t.Fatalf("after delete = %s, want DELETING", fs.Lifecycle)
	}
	_, err := c.DeleteFileSystem(t.Context(), &awsfsx.DeleteFileSystemInput{FileSystemId: aws.String(id)})
	if _, ok := errors.AsType[*types.BadRequest](err); !ok {
		t.Fatalf("delete while DELETING = %v, want BadRequest", err)
	}
	s.Settle()
	if _, err := describe(t, c, id); !errors.As(err, new(*types.FileSystemNotFound)) {
		t.Fatalf("after the delete settled = %v", err)
	}
}

func TestDescribePagesAndRegions(t *testing.T) {
	s := fsx.New()
	var want []string
	for range 7 {
		fs, err := s.PutFileSystem(region, fsx.FileSystem{Tags: map[string]string{"Project": "genomics"}})
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, fs.FileSystemID)
	}
	elsewhere, err := s.PutFileSystem("us-west-2", fsx.FileSystem{})
	if err != nil {
		t.Fatal(err)
	}
	url := serve(t, s)
	c := clientAt(url, region)
	if ids, pages := describeAll(t, c, 3); !slices.Equal(ids, want) || pages != 3 {
		t.Fatalf("describe = %v in %d pages, want %v in 3", ids, pages, want)
	}
	if ids, pages := describeAll(t, c, 100); len(ids) != 7 || pages != 1 {
		t.Fatalf("describe = %v in %d pages", ids, pages)
	}
	out, err := c.DescribeFileSystems(t.Context(), &awsfsx.DescribeFileSystemsInput{FileSystemIds: []string{want[4], want[1]}})
	if err != nil || len(out.FileSystems) != 2 || aws.ToString(out.FileSystems[0].FileSystemId) != want[1] || out.NextToken != nil {
		t.Fatalf("describe two = %+v, %v", out, err)
	}
	_, err = c.DescribeFileSystems(t.Context(), &awsfsx.DescribeFileSystemsInput{FileSystemIds: []string{want[0], elsewhere.FileSystemID}})
	if nf, ok := errors.AsType[*types.FileSystemNotFound](err); !ok || !strings.Contains(nf.ErrorMessage(), elsewhere.FileSystemID) {
		t.Fatalf("describe one from another region = %v, want FileSystemNotFound", err)
	}
	if ids, _ := describeAll(t, clientAt(url, "us-west-2"), 10); !slices.Equal(ids, []string{elsewhere.FileSystemID}) {
		t.Fatalf("describe us-west-2 = %v", ids)
	}
	_, err = c.DescribeFileSystems(t.Context(), &awsfsx.DescribeFileSystemsInput{MaxResults: aws.Int32(0)})
	if sdkerr.AWSCode(err) != "ValidationException" {
		t.Fatalf("describe a page of 0 = %v, want ValidationException", err)
	}
}

func TestTags(t *testing.T) {
	s := fsx.New()
	c := newClient(t, s)
	arn := create(t, c, persistent("create-1")).ResourceARN
	if _, err := c.TagResource(t.Context(), &awsfsx.TagResourceInput{ResourceARN: arn, Tags: []types.Tag{tag("Name", "renamed"), tag("Team", "research")}}); err != nil {
		t.Fatalf("tag: %v", err)
	}
	if _, err := c.UntagResource(t.Context(), &awsfsx.UntagResourceInput{ResourceARN: arn, TagKeys: []string{"Owner", "Missing"}}); err != nil {
		t.Fatalf("untag: %v", err)
	}
	var keys []string
	var values []string
	p := awsfsx.NewListTagsForResourcePaginator(c, &awsfsx.ListTagsForResourceInput{ResourceARN: arn, MaxResults: aws.Int32(2)})
	pages := 0
	for p.HasMorePages() {
		out, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatalf("list tags: %v", err)
		}
		pages++
		for _, tg := range out.Tags {
			keys, values = append(keys, aws.ToString(tg.Key)), append(values, aws.ToString(tg.Value))
		}
	}
	if !slices.Equal(keys, []string{"Name", "Project", "Team"}) || !slices.Equal(values, []string{"renamed", "genomics", "research"}) || pages != 2 {
		t.Fatalf("tags = %v %v in %d pages", keys, values, pages)
	}

	missing := aws.String("arn:aws:fsx:us-east-1:123456789012:file-system/fs-0123456789abcdef0")
	_, err := c.ListTagsForResource(t.Context(), &awsfsx.ListTagsForResourceInput{ResourceARN: missing})
	if e, ok := errors.AsType[*types.ResourceNotFound](err); !ok || aws.ToString(e.ResourceARN) != aws.ToString(missing) {
		t.Fatalf("list tags of a missing file system = %v, want ResourceNotFound", err)
	}
	var many []types.Tag
	for i := range 48 {
		many = append(many, tag(fmt.Sprint("k", i), "v"))
	}
	_, err = c.TagResource(t.Context(), &awsfsx.TagResourceInput{ResourceARN: arn, Tags: many})
	if _, ok := errors.AsType[*types.BadRequest](err); !ok || !strings.Contains(err.Error(), "at most 50 tags") {
		t.Fatalf("tag past 50 = %v, want BadRequest", err)
	}
	_, err = clientAt(serve(t, s), "us-west-2").ListTagsForResource(t.Context(), &awsfsx.ListTagsForResourceInput{ResourceARN: arn})
	if _, ok := errors.AsType[*types.ResourceNotFound](err); !ok {
		t.Fatalf("list tags from another region = %v, want ResourceNotFound", err)
	}
}

func TestTagsCheckTheARNPattern(t *testing.T) {
	c := newClient(t, fsx.New())
	for _, arn := range []string{
		"arn:aws:ec2:us-east-1:123456789012:volume/vol-0123456789abcdef0",
		"arn:aws:fsx:us-east-1:12345:file-system/fs-0123456789abcdef0",
		"arn:aws-:fsx:us-east-1:123456789012:file-system/fs-0123456789abcdef0",
		"arn:aws:fsx:us--east-1:123456789012:file-system/fs-0123456789abcdef0",
		"arn:aws:fsx:us-east-1:123456789012:/file-system/fs-0123456789abcdef0",
		"fs-0123456789abcdef0",
	} {
		_, err := c.ListTagsForResource(t.Context(), &awsfsx.ListTagsForResourceInput{ResourceARN: aws.String(arn)})
		if sdkerr.AWSCode(err) != "ValidationException" || !strings.Contains(err.Error(), "at 'resourceARN' failed to satisfy constraint: Member must satisfy regular expression pattern: ^arn:(?=[^:]+:fsx:") {
			t.Errorf("list tags of %s = %v, want ValidationException for the pattern", arn, err)
		}
	}
	_, err := c.ListTagsForResource(t.Context(), &awsfsx.ListTagsForResourceInput{ResourceARN: aws.String("arn:aws-cn:fsx:cn-north-1:123456789012:file-system/fs-0123456789abcdef0")})
	if _, ok := errors.AsType[*types.ResourceNotFound](err); !ok {
		t.Fatalf("list tags in another partition = %v, want ResourceNotFound", err)
	}
}

// Tag keys up to 128 letters of any script give cursors too long for
// NextToken, so the token must stay within its 255 characters.
func TestListTagsPagesLongKeys(t *testing.T) {
	s := fsx.New()
	tags := map[string]string{}
	for _, last := range "abc" {
		tags[strings.Repeat("標", 127)+string(last)] = "v"
	}
	fs, err := s.PutFileSystem(region, fsx.FileSystem{Tags: tags})
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(t, s)
	in := &awsfsx.ListTagsForResourceInput{ResourceARN: aws.String(fs.ResourceARN), MaxResults: aws.Int32(1)}
	var keys []string
	for {
		out, err := c.ListTagsForResource(t.Context(), in)
		if err != nil {
			t.Fatalf("list tags after %d: %v", len(keys), err)
		}
		for _, tg := range out.Tags {
			keys = append(keys, aws.ToString(tg.Key))
		}
		if out.NextToken == nil {
			break
		}
		if n := len(*out.NextToken); n > 255 {
			t.Fatalf("NextToken is %d characters, want at most 255", n)
		}
		in.NextToken = out.NextToken
	}
	if want := slices.Sorted(maps.Keys(tags)); !slices.Equal(keys, want) {
		t.Fatalf("listed %d keys, want the %d in order", len(keys), len(want))
	}
}

func TestRequestTokensCheckThePattern(t *testing.T) {
	s := fsx.New()
	c := newClient(t, s)
	const message = "at 'clientRequestToken' failed to satisfy constraint: Member must satisfy regular expression pattern: [A-za-z0-9_.-]{0,63}$"
	for _, token := range []string{"create:1", "create/1", "create 1"} {
		_, err := c.CreateFileSystem(t.Context(), persistent(token))
		if sdkerr.AWSCode(err) != "ValidationException" || !strings.Contains(err.Error(), message) {
			t.Errorf("create with token %q = %v, want ValidationException for the pattern", token, err)
		}
		_, err = c.DeleteFileSystem(t.Context(), &awsfsx.DeleteFileSystemInput{FileSystemId: aws.String("fs-0123456789abcdef0"), ClientRequestToken: aws.String(token)})
		if sdkerr.AWSCode(err) != "ValidationException" || !strings.Contains(err.Error(), message) {
			t.Errorf("delete with token %q = %v, want ValidationException for the pattern", token, err)
		}
	}
	if got := s.FileSystems(); len(got) != 0 {
		t.Fatalf("file systems = %+v, want none", got)
	}
	if _, err := c.CreateFileSystem(t.Context(), persistent("Create_1.a-[b]^`")); err != nil {
		t.Fatalf("create with a token the pattern's A-z range takes: %v", err)
	}
}

func TestPutFileSystemKeepsOnlyTheTokensThatStillApply(t *testing.T) {
	s := fsx.New(fsx.WithSettleAfter(-1))
	c := newClient(t, s)
	id := create(t, c, persistent("create-1")).FileSystemId
	del := &awsfsx.DeleteFileSystemInput{FileSystemId: id, ClientRequestToken: aws.String("delete-1")}
	if _, err := c.DeleteFileSystem(t.Context(), del); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if _, err := s.PutFileSystem(region, fsx.FileSystem{FileSystemID: aws.ToString(id), Lifecycle: "DELETING"}); err != nil {
		t.Fatal(err)
	}
	if out, err := c.DeleteFileSystem(t.Context(), del); err != nil || out.Lifecycle != types.FileSystemLifecycleDeleting {
		t.Fatalf("repeating the delete of a file system put back as DELETING = %+v, %v, want the delete under way", out, err)
	}

	if _, err := s.PutFileSystem(region, fsx.FileSystem{FileSystemID: aws.ToString(id)}); err != nil {
		t.Fatal(err)
	}
	again := create(t, c, persistent("create-1"))
	if aws.ToString(again.FileSystemId) != aws.ToString(id) || again.Lifecycle != types.FileSystemLifecycleAvailable {
		t.Fatalf("repeating the create = %+v, want the file system put back as AVAILABLE", again)
	}
	if out, err := c.DeleteFileSystem(t.Context(), del); err != nil || out.Lifecycle != types.FileSystemLifecycleDeleting {
		t.Fatalf("repeating the delete of a file system put back as AVAILABLE = %+v, %v", out, err)
	}
	if fs, _ := s.LookupFileSystem(region, aws.ToString(id)); fs.Lifecycle != "DELETING" {
		t.Fatalf("lifecycle = %s, want a new delete under way", fs.Lifecycle)
	}
}

func TestDeleteRefusesAFinalBackup(t *testing.T) {
	s := fsx.New()
	c := newClient(t, s)
	id := create(t, c, persistent("create-1")).FileSystemId
	_, err := c.DeleteFileSystem(t.Context(), &awsfsx.DeleteFileSystemInput{
		FileSystemId:        id,
		LustreConfiguration: &types.DeleteFileSystemLustreConfiguration{SkipFinalBackup: aws.Bool(false)},
	})
	if sdkerr.AWSCode(err) != "BadRequest" || !strings.Contains(err.Error(), "final backups are not supported") {
		t.Fatalf("delete with a final backup = %v", err)
	}
	if got := s.FileSystems(); len(got) != 1 || got[0].Lifecycle == "DELETING" {
		t.Fatalf("file systems = %+v, want it left alone", got)
	}
}

func TestFaults(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fault  fault.Fault
		code   string // error code the caller sees; "-" for a transport error
		status int
		stored bool // whether the create took effect anyway
	}{
		{"rejected", fault.Unavailable(), "ServiceUnavailable", http.StatusServiceUnavailable, false},
		{"rate limited", fault.RateLimited(), "ThrottlingException", http.StatusBadRequest, false},
		{"a chosen code", fault.Reject(http.StatusBadRequest, "ServiceLimitExceeded"), "ServiceLimitExceeded", http.StatusBadRequest, false},
		{"response lost", fault.LoseResponse(), "-", 0, true},
		{"error after applying", fault.FailAfter(http.StatusInternalServerError), "InternalServerError", http.StatusInternalServerError, true},
		{"slow", fault.Delay(20 * time.Millisecond), "", http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			faults := fault.New().Add(fault.Rule{Method: "fsx.CreateFileSystem", Nth: 1, Fault: tc.fault})
			s := fsx.New(fsx.WithFaults(faults))
			c := newClient(t, s)
			start := time.Now()
			_, err := c.CreateFileSystem(t.Context(), persistent("token"))
			if took := time.Since(start); took < tc.fault.Delay {
				t.Fatalf("create took %v, want at least %v", took, tc.fault.Delay)
			}
			switch {
			case tc.code == "" && err != nil:
				t.Fatalf("create = %v, want success", err)
			case tc.code == "-" && (err == nil || sdkerr.AWSCode(err) != ""):
				t.Fatalf("create = %v, want a transport error", err)
			case tc.code != "" && tc.code != "-" && (sdkerr.AWSCode(err) != tc.code || sdkerr.AWSStatus(err) != tc.status):
				t.Fatalf("create = %v, want %d %s", err, tc.status, tc.code)
			}
			if stored := len(s.FileSystems()) == 1; stored != tc.stored {
				t.Fatalf("stored = %v, want %v", stored, tc.stored)
			}
		})
	}
	faults := fault.New().Add(fault.Rule{Method: "fsx.DescribeFileSystems", Nth: 1, Fault: fault.FailOperation(http.StatusInternalServerError)})
	s := fsx.New(fsx.WithFaults(faults))
	c := newClient(t, s)
	id := aws.ToString(create(t, c, persistent("token")).FileSystemId)
	if _, err := describe(t, c, id); sdkerr.AWSCode(err) != "InternalServerError" {
		t.Fatalf("describe = %v, want a rejected call", err)
	}
	if fs, _ := s.LookupFileSystem(region, id); fs.Lifecycle != "CREATING" {
		t.Fatalf("lifecycle after a rejected describe = %s, want CREATING", fs.Lifecycle)
	}
}
