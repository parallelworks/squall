package iam_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	awsiam "github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/iam"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

func TestPolicyRefusesASimulationWithoutItsAction(t *testing.T) {
	const principal = "arn:aws:iam::123456789012:user/ci"
	policy := access.Allow("ec2:*")
	c := newClient(t, iam.New(iam.WithPolicy(policy), iam.WithPrincipal(principal, policy)))
	_, _, err := denied(t, c, principal, []string{"ec2:RunInstances"}, 0)
	if sdkerr.AWSCode(err) != "AccessDenied" || sdkerr.AWSStatus(err) != http.StatusForbidden ||
		!strings.Contains(err.Error(), "iam:SimulatePrincipalPolicy on resource: "+principal) {
		t.Fatalf("simulate = %v, want 403 AccessDenied for iam:SimulatePrincipalPolicy", err)
	}
	denials := policy.Denials()
	if len(denials) != 1 || denials[0].Method != "iam.SimulatePrincipalPolicy" || denials[0].Resource != principal ||
		!slices.Equal(denials[0].Missing, []string{"iam:SimulatePrincipalPolicy"}) {
		t.Fatalf("Denials() = %+v", denials)
	}
}

func TestSimulatingIsNotAUseOfTheGrants(t *testing.T) {
	const principal = "arn:aws:iam::123456789012:user/ci"
	policy := access.Allow("iam:SimulatePrincipalPolicy", "ec2:*")
	c := newClient(t, iam.New(iam.WithPolicy(policy), iam.WithPrincipal(principal, policy)))
	got, _, err := denied(t, c, principal, []string{"ec2:RunInstances", "s3:GetObject"}, 0)
	if err != nil || !slices.Equal(got, []string{"s3:GetObject"}) {
		t.Fatalf("simulate = denied %v, %v", got, err)
	}
	if used := policy.Used(); !slices.Equal(used, []string{"iam:SimulatePrincipalPolicy"}) {
		t.Errorf("Used() = %v, want only the call itself; a simulation is not a use of the actions it evaluates", used)
	}
	if unused := policy.Unused(); !slices.Equal(unused, []string{"ec2:*"}) {
		t.Errorf("Unused() = %v", unused)
	}
}

func TestPolicyNeedsTagRoleToCreateATaggedRole(t *testing.T) {
	policy := access.Allow("iam:CreateRole", "iam:GetRole", "iam:ListAttachedRolePolicies")
	c := newClient(t, iam.New(iam.WithPolicy(policy)))
	_, err := c.CreateRole(t.Context(), &awsiam.CreateRoleInput{
		RoleName: new("tagged"), AssumeRolePolicyDocument: new(trustPolicy), Tags: []types.Tag{{Key: new("owner"), Value: new("ci")}},
	})
	if sdkerr.AWSCode(err) != "AccessDenied" || !strings.Contains(err.Error(), "iam:TagRole") {
		t.Fatalf("create with tags = %v, want AccessDenied for iam:TagRole", err)
	}
	if d := policy.Denials(); len(d) != 1 || !slices.Equal(d[0].Missing, []string{"iam:TagRole"}) {
		t.Fatalf("Denials() = %+v", d)
	}
	createRole(t, c, "untagged")
	if _, err := c.GetRole(t.Context(), &awsiam.GetRoleInput{RoleName: new("untagged")}); err != nil {
		t.Fatal(err)
	}
	_, err = c.DeleteRole(t.Context(), &awsiam.DeleteRoleInput{RoleName: new("untagged")})
	if sdkerr.AWSCode(err) != "AccessDenied" || !strings.Contains(err.Error(), "arn:aws:iam::123456789012:role/untagged") {
		t.Fatalf("delete = %v, want AccessDenied on the role", err)
	}
	if unused := policy.Unused(); !slices.Equal(unused, []string{"iam:ListAttachedRolePolicies"}) {
		t.Errorf("Unused() = %v", unused)
	}
}
