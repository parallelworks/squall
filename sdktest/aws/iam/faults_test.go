package iam_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awsiam "github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/iam"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

const (
	ownerPrefix = "owner:"
	readOnly    = "arn:aws:iam::aws:policy/ReadOnlyAccess"
)

// ensureRole makes a role owned by owner, or adopts the one an earlier
// attempt made, as code that must not leak roles does: the description
// carries the owner, so a role of the name another owner holds is refused.
func ensureRole(ctx context.Context, c *awsiam.Client, name, owner string) (string, error) {
	out, err := c.CreateRole(ctx, &awsiam.CreateRoleInput{
		RoleName: new(name), AssumeRolePolicyDocument: new(trustPolicy), Description: new(ownerPrefix + owner),
	})
	var arn string
	switch _, exists := errors.AsType[*types.EntityAlreadyExistsException](err); {
	case err == nil:
		arn = aws.ToString(out.Role.Arn)
	case exists:
		got, err := c.GetRole(ctx, &awsiam.GetRoleInput{RoleName: new(name)})
		if err != nil {
			return "", err
		}
		if held, _ := strings.CutPrefix(aws.ToString(got.Role.Description), ownerPrefix); held != owner {
			return "", fmt.Errorf("role %s belongs to %q", name, held)
		}
		arn = aws.ToString(got.Role.Arn)
	default:
		return "", err
	}
	_, err = c.AttachRolePolicy(ctx, &awsiam.AttachRolePolicyInput{RoleName: new(name), PolicyArn: new(readOnly)})
	return arn, err
}

func TestALostCreateIsAdoptedByItsOwner(t *testing.T) {
	faults := fault.New().Add(
		fault.Rule{Method: "iam.CreateRole", Resource: "ws-role", Nth: 1, Fault: fault.LoseResponse()},
		fault.Rule{Method: "iam.AttachRolePolicy", Nth: 1, Fault: fault.FailAfter(http.StatusInternalServerError)},
	)
	s := iam.New(iam.WithFaults(faults))
	c := newClient(t, s)
	if _, err := ensureRole(t.Context(), c, "ws-role", "rec-1"); err == nil {
		t.Fatal("a lost create succeeded")
	}
	if _, ok := s.LookupRole("ws-role"); !ok {
		t.Fatal("a lost create did not take effect")
	}
	if _, err := ensureRole(t.Context(), c, "ws-role", "rec-1"); sdkerr.AWSCode(err) != "ServiceFailure" || sdkerr.AWSStatus(err) != http.StatusInternalServerError {
		t.Fatalf("an attach that fails after taking effect = %v", err)
	}
	arn, err := ensureRole(t.Context(), c, "ws-role", "rec-1")
	if r, _ := s.LookupRole("ws-role"); err != nil || arn != r.ARN || !slices.Equal(r.AttachedPolicies, []string{readOnly}) {
		t.Fatalf("ensure again = %s, %v; role %+v", arn, err, r)
	}
	if _, err := ensureRole(t.Context(), c, "WS-ROLE", "rec-2"); err == nil || !strings.Contains(err.Error(), `belongs to "rec-1"`) {
		t.Fatalf("another owner's ensure = %v", err)
	}
	if got := faults.Injected(); len(got) != 2 || got[0].Call.Resource != "ws-role" {
		t.Fatalf("injected = %v", got)
	}
}

type noBackoff struct{}

func (noBackoff) BackoffDelay(int, error) (time.Duration, error) { return 0, nil }

func TestTheSDKRetriesThrottling(t *testing.T) {
	const principal = "arn:aws:iam::123456789012:user/ci"
	faults := fault.New().Add(fault.Rule{Method: "iam.SimulatePrincipalPolicy", Nth: 1, Fault: fault.RateLimited()})
	s := iam.New(iam.WithFaults(faults), iam.WithPrincipal(principal, access.Allow("ec2:*")))
	c := newClient(t, s, func(o *awsiam.Options) {
		o.RetryMaxAttempts = 0
		o.Retryer = retry.NewStandard(func(so *retry.StandardOptions) { so.MaxAttempts, so.Backoff = 3, noBackoff{} })
	})
	if got, _, err := denied(t, c, principal, []string{"ec2:RunInstances", "s3:GetObject"}, 0); err != nil || !slices.Equal(got, []string{"s3:GetObject"}) {
		t.Fatalf("a throttled simulation = %v, %v; the SDK retries Throttling", got, err)
	}
	if got := faults.Injected(); len(got) != 1 || got[0].Call.Resource != principal {
		t.Fatalf("injected = %v", got)
	}

	always := iam.New(iam.WithFaults(fault.New().Add(fault.Rule{Method: "iam.GetRole", Fault: fault.RateLimited()})))
	_, err := newClient(t, always).GetRole(t.Context(), &awsiam.GetRoleInput{RoleName: new("any")})
	if sdkerr.AWSCode(err) != "Throttling" || sdkerr.AWSStatus(err) != http.StatusBadRequest {
		t.Fatalf("a throttled get = %v, want 400 Throttling", err)
	}
}
