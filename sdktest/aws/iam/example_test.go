package iam_test

import (
	"context"
	"fmt"
	"net/http/httptest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awsiam "github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"
	awssts "github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/iam"
	"github.com/parallelworks/squall/aws/sts"
)

// A credentials check asks STS who the keys belong to, then simulates that
// principal's policies for the actions it needs. The test grants the
// principal its permissions with an access policy, so the check finds what
// is missing. One aws.Config reaches both stand-ins through each client's
// base endpoint.
func Example() {
	ctx := context.Background()
	const principal = "arn:aws:iam::111122223333:user/ci"
	stsSrv := httptest.NewServer(sts.New(sts.WithCaller(sts.Identity{Account: "111122223333", ARN: principal, UserID: "AIDACKCEVSQ6C2EXAMPLE"})))
	defer stsSrv.Close()
	iamSrv := httptest.NewServer(iam.New(iam.WithAccount("111122223333"),
		iam.WithPrincipal(principal, access.Allow("ec2:Describe*", "ec2:RunInstances"))))
	defer iamSrv.Close()

	cfg := aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("AKID", "SECRET", "")}
	stsClient := awssts.NewFromConfig(cfg, func(o *awssts.Options) { o.BaseEndpoint = aws.String(stsSrv.URL) })
	iamClient := awsiam.NewFromConfig(cfg, func(o *awsiam.Options) { o.BaseEndpoint = aws.String(iamSrv.URL) })

	caller, err := stsClient.GetCallerIdentity(ctx, &awssts.GetCallerIdentityInput{})
	if err != nil {
		panic(err)
	}
	fmt.Println("account:", aws.ToString(caller.Account))
	p := awsiam.NewSimulatePrincipalPolicyPaginator(iamClient, &awsiam.SimulatePrincipalPolicyInput{
		PolicySourceArn: caller.Arn,
		ActionNames:     []string{"ec2:DescribeImages", "ec2:RunInstances", "ec2:TerminateInstances"},
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			panic(err)
		}
		for _, r := range page.EvaluationResults {
			if r.EvalDecision != types.PolicyEvaluationDecisionTypeAllowed {
				fmt.Println("missing:", aws.ToString(r.EvalActionName), r.EvalDecision)
			}
		}
	}
	// Output:
	// account: 111122223333
	// missing: ec2:TerminateInstances implicitDeny
}
