package iam_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awsiam "github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
	awssts "github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/iam"
	"github.com/parallelworks/squall/aws/sts"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
	"github.com/parallelworks/squall/sdktest/internal/sdkhttp"
)

const callerARN = "arn:aws:iam::111122223333:user/automation/provisioner"

// actions returns n action names, alternating between ec2 and s3.
func actions(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("ec2:Action%03d", i)
		if i%2 == 1 {
			out[i] = fmt.Sprintf("s3:Action%03d", i)
		}
	}
	return out
}

// denied simulates names for principal through the SDK's paginator and
// returns the actions not allowed and the pages it took.
func denied(t *testing.T, c awsiam.SimulatePrincipalPolicyAPIClient, principal string, names []string, limit int32) ([]string, int, error) {
	t.Helper()
	p := awsiam.NewSimulatePrincipalPolicyPaginator(c, &awsiam.SimulatePrincipalPolicyInput{PolicySourceArn: new(principal), ActionNames: names},
		func(o *awsiam.SimulatePrincipalPolicyPaginatorOptions) { o.Limit = limit })
	var out []string
	pages := 0
	for p.HasMorePages() {
		page, err := p.NextPage(t.Context())
		if err != nil {
			return nil, pages, err
		}
		pages++
		if page.IsTruncated != (page.Marker != nil) {
			t.Errorf("page %d: IsTruncated %v with Marker %v", pages, page.IsTruncated, page.Marker)
		}
		for _, r := range page.EvaluationResults {
			if aws.ToString(r.EvalResourceName) != "*" {
				t.Errorf("%s evaluated on %s", aws.ToString(r.EvalActionName), aws.ToString(r.EvalResourceName))
			}
			if r.EvalDecision != types.PolicyEvaluationDecisionTypeAllowed {
				out = append(out, aws.ToString(r.EvalActionName))
			}
		}
	}
	return out, pages, nil
}

// pageSizes records how many results each SimulatePrincipalPolicy response held.
type pageSizes struct {
	c     *awsiam.Client
	sizes []int
}

func (p *pageSizes) SimulatePrincipalPolicy(ctx context.Context, in *awsiam.SimulatePrincipalPolicyInput, opts ...func(*awsiam.Options)) (*awsiam.SimulatePrincipalPolicyOutput, error) {
	out, err := p.c.SimulatePrincipalPolicy(ctx, in, opts...)
	if err == nil {
		p.sizes = append(p.sizes, len(out.EvaluationResults))
	}
	return out, err
}

// The caller's identity comes from STS, and its permissions from the policy
// the test grants that principal in IAM, as a credentials check sees them.
func TestCredentialCheckSimulatesTheCallersPermissions(t *testing.T) {
	stsServer := sts.New(sts.WithCaller(sts.Identity{Account: "111122223333", ARN: callerARN, UserID: "AIDACKCEVSQ6C2EXAMPLE"}))
	iamServer := iam.New(iam.WithAccount("111122223333"), iam.WithPrincipal(callerARN, access.Allow("ec2:*", "iam:SimulatePrincipalPolicy")))
	cfg := aws.Config{
		Region:           "us-west-2",
		Credentials:      credentials.NewStaticCredentialsProvider("AKIAEXAMPLE", "SECRET", ""),
		HTTPClient:       sdkhttp.CopyBodies(awshttp.NewBuildableClient()),
		RetryMaxAttempts: 1,
	}
	stsClient := awssts.NewFromConfig(cfg, func(o *awssts.Options) { o.BaseEndpoint = new(serve(t, stsServer)) })
	iamClient := awsiam.NewFromConfig(cfg, func(o *awsiam.Options) { o.BaseEndpoint = new(serve(t, iamServer)) })

	caller, err := stsClient.GetCallerIdentity(t.Context(), &awssts.GetCallerIdentityInput{})
	if err != nil || aws.ToString(caller.Account) != "111122223333" {
		t.Fatalf("caller = %+v, %v", caller, err)
	}
	names := append([]string{"iam:SimulatePrincipalPolicy"}, actions(149)...)
	sizes := &pageSizes{c: iamClient}
	got, pages, err := denied(t, sizes, aws.ToString(caller.Arn), names, 0)
	if err != nil {
		t.Fatalf("simulate: %v", err)
	}
	var want []string
	for _, a := range names {
		if strings.HasPrefix(a, "s3:") {
			want = append(want, a)
		}
	}
	if !slices.Equal(got, want) || pages != 2 || !slices.Equal(sizes.sizes, []int{100, 50}) {
		t.Fatalf("denied %v in pages of %v, want %v in pages of 100 and 50", got, sizes.sizes, want)
	}

	if got, pages, err := denied(t, iamClient, aws.ToString(caller.Arn), names, 40); err != nil || len(got) != len(want) || pages != 4 {
		t.Fatalf("with MaxItems 40: denied %d in %d pages, %v", len(got), pages, err)
	}
}

// A Deny statement in one of the role's inline policies wins over the
// grant, on every page the SDK's paginator reads.
func TestAnExplicitDenyWinsOverTheGrant(t *testing.T) {
	const guardrails = `{
  "Version": "2012-10-17",
  "Statement": [
    {"Sid": "NoTeardown", "Effect": "Deny", "Action": ["ec2:Terminate*", "ec2:Delete*"], "Resource": "*"}
  ]
}`
	s := iam.New()
	c := newClient(t, s)
	role := aws.ToString(createRole(t, c, "Builder").Arn)
	if err := s.PutPrincipal(role, access.Allow("ec2:*")); err != nil {
		t.Fatal(err)
	}
	if err := s.PutPrincipalPolicy(role, "Guardrails", guardrails); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 150)
	want := make([]types.PolicyEvaluationDecisionType, len(names))
	for i := range names {
		switch i % 30 {
		case 29:
			names[i], want[i] = "ec2:TerminateInstances", types.PolicyEvaluationDecisionTypeExplicitDeny
		case 14:
			names[i], want[i] = "s3:DeleteBucket", types.PolicyEvaluationDecisionTypeImplicitDeny
		default:
			names[i], want[i] = fmt.Sprintf("ec2:Action%03d", i), types.PolicyEvaluationDecisionTypeAllowed
		}
	}
	p := awsiam.NewSimulatePrincipalPolicyPaginator(c, &awsiam.SimulatePrincipalPolicyInput{PolicySourceArn: &role, ActionNames: names},
		func(o *awsiam.SimulatePrincipalPolicyPaginatorOptions) { o.Limit = 40 })
	var got []types.EvaluationResult
	pages := 0
	for p.HasMorePages() {
		page, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatalf("page %d: %v", pages+1, err)
		}
		pages++
		got = append(got, page.EvaluationResults...)
	}
	if len(got) != len(names) || pages != 4 {
		t.Fatalf("%d results in %d pages, want %d in 4", len(got), pages, len(names))
	}
	for i, r := range got {
		if aws.ToString(r.EvalActionName) != names[i] || r.EvalDecision != want[i] {
			t.Errorf("result %d = %s %s, want %s %s", i, aws.ToString(r.EvalActionName), r.EvalDecision, names[i], want[i])
		}
		if want[i] != types.PolicyEvaluationDecisionTypeExplicitDeny {
			if len(r.MatchedStatements) != 0 {
				t.Errorf("%s matched %d statements", names[i], len(r.MatchedStatements))
			}
			continue
		}
		if len(r.MatchedStatements) != 1 {
			t.Fatalf("%s matched %d statements, want the Deny", names[i], len(r.MatchedStatements))
		}
		st := r.MatchedStatements[0]
		if aws.ToString(st.SourcePolicyId) != "Guardrails" || st.SourcePolicyType != types.PolicySourceTypeRole ||
			st.StartPosition == nil || *st.StartPosition != (types.Position{Line: 3, Column: 17}) ||
			st.EndPosition == nil || *st.EndPosition != (types.Position{Line: 4, Column: 106}) {
			t.Errorf("%s matched %s %s from %+v to %+v", names[i], aws.ToString(st.SourcePolicyId), st.SourcePolicyType, st.StartPosition, st.EndPosition)
		}
	}
}

func TestSimulationOfRolesAndUnknownPrincipals(t *testing.T) {
	s := iam.New()
	c := newClient(t, s)
	role := createRole(t, c, "Plain")
	if got, _, err := denied(t, c, aws.ToString(role.Arn), []string{"s3:GetObject", "ec2:RunInstances"}, 0); err != nil || len(got) != 2 {
		t.Fatalf("a role with no grant: denied %v, %v; want both", got, err)
	}
	if err := s.PutPrincipal(aws.ToString(role.Arn), access.Allow("s3:Get*")); err != nil {
		t.Fatal(err)
	}
	if got, _, err := denied(t, c, aws.ToString(role.Arn), []string{"s3:GetObject", "ec2:RunInstances"}, 0); err != nil || !slices.Equal(got, []string{"ec2:RunInstances"}) {
		t.Fatalf("a role granted s3:Get*: denied %v, %v", got, err)
	}
	if err := s.PutPrincipal("arn:aws:iam::123456789012:group/admins", nil); err != nil {
		t.Fatal(err)
	}
	if got, _, err := denied(t, c, "arn:aws:iam::123456789012:group/Admins", []string{"iam:DeleteRole"}, 0); err != nil || len(got) != 0 {
		t.Fatalf("a group with every grant: denied %v, %v", got, err)
	}

	for _, tc := range []struct {
		name, principal string
		actions         []string
		check           func(error) bool
	}{
		{"an unknown user", "arn:aws:iam::123456789012:user/nobody", []string{"s3:GetObject"}, is[*types.NoSuchEntityException]},
		{"an assumed role", "arn:aws:sts::123456789012:assumed-role/Plain/session", []string{"s3:GetObject"}, is[*types.InvalidInputException]},
		{"a wildcard", aws.ToString(role.Arn), []string{"s3:GetObject", "s3:*"}, is[*types.InvalidInputException]},
		{"a pattern", aws.ToString(role.Arn), []string{"s3:Get?bject"}, is[*types.InvalidInputException]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := denied(t, c, tc.principal, tc.actions, 0); !tc.check(err) {
				t.Fatalf("simulate = %v", err)
			}
		})
	}
	if _, _, err := denied(t, c, aws.ToString(role.Arn), []string{"s3:GetObject"}, 1001); sdkerr.AWSCode(err) != "ValidationError" {
		t.Fatalf("simulate with MaxItems 1001 = %v", err)
	}
}

func is[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}
