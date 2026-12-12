package efs_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awsefs "github.com/aws/aws-sdk-go-v2/service/efs"
	"github.com/aws/aws-sdk-go-v2/service/efs/types"

	"github.com/parallelworks/squall/aws/efs"
	"github.com/parallelworks/squall/fault"
)

// The first create takes effect but its response is lost. With retries off
// the caller sees an error, and creating it again with the same creation
// token fails with FileSystemAlreadyExists, which names the file system the
// first call made, as the EFS API reference describes for retries. The file
// system is available by the first describe, and takes a mount target in a
// subnet the test set up.
func Example() {
	ctx := context.Background()
	faults := fault.New().Add(fault.Rule{Method: "efs.CreateFileSystem", Nth: 1, Fault: fault.LoseResponse()})
	s := efs.New(efs.WithFaults(faults))
	if err := s.PutSubnet("us-east-1", efs.Subnet{SubnetID: "subnet-0a", VPCID: "vpc-0a", CIDRBlock: "10.0.16.0/20", AvailabilityZone: "us-east-1a"}); err != nil {
		fmt.Println(err)
		return
	}
	srv := httptest.NewServer(s)
	defer srv.Close()

	client := awsefs.New(awsefs.Options{
		Region:           "us-east-1",
		BaseEndpoint:     aws.String(srv.URL),
		Credentials:      credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
		RetryMaxAttempts: 1,
	})
	in := &awsefs.CreateFileSystemInput{CreationToken: aws.String("token-1"), ThroughputMode: types.ThroughputModeElastic, Encrypted: aws.Bool(true)}
	_, err := client.CreateFileSystem(ctx, in)
	fmt.Println("create failed:", err != nil)
	_, err = client.CreateFileSystem(ctx, in)
	exists, ok := errors.AsType[*types.FileSystemAlreadyExists](err)
	if !ok {
		fmt.Println(err)
		return
	}
	id := exists.FileSystemId
	fmt.Println("create again: FileSystemAlreadyExists", aws.ToString(id))

	described, err := client.DescribeFileSystems(ctx, &awsefs.DescribeFileSystemsInput{FileSystemId: id})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("state:", described.FileSystems[0].LifeCycleState)
	mt, err := client.CreateMountTarget(ctx, &awsefs.CreateMountTargetInput{FileSystemId: id, SubnetId: aws.String("subnet-0a")})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("mount target:", aws.ToString(mt.AvailabilityZoneName), aws.ToString(mt.IpAddress))
	fmt.Println(faults.Injected()[0])
	// Output:
	// create failed: true
	// create again: FileSystemAlreadyExists fs-00000000000000001
	// state: available
	// mount target: us-east-1a 10.0.16.4
	// #1 efs.CreateFileSystem us-east-1/fs-00000000000000001: lose response
}
