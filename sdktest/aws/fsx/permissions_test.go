package fsx_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsfsx "github.com/aws/aws-sdk-go-v2/service/fsx"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/fsx"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

func TestPolicyNeedsTagResourceToTagOnCreate(t *testing.T) {
	policy := access.Allow("fsx:CreateFileSystem")
	s := fsx.New(fsx.WithPolicy(policy))
	c := newClient(t, s)
	_, err := c.CreateFileSystem(t.Context(), persistent("create-1"))
	if sdkerr.AWSCode(err) != "AccessDeniedException" || sdkerr.AWSStatus(err) != http.StatusForbidden || !strings.Contains(err.Error(), "fsx:TagResource") {
		t.Fatalf("create = %v, want 403 AccessDeniedException naming fsx:TagResource", err)
	}
	denials := policy.Denials()
	if len(denials) != 1 || denials[0].Method != "fsx.CreateFileSystem" || !slices.Equal(denials[0].Missing, []string{"fsx:TagResource"}) {
		t.Fatalf("Denials() = %+v", denials)
	}
	if got := s.FileSystems(); len(got) != 0 {
		t.Fatalf("file systems = %+v, want none", got)
	}

	untagged := persistent("create-2")
	untagged.Tags = nil
	if _, err := c.CreateFileSystem(t.Context(), untagged); err != nil {
		t.Fatalf("create without tags: %v", err)
	}
}

func TestPolicyCoversTheLifecycle(t *testing.T) {
	policy := access.Allow("fsx:CreateFileSystem", "fsx:TagResource", "fsx:DescribeFileSystems", "fsx:DeleteFileSystem")
	c := newClient(t, fsx.New(fsx.WithPolicy(policy)))
	id := create(t, c, persistent("create-1")).FileSystemId
	if _, err := describe(t, c, aws.ToString(id)); err != nil {
		t.Fatalf("describe: %v", err)
	}
	_, err := c.ListTagsForResource(t.Context(), &awsfsx.ListTagsForResourceInput{ResourceARN: aws.String("arn:aws:fsx:us-east-1:123456789012:file-system/" + aws.ToString(id))})
	if sdkerr.AWSCode(err) != "AccessDeniedException" || sdkerr.AWSStatus(err) != http.StatusForbidden || !strings.Contains(err.Error(), "fsx:ListTagsForResource") {
		t.Fatalf("list tags = %v, want 403 AccessDeniedException", err)
	}
	if _, err := c.DeleteFileSystem(t.Context(), &awsfsx.DeleteFileSystemInput{FileSystemId: id}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if unused := policy.Unused(); len(unused) != 0 {
		t.Errorf("Unused() = %v", unused)
	}
}
