package efs_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsefs "github.com/aws/aws-sdk-go-v2/service/efs"
	"github.com/aws/aws-sdk-go-v2/service/efs/types"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/efs"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

func TestPolicyNeedsTagResourceToTagOnCreate(t *testing.T) {
	policy := access.Allow("elasticfilesystem:CreateFileSystem", "elasticfilesystem:DescribeFileSystems")
	c := newClient(t, newServer(t, efs.WithPolicy(policy)), region)

	_, err := c.CreateFileSystem(t.Context(), &awsefs.CreateFileSystemInput{
		CreationToken: aws.String("session-1"), Tags: []types.Tag{{Key: aws.String("SessionID"), Value: aws.String("session-1")}},
	})
	if sdkerr.AWSCode(err) != "AccessDeniedException" || sdkerr.AWSStatus(err) != http.StatusForbidden || !strings.Contains(err.Error(), "elasticfilesystem:TagResource") {
		t.Fatalf("tagged create = %v, want 403 AccessDeniedException naming elasticfilesystem:TagResource", err)
	}
	out, err := c.DescribeFileSystems(t.Context(), &awsefs.DescribeFileSystemsInput{})
	if err != nil || len(out.FileSystems) != 0 {
		t.Fatalf("describe = %+v, %v; a refused create made a file system", out, err)
	}
	createFileSystem(t, c, "session-1")

	if got := policy.Unused(); len(got) != 0 {
		t.Errorf("Unused() = %v, want none", got)
	}
	denials := policy.Denials()
	if len(denials) != 1 || denials[0].Method != "efs.CreateFileSystem" || !slices.Equal(denials[0].Missing, []string{"elasticfilesystem:TagResource"}) {
		t.Errorf("Denials() = %+v", denials)
	}
}

func TestPolicyNeedsEC2ActionsForMountTargets(t *testing.T) {
	policy := access.Allow("elasticfilesystem:*", "ec2:DescribeSubnets", "ec2:DescribeNetworkInterfaces")
	c := newClient(t, newServer(t, efs.WithPolicy(policy)), region)
	id := availableFileSystem(t, c, "session-1")

	_, err := c.CreateMountTarget(t.Context(), &awsefs.CreateMountTargetInput{FileSystemId: aws.String(id), SubnetId: aws.String("subnet-a")})
	if sdkerr.AWSCode(err) != "AccessDeniedException" || !strings.Contains(err.Error(), "ec2:CreateNetworkInterface") {
		t.Fatalf("create mount target = %v, want AccessDeniedException naming ec2:CreateNetworkInterface", err)
	}
	denials := policy.Denials()
	if len(denials) != 1 || denials[0].Method != "efs.CreateMountTarget" || denials[0].Resource != "us-east-1/fsmt-00000000000000002" ||
		!slices.Equal(denials[0].Missing, []string{"ec2:CreateNetworkInterface"}) {
		t.Fatalf("Denials() = %+v", denials)
	}
	_, err = c.DeleteFileSystem(t.Context(), &awsefs.DeleteFileSystemInput{FileSystemId: aws.String(id)})
	if err != nil {
		t.Fatalf("delete = %v", err)
	}
}
