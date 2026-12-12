package sagemaker_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awssm "github.com/aws/aws-sdk-go-v2/service/sagemaker"
	"github.com/aws/aws-sdk-go-v2/service/sagemaker/types"

	"github.com/parallelworks/squall/aws/sagemaker"
)

// A domain held in transition shows Pending until the test settles it, and
// refuses deletion while it still has a user profile, so teardown has to go
// in order.
func Example() {
	ctx := context.Background()
	s := sagemaker.New(sagemaker.WithSettleAfter(-1))
	srv := httptest.NewServer(s)
	defer srv.Close()

	client := awssm.NewFromConfig(aws.Config{
		Region:           "us-east-1",
		BaseEndpoint:     aws.String(srv.URL),
		Credentials:      credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
		RetryMaxAttempts: 1,
	})
	created, err := client.CreateDomain(ctx, &awssm.CreateDomainInput{
		DomainName:          aws.String("studio"),
		AuthMode:            types.AuthModeIam,
		DefaultUserSettings: &types.UserSettings{ExecutionRole: aws.String("arn:aws:iam::123456789012:role/studio")},
		VpcId:               aws.String("vpc-0a1"),
		SubnetIds:           []string{"subnet-0a1"},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	domain := &awssm.DescribeDomainInput{DomainId: created.DomainId}
	d, _ := client.DescribeDomain(ctx, domain)
	fmt.Println(aws.ToString(d.DomainId), d.Status)
	s.Settle()
	d, _ = client.DescribeDomain(ctx, domain)
	fmt.Println(aws.ToString(d.DomainId), d.Status)

	_, _ = client.CreateUserProfile(ctx, &awssm.CreateUserProfileInput{DomainId: created.DomainId, UserProfileName: aws.String("default-user")})
	s.Settle()
	_, err = client.DeleteDomain(ctx, &awssm.DeleteDomainInput{DomainId: created.DomainId})
	fmt.Println("delete with a profile is refused:", errors.As(err, new(*types.ResourceInUse)))
	// Output:
	// d-000000000001 Pending
	// d-000000000001 InService
	// delete with a profile is refused: true
}
