package sts_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awssts "github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/parallelworks/squall/aws/sts"
	"github.com/parallelworks/squall/fault"
)

// Code that checks which account its keys reach compares GetCallerIdentity's
// account with the one it expects, and turns STS's refusal of a key into a
// reason a person can act on. A fault stands in for the refused key.
func Example() {
	ctx := context.Background()
	faults := fault.New().Add(fault.Rule{
		Method: "sts.GetCallerIdentity", Resource: "AKIAREVOKED",
		Fault: fault.Reject(http.StatusForbidden, "InvalidClientTokenId").WithMessage("The security token included in the request is invalid."),
	})
	srv := httptest.NewServer(sts.New(sts.WithFaults(faults),
		sts.WithCaller(sts.Identity{Account: "111122223333", ARN: "arn:aws:iam::111122223333:user/ci", UserID: "AIDACKCEVSQ6C2EXAMPLE"})))
	defer srv.Close()

	for _, key := range []string{"AKIAEXAMPLE", "AKIAREVOKED"} {
		client := awssts.New(awssts.Options{
			Region:           "us-east-1",
			BaseEndpoint:     aws.String(srv.URL),
			Credentials:      credentials.NewStaticCredentialsProvider(key, "SECRET", ""),
			RetryMaxAttempts: 1,
		})
		out, err := client.GetCallerIdentity(ctx, &awssts.GetCallerIdentityInput{})
		if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
			fmt.Println(key, "refused:", apiErr.ErrorCode())
			continue
		}
		fmt.Println(key, "reaches", aws.ToString(out.Account), aws.ToString(out.Arn))
	}
	// Output:
	// AKIAEXAMPLE reaches 111122223333 arn:aws:iam::111122223333:user/ci
	// AKIAREVOKED refused: InvalidClientTokenId
}
