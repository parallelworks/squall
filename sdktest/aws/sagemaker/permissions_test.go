package sagemaker_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awssm "github.com/aws/aws-sdk-go-v2/service/sagemaker"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/sagemaker"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

func TestPolicyNeedsAddTagsAndPassRoleForATaggedDomain(t *testing.T) {
	policy := access.Allow("sagemaker:CreateDomain", "iam:PassRole")
	c := newClient(t, sagemaker.New(sagemaker.WithPolicy(policy)))
	_, err := c.CreateDomain(t.Context(), domainInput("tagged", "rec-1"))
	if sdkerr.AWSCode(err) != "AccessDeniedException" || sdkerr.AWSStatus(err) != http.StatusBadRequest ||
		!strings.Contains(err.Error(), "sagemaker:AddTags on resource: arn:aws:sagemaker:us-east-1:123456789012:domain/d-000000000001") {
		t.Fatalf("CreateDomain = %v, want AccessDeniedException naming sagemaker:AddTags on the domain", err)
	}
	denials := policy.Denials()
	if len(denials) != 1 || denials[0].Method != "sagemaker.CreateDomain" || !slices.Equal(denials[0].Missing, []string{"sagemaker:AddTags"}) {
		t.Fatalf("Denials() = %+v", denials)
	}

	policy = access.Allow("sagemaker:CreateDomain", "sagemaker:AddTags")
	c = newClient(t, sagemaker.New(sagemaker.WithPolicy(policy)))
	_, err = c.CreateDomain(t.Context(), domainInput("tagged", "rec-1"))
	if sdkerr.AWSCode(err) != "AccessDeniedException" || !strings.Contains(err.Error(), "iam:PassRole on resource: "+role) {
		t.Fatalf("CreateDomain = %v, want AccessDeniedException naming iam:PassRole on the role", err)
	}
}

func TestPolicyCoversAWorkspaceLifecycle(t *testing.T) {
	policy := access.Allow(
		"sagemaker:CreateDomain", "sagemaker:AddTags", "iam:PassRole", "sagemaker:DescribeDomain", "sagemaker:ListDomains",
		"sagemaker:ListTags", "sagemaker:CreateUserProfile", "sagemaker:DescribeUserProfile", "sagemaker:ListUserProfiles",
		"sagemaker:CreatePresignedDomainUrl", "sagemaker:DeleteUserProfile", "sagemaker:DeleteDomain",
	)
	s := sagemaker.New(sagemaker.WithPolicy(policy))
	c := newClient(t, s)
	out, err := c.CreateDomain(t.Context(), domainInput("lifecycle", "rec-1"))
	if err != nil {
		t.Fatalf("CreateDomain: %v", err)
	}
	id := aws.ToString(out.DomainId)
	if _, err := c.ListDomains(t.Context(), &awssm.ListDomainsInput{}); err != nil {
		t.Fatalf("ListDomains: %v", err)
	}
	if _, err := c.ListTags(t.Context(), &awssm.ListTagsInput{ResourceArn: out.DomainArn}); err != nil {
		t.Fatalf("ListTags: %v", err)
	}
	describeDomain(t, c, id)
	createProfile(t, c, id, "default-user")
	profile := &awssm.DescribeUserProfileInput{DomainId: aws.String(id), UserProfileName: aws.String("default-user")}
	if _, err := c.DescribeUserProfile(t.Context(), profile); err != nil {
		t.Fatalf("DescribeUserProfile: %v", err)
	}
	if _, err := c.CreatePresignedDomainUrl(t.Context(), &awssm.CreatePresignedDomainUrlInput{DomainId: aws.String(id), UserProfileName: aws.String("default-user")}); err != nil {
		t.Fatalf("CreatePresignedDomainUrl: %v", err)
	}
	if _, err := c.DeleteUserProfile(t.Context(), &awssm.DeleteUserProfileInput{DomainId: aws.String(id), UserProfileName: aws.String("default-user")}); err != nil {
		t.Fatalf("DeleteUserProfile: %v", err)
	}
	if _, err := c.ListUserProfiles(t.Context(), &awssm.ListUserProfilesInput{DomainIdEquals: aws.String(id)}); err != nil {
		t.Fatalf("ListUserProfiles: %v", err)
	}
	_, err = c.ListApps(t.Context(), &awssm.ListAppsInput{DomainIdEquals: aws.String(id)})
	if sdkerr.AWSCode(err) != "AccessDeniedException" || !strings.Contains(err.Error(), "sagemaker:ListApps on resource: *") {
		t.Fatalf("ListApps = %v, want AccessDeniedException for sagemaker:ListApps", err)
	}
	if _, err := c.DeleteDomain(t.Context(), &awssm.DeleteDomainInput{DomainId: aws.String(id)}); err != nil {
		t.Fatalf("DeleteDomain: %v", err)
	}
	if unused := policy.Unused(); len(unused) != 0 {
		t.Errorf("Unused() = %v", unused)
	}
	if denials := policy.Denials(); len(denials) != 1 || !slices.Equal(denials[0].Missing, []string{"sagemaker:ListApps"}) {
		t.Errorf("Denials() = %+v", denials)
	}
}
