package sts_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awssts "github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/parallelworks/squall/aws/sts"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
	"github.com/parallelworks/squall/sdktest/internal/sdkhttp"
)

func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// newClient returns a client for url with the access key key that does not
// retry, so each call is one request.
func newClient(url, key string) *awssts.Client {
	return awssts.New(awssts.Options{
		Region:           "eu-west-1",
		BaseEndpoint:     new(url),
		Credentials:      credentials.NewStaticCredentialsProvider(key, "SECRET", ""),
		HTTPClient:       sdkhttp.CopyBodies(awshttp.NewBuildableClient()),
		RetryMaxAttempts: 1,
	})
}

func TestCallerIdentityFollowsTheAccessKey(t *testing.T) {
	ci := sts.Identity{Account: "111122223333", ARN: "arn:aws:iam::111122223333:user/ci", UserID: "AIDACKCEVSQ6C2EXAMPLE"}
	session := sts.Identity{Account: "444455556666", ARN: "arn:aws:sts::444455556666:assumed-role/deploy/job-7", UserID: "AROA3XFRBF535PLBIFPI4:job-7"}
	url := serve(t, sts.New(sts.WithCaller(ci), sts.WithAccessKey("ASIASESSION", session)))
	for key, want := range map[string]sts.Identity{"AKIAANYKEY": ci, "ASIASESSION": session} {
		out, err := newClient(url, key).GetCallerIdentity(t.Context(), &awssts.GetCallerIdentityInput{})
		if err != nil {
			t.Fatalf("GetCallerIdentity with %s: %v", key, err)
		}
		if got := (sts.Identity{Account: aws.ToString(out.Account), ARN: aws.ToString(out.Arn), UserID: aws.ToString(out.UserId)}); got != want {
			t.Errorf("GetCallerIdentity with %s = %+v, want %+v", key, got, want)
		}
	}
}

func TestFaultsStandInForRefusedKeys(t *testing.T) {
	faults := fault.New().Add(
		fault.Rule{Method: "sts.GetCallerIdentity", Resource: "AKIAREVOKED", Fault: fault.Reject(http.StatusForbidden, "InvalidClientTokenId")},
		fault.Rule{Method: "sts.GetCallerIdentity", Resource: "AKIAWRONGSECRET", Fault: fault.Reject(http.StatusForbidden, "SignatureDoesNotMatch")},
		fault.Rule{Method: "sts.GetCallerIdentity", Resource: "AKIABUSY", Fault: fault.RateLimited()},
	)
	url := serve(t, sts.New(sts.WithFaults(faults)))
	for key, code := range map[string]string{"AKIAREVOKED": "InvalidClientTokenId", "AKIAWRONGSECRET": "SignatureDoesNotMatch", "AKIABUSY": "Throttling"} {
		_, err := newClient(url, key).GetCallerIdentity(t.Context(), &awssts.GetCallerIdentityInput{})
		if sdkerr.AWSCode(err) != code {
			t.Errorf("GetCallerIdentity with %s = %v, want %s", key, err, code)
		}
	}
	if _, err := newClient(url, "AKIAGOOD").GetCallerIdentity(t.Context(), &awssts.GetCallerIdentityInput{}); err != nil {
		t.Fatalf("GetCallerIdentity with another key: %v", err)
	}
}

func TestOtherActionsAreNotFound(t *testing.T) {
	_, err := newClient(serve(t, sts.New()), "AKID").AssumeRole(t.Context(), &awssts.AssumeRoleInput{
		RoleArn: new("arn:aws:iam::123456789012:role/deploy"), RoleSessionName: new("job"),
	})
	if sdkerr.AWSCode(err) != "InvalidAction" || sdkerr.AWSStatus(err) != http.StatusNotFound {
		t.Fatalf("AssumeRole = %v, want 404 InvalidAction", err)
	}
}

func TestEndpointFromTheEnvironment(t *testing.T) {
	url := serve(t, sts.New())
	for _, variable := range []string{"AWS_ENDPOINT_URL_STS", "AWS_ENDPOINT_URL"} {
		t.Run(variable, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
			t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
			t.Setenv("AWS_ACCESS_KEY_ID", "AKID")
			t.Setenv("AWS_SECRET_ACCESS_KEY", "SECRET")
			t.Setenv("AWS_REGION", "ap-southeast-2")
			for _, unset := range []string{
				"AWS_ENDPOINT_URL_STS", "AWS_ENDPOINT_URL", "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "AWS_PROFILE",
				"AWS_DEFAULT_PROFILE", "AWS_USE_FIPS_ENDPOINT", "AWS_USE_DUALSTACK_ENDPOINT", "AWS_CA_BUNDLE", "AWS_SESSION_TOKEN",
			} {
				t.Setenv(unset, "")
			}
			t.Setenv(variable, url)
			cfg, err := config.LoadDefaultConfig(t.Context(), config.WithHTTPClient(sdkhttp.CopyBodies(awshttp.NewBuildableClient())))
			if err != nil {
				t.Fatal(err)
			}
			out, err := awssts.NewFromConfig(cfg).GetCallerIdentity(t.Context(), &awssts.GetCallerIdentityInput{})
			if err != nil || aws.ToString(out.Account) != "123456789012" {
				t.Fatalf("GetCallerIdentity = %+v, %v", out, err)
			}
		})
	}
}
