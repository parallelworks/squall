package iam_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awsiam "github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/parallelworks/squall/aws/iam"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
	"github.com/parallelworks/squall/sdktest/internal/sdkhttp"
)

const trustPolicy = `{
	"Version": "2012-10-17",
	"Statement": [{"Effect": "Allow", "Principal": {"Service": "ec2.amazonaws.com"}, "Action": "sts:AssumeRole"}]
}`

func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// newClient returns a client for s that does not retry, so each call is one request.
func newClient(t *testing.T, s *iam.Server, opts ...func(*awsiam.Options)) *awsiam.Client {
	t.Helper()
	return awsiam.New(awsiam.Options{
		Region:           "us-east-1",
		BaseEndpoint:     new(serve(t, s)),
		Credentials:      credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
		HTTPClient:       sdkhttp.CopyBodies(awshttp.NewBuildableClient()),
		RetryMaxAttempts: 1,
	}, opts...)
}

func createRole(t *testing.T, c *awsiam.Client, name string) *types.Role {
	t.Helper()
	out, err := c.CreateRole(t.Context(), &awsiam.CreateRoleInput{RoleName: new(name), AssumeRolePolicyDocument: new(trustPolicy)})
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return out.Role
}

func attach(t *testing.T, c *awsiam.Client, role, policy string) error {
	t.Helper()
	_, err := c.AttachRolePolicy(t.Context(), &awsiam.AttachRolePolicyInput{RoleName: new(role), PolicyArn: new(policy)})
	return err
}

// attached lists a role's policy ARNs through the SDK's paginator.
func attached(t *testing.T, c *awsiam.Client, in *awsiam.ListAttachedRolePoliciesInput, limit int32) (arns []string, pages int) {
	t.Helper()
	p := awsiam.NewListAttachedRolePoliciesPaginator(c, in, func(o *awsiam.ListAttachedRolePoliciesPaginatorOptions) { o.Limit = limit })
	for p.HasMorePages() {
		out, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatalf("list attached policies: %v", err)
		}
		pages++
		for _, a := range out.AttachedPolicies {
			if arn := aws.ToString(a.PolicyArn); arn[len(arn)-len(aws.ToString(a.PolicyName)):] != aws.ToString(a.PolicyName) {
				t.Errorf("policy %s is named %s", arn, aws.ToString(a.PolicyName))
			}
			arns = append(arns, aws.ToString(a.PolicyArn))
		}
	}
	return arns, pages
}

func TestRoleLifecycle(t *testing.T) {
	created := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	s := iam.New(iam.WithAccount("111122223333"), iam.WithClock(func() time.Time { return created }))
	c := newClient(t, s)
	out, err := c.CreateRole(t.Context(), &awsiam.CreateRoleInput{
		RoleName: new("builder"), AssumeRolePolicyDocument: new(trustPolicy), Path: new("/ci/"),
		Description: new("Builds release artifacts"), MaxSessionDuration: new(int32(7200)),
		Tags: []types.Tag{{Key: new("team"), Value: new("platform")}, {Key: new("env"), Value: new("ci")}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	r := out.Role
	if aws.ToString(r.Arn) != "arn:aws:iam::111122223333:role/ci/builder" || aws.ToString(r.Path) != "/ci/" ||
		len(aws.ToString(r.RoleId)) != 21 || aws.ToString(r.RoleId)[:4] != "AROA" || !aws.ToTime(r.CreateDate).Equal(created) ||
		aws.ToInt32(r.MaxSessionDuration) != 7200 || len(r.Tags) != 2 || aws.ToString(r.Tags[0].Key) != "env" {
		t.Fatalf("created role = %+v", r)
	}
	if doc, err := url.QueryUnescape(aws.ToString(r.AssumeRolePolicyDocument)); err != nil || doc != trustPolicy {
		t.Fatalf("trust policy = %q, %v; IAM returns it URL-encoded", aws.ToString(r.AssumeRolePolicyDocument), err)
	}

	_, err = c.CreateRole(t.Context(), &awsiam.CreateRoleInput{RoleName: new("BUILDER"), AssumeRolePolicyDocument: new(trustPolicy)})
	if _, ok := errors.AsType[*types.EntityAlreadyExistsException](err); !ok || sdkerr.AWSStatus(err) != http.StatusConflict {
		t.Fatalf("creating it again in another case = %v, want EntityAlreadyExists", err)
	}
	got, err := c.GetRole(t.Context(), &awsiam.GetRoleInput{RoleName: new("Builder")})
	if err != nil || aws.ToString(got.Role.RoleName) != "builder" || aws.ToString(got.Role.Description) != "Builds release artifacts" ||
		got.Role.RoleLastUsed == nil || aws.ToString(got.Role.RoleId) != aws.ToString(r.RoleId) {
		t.Fatalf("get = %+v, %v", got, err)
	}

	const policy = "arn:aws:iam::aws:policy/PowerUserAccess"
	if err := attach(t, c, "builder", policy); err != nil {
		t.Fatalf("attach: %v", err)
	}
	_, err = c.DeleteRole(t.Context(), &awsiam.DeleteRoleInput{RoleName: new("builder")})
	if e, ok := errors.AsType[*types.DeleteConflictException](err); !ok || aws.ToString(e.Message) != "Cannot delete entity, must detach all policies first." {
		t.Fatalf("delete with a policy attached = %v, want DeleteConflict", err)
	}
	if _, err := c.DetachRolePolicy(t.Context(), &awsiam.DetachRolePolicyInput{RoleName: new("builder"), PolicyArn: new(policy)}); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if _, err := c.DeleteRole(t.Context(), &awsiam.DeleteRoleInput{RoleName: new("builder")}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	for _, call := range []func() error{
		func() error {
			_, err := c.GetRole(t.Context(), &awsiam.GetRoleInput{RoleName: new("builder")})
			return err
		},
		func() error {
			_, err := c.DeleteRole(t.Context(), &awsiam.DeleteRoleInput{RoleName: new("builder")})
			return err
		},
		func() error { return attach(t, c, "builder", policy) },
		func() error {
			_, err := c.ListAttachedRolePolicies(t.Context(), &awsiam.ListAttachedRolePoliciesInput{RoleName: new("builder")})
			return err
		},
	} {
		err := call()
		if e, ok := errors.AsType[*types.NoSuchEntityException](err); !ok || aws.ToString(e.Message) != "The role with name builder cannot be found." ||
			sdkerr.AWSStatus(err) != http.StatusNotFound {
			t.Fatalf("a call on the deleted role = %v, want NoSuchEntity", err)
		}
	}
	if roles := s.Roles(); len(roles) != 0 {
		t.Fatalf("Roles() = %+v", roles)
	}
}

func TestAttachedPoliciesPageAndFilter(t *testing.T) {
	s := iam.New(iam.WithAttachedPolicyLimit(8))
	c := newClient(t, s)
	createRole(t, c, "worker")
	policies := []string{
		"arn:aws:iam::aws:policy/AmazonS3ReadOnlyAccess",
		"arn:aws:iam::aws:policy/service-role/AmazonEC2RoleforSSM",
		"arn:aws:iam::aws:policy/AmazonEC2ReadOnlyAccess",
		"arn:aws:iam::aws:policy/service-role/AWSGlueServiceRole",
		"arn:aws:iam::aws:policy/CloudWatchLogsReadOnlyAccess",
		"arn:aws:iam::123456789012:policy/team/WorkerAccess",
		"arn:aws:iam::aws:policy/AmazonSSMReadOnlyAccess",
	}
	if err := s.PutPolicy(policies[5]); err != nil {
		t.Fatal(err)
	}
	for _, p := range append(policies, policies[0]) {
		if err := attach(t, c, "worker", p); err != nil {
			t.Fatalf("attach %s: %v", p, err)
		}
	}
	arns, pages := attached(t, c, &awsiam.ListAttachedRolePoliciesInput{RoleName: new("worker")}, 3)
	if want := slices.Sorted(slices.Values(policies)); !slices.Equal(arns, want) || pages != 3 {
		t.Fatalf("attached = %v in %d pages, want %v in 3", arns, pages, want)
	}
	if arns, _ := attached(t, c, &awsiam.ListAttachedRolePoliciesInput{RoleName: new("worker"), PathPrefix: new("/service-role/")}, 0); len(arns) != 2 {
		t.Fatalf("attached under /service-role/ = %v", arns)
	}
	if r, _ := s.LookupRole("WORKER"); !slices.Equal(r.AttachedPolicies, slices.Sorted(slices.Values(policies))) {
		t.Fatalf("LookupRole = %+v", r)
	}

	if err := attach(t, c, "worker", "arn:aws:iam::aws:policy/IAMReadOnlyAccess"); err != nil {
		t.Fatalf("attach the eighth: %v", err)
	}
	err := attach(t, c, "worker", "arn:aws:iam::aws:policy/AWSBillingReadOnlyAccess")
	if e, ok := errors.AsType[*types.LimitExceededException](err); !ok || aws.ToString(e.Message) != "Cannot exceed quota for PoliciesPerRole: 8" {
		t.Fatalf("attach the ninth = %v, want LimitExceeded", err)
	}
	err = attach(t, c, "worker", "arn:aws:iam::123456789012:policy/Missing")
	if _, ok := errors.AsType[*types.NoSuchEntityException](err); !ok {
		t.Fatalf("attach a policy nobody put = %v, want NoSuchEntity", err)
	}
	err = attach(t, c, "worker", "AmazonS3ReadOnlyAccess")
	if e, ok := errors.AsType[*types.InvalidInputException](err); !ok || aws.ToString(e.Message) != "ARN AmazonS3ReadOnlyAccess is not valid." {
		t.Fatalf("attach a policy by name = %v, want InvalidInput", err)
	}
	err = attach(t, c, "worker", "ReadOnlyAccess")
	if sdkerr.AWSCode(err) != "ValidationError" {
		t.Fatalf("attach a short policy name = %v, want ValidationError for its length", err)
	}
	_, err = c.DetachRolePolicy(t.Context(), &awsiam.DetachRolePolicyInput{RoleName: new("worker"), PolicyArn: new("arn:aws:iam::aws:policy/AdministratorAccess")})
	if e, ok := errors.AsType[*types.NoSuchEntityException](err); !ok || aws.ToString(e.Message) != "Policy arn:aws:iam::aws:policy/AdministratorAccess was not found." {
		t.Fatalf("detach a policy the role lacks = %v", err)
	}
	_, err = c.AttachRolePolicy(t.Context(), &awsiam.AttachRolePolicyInput{RoleName: new("worker"), PolicyArn: new("arn:aws:iam:::policy/NoAccount")})
	if _, ok := errors.AsType[*types.InvalidInputException](err); !ok {
		t.Fatalf("attach a malformed ARN = %v, want InvalidInput", err)
	}
}

func TestCreateRoleChecksItsInput(t *testing.T) {
	c := newClient(t, iam.New())
	for _, tc := range []struct {
		name string
		in   *awsiam.CreateRoleInput
		code string
	}{
		{"a trust policy with a resource", &awsiam.CreateRoleInput{RoleName: new("r"), AssumeRolePolicyDocument: new(`{"Statement": [{"Effect": "Allow",
"Principal": {"Service": "ec2.amazonaws.com"}, "Action": "sts:AssumeRole", "Resource": "*"}]}`)}, "MalformedPolicyDocument"},
		{"a trust policy that is not JSON", &awsiam.CreateRoleInput{RoleName: new("r"), AssumeRolePolicyDocument: new("Allow ec2")}, "MalformedPolicyDocument"},
		{"a long name", &awsiam.CreateRoleInput{RoleName: new(strings.Repeat("r", 65)), AssumeRolePolicyDocument: new(trustPolicy)}, "ValidationError"},
		{"a long session", &awsiam.CreateRoleInput{RoleName: new("r"), AssumeRolePolicyDocument: new(trustPolicy), MaxSessionDuration: new(int32(86400))}, "ValidationError"},
		{"duplicate tags", &awsiam.CreateRoleInput{
			RoleName: new("r"), AssumeRolePolicyDocument: new(trustPolicy),
			Tags: []types.Tag{{Key: new("Owner"), Value: new("a")}, {Key: new("owner"), Value: new("b")}},
		}, "InvalidInput"},
		{"a permissions boundary", &awsiam.CreateRoleInput{
			RoleName: new("r"), AssumeRolePolicyDocument: new(trustPolicy),
			PermissionsBoundary: new("arn:aws:iam::aws:policy/PowerUserAccess"),
		}, "InvalidInput"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.CreateRole(t.Context(), tc.in)
			if sdkerr.AWSCode(err) != tc.code || sdkerr.AWSStatus(err) != http.StatusBadRequest {
				t.Fatalf("create = %v, want 400 %s", err, tc.code)
			}
		})
	}
}

func TestEndpointFromTheEnvironment(t *testing.T) {
	for _, variable := range []string{"AWS_ENDPOINT_URL_IAM", "AWS_ENDPOINT_URL"} {
		t.Run(variable, func(t *testing.T) {
			s := iam.New()
			dir := t.TempDir()
			t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
			t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
			t.Setenv("AWS_ACCESS_KEY_ID", "AKID")
			t.Setenv("AWS_SECRET_ACCESS_KEY", "SECRET")
			t.Setenv("AWS_REGION", "eu-central-1")
			for _, unset := range []string{
				"AWS_ENDPOINT_URL_IAM", "AWS_ENDPOINT_URL", "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "AWS_PROFILE",
				"AWS_DEFAULT_PROFILE", "AWS_USE_FIPS_ENDPOINT", "AWS_USE_DUALSTACK_ENDPOINT", "AWS_CA_BUNDLE", "AWS_SESSION_TOKEN",
			} {
				t.Setenv(unset, "")
			}
			t.Setenv(variable, serve(t, s))
			cfg, err := config.LoadDefaultConfig(t.Context(), config.WithHTTPClient(sdkhttp.CopyBodies(awshttp.NewBuildableClient())))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := awsiam.NewFromConfig(cfg).CreateRole(t.Context(), &awsiam.CreateRoleInput{RoleName: new("from-env"), AssumeRolePolicyDocument: new(trustPolicy)}); err != nil {
				t.Fatalf("create: %v", err)
			}
			if _, ok := s.LookupRole("from-env"); !ok {
				t.Fatalf("the role is not on the server %s names", variable)
			}
		})
	}
}

func TestPutRoleSeedsARoleTheAPISees(t *testing.T) {
	s := iam.New()
	seeded, err := s.PutRole(iam.Role{
		Name: "Existing", AssumeRolePolicyDocument: trustPolicy, Description: "Runs nightly checks",
		AttachedPolicies: []string{"arn:aws:iam::aws:policy/PowerUserAccess"},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(t, s)
	got, err := c.GetRole(t.Context(), &awsiam.GetRoleInput{RoleName: new("Existing")})
	if err != nil || aws.ToString(got.Role.Arn) != seeded.ARN || aws.ToString(got.Role.Description) != "Runs nightly checks" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if arns, _ := attached(t, c, &awsiam.ListAttachedRolePoliciesInput{RoleName: new("Existing")}, 0); !slices.Equal(arns, seeded.AttachedPolicies) {
		t.Fatalf("attached = %v", arns)
	}
}
