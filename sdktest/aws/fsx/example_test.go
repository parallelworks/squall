package fsx_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awsfsx "github.com/aws/aws-sdk-go-v2/service/fsx"
	"github.com/aws/aws-sdk-go-v2/service/fsx/types"

	"github.com/parallelworks/squall/aws/fsx"
	"github.com/parallelworks/squall/fault"
)

// FSx accepts the create but cannot finish it: the file system answers
// CREATING, and describes then show it FAILED with the reason. Polling code
// must stop on FAILED rather than wait for AVAILABLE, and repeating the
// create with the same ClientRequestToken gets the failed file system back.
func Example() {
	ctx := context.Background()
	faults := fault.New().Add(fault.Rule{
		Method: "fsx.CreateFileSystem", Nth: 1,
		Fault: fault.FailOperation(http.StatusBadRequest).WithMessage("The file system could not be created in the requested subnet"),
	})
	s := fsx.New(fsx.WithFaults(faults), fsx.WithSettleAfter(1))
	srv := httptest.NewServer(s)
	defer srv.Close()

	client := awsfsx.New(awsfsx.Options{
		Region:           "us-east-1",
		BaseEndpoint:     aws.String(srv.URL),
		Credentials:      credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
		RetryMaxAttempts: 1,
	})
	in := &awsfsx.CreateFileSystemInput{
		ClientRequestToken: aws.String("create-1"),
		FileSystemType:     types.FileSystemTypeLustre,
		StorageCapacity:    aws.Int32(1200),
		SubnetIds:          []string{"subnet-0123456789abcdef0"},
		LustreConfiguration: &types.CreateFileSystemLustreConfiguration{
			DeploymentType:           types.LustreDeploymentTypePersistent2,
			PerUnitStorageThroughput: aws.Int32(125),
		},
		Tags: []types.Tag{{Key: aws.String("Project"), Value: aws.String("genomics")}},
	}
	created, err := client.CreateFileSystem(ctx, in)
	if err != nil {
		fmt.Println(err)
		return
	}
	id := created.FileSystem.FileSystemId
	fmt.Println("created:", aws.ToString(id), created.FileSystem.Lifecycle)
	for {
		out, err := client.DescribeFileSystems(ctx, &awsfsx.DescribeFileSystemsInput{FileSystemIds: []string{aws.ToString(id)}})
		if err != nil {
			fmt.Println(err)
			return
		}
		fs := out.FileSystems[0]
		fmt.Println("described:", fs.Lifecycle)
		if fs.Lifecycle == types.FileSystemLifecycleFailed {
			fmt.Println("because:", aws.ToString(fs.FailureDetails.Message))
			break
		}
	}
	again, _ := client.CreateFileSystem(ctx, in)
	fmt.Println("created again:", aws.ToString(again.FileSystem.FileSystemId), again.FileSystem.Lifecycle)
	// Output:
	// created: fs-00000000000000001 CREATING
	// described: CREATING
	// described: FAILED
	// because: The file system could not be created in the requested subnet
	// created again: fs-00000000000000001 FAILED
}
