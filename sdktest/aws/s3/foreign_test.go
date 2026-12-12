package s3_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/parallelworks/squall/aws/s3"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

func TestAForeignBucketThatGrantsListBucket(t *testing.T) {
	s := s3.New()
	if err := s.PutForeignBucket("shared-data", "us-west-2", "s3:ListBucket"); err != nil {
		t.Fatal(err)
	}
	url := serve(t, s)
	east, west := clientAt(url, "us-east-1"), clientAt(url, "us-west-2")
	create(t, west, "shared-mine")
	bucket := aws.String("shared-data")

	head, err := west.HeadBucket(t.Context(), &awss3.HeadBucketInput{Bucket: bucket})
	if err != nil || aws.ToString(head.BucketRegion) != "us-west-2" {
		t.Fatalf("head = %+v, %v", head, err)
	}
	if _, err := east.HeadBucket(t.Context(), &awss3.HeadBucketInput{Bucket: bucket}); sdkerr.AWSCode(err) != "MovedPermanently" {
		t.Fatalf("head from another region = %v", err)
	}
	if out, err := west.ListObjectsV2(t.Context(), &awss3.ListObjectsV2Input{Bucket: bucket}); err != nil || len(out.Contents) != 0 {
		t.Fatalf("list objects = %+v, %v", out, err)
	}

	for _, in := range []*awss3.ListBucketsInput{
		{},
		{BucketRegion: aws.String("us-west-2")},
		{Prefix: aws.String("shared-")},
		{Prefix: aws.String("shared-"), BucketRegion: aws.String("us-west-2"), MaxBuckets: aws.Int32(1)},
	} {
		var names []string
		for p := awss3.NewListBucketsPaginator(west, in); p.HasMorePages(); {
			page, err := p.NextPage(t.Context())
			if err != nil {
				t.Fatalf("list %+v: %v", in, err)
			}
			for _, b := range page.Buckets {
				names = append(names, aws.ToString(b.Name))
			}
		}
		if !slices.Equal(names, []string{"shared-mine"}) {
			t.Errorf("list %+v = %v, want only the account's own bucket", in, names)
		}
	}

	for name, call := range map[string]func() error{
		"get object": func() error {
			_, err := west.GetObject(t.Context(), &awss3.GetObjectInput{Bucket: bucket, Key: aws.String("k")})
			return err
		},
		"tagging": func() error {
			_, err := west.GetBucketTagging(t.Context(), &awss3.GetBucketTaggingInput{Bucket: bucket})
			return err
		},
		"versions": func() error {
			_, err := west.ListObjectVersions(t.Context(), &awss3.ListObjectVersionsInput{Bucket: bucket})
			return err
		},
		"put object": func() error {
			_, err := west.PutObject(t.Context(), &awss3.PutObjectInput{Bucket: bucket, Key: aws.String("k"), Body: strings.NewReader("x")})
			return err
		},
		"delete objects": func() error {
			_, err := west.DeleteObjects(t.Context(), &awss3.DeleteObjectsInput{Bucket: bucket, Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("k")}}}})
			return err
		},
		"delete": func() error {
			_, err := west.DeleteBucket(t.Context(), &awss3.DeleteBucketInput{Bucket: bucket})
			return err
		},
	} {
		if err := call(); sdkerr.AWSCode(err) != "AccessDenied" || sdkerr.AWSStatus(err) != http.StatusForbidden {
			t.Errorf("%s = %v, want 403 AccessDenied", name, err)
		}
	}
	_, err = west.HeadObject(t.Context(), &awss3.HeadObjectInput{Bucket: bucket, Key: aws.String("k")})
	if re, ok := errors.AsType[*awshttp.ResponseError](err); !ok || re.HTTPStatusCode() != http.StatusForbidden || re.Response.Header.Get("x-amz-bucket-region") != "" {
		t.Errorf("head object = %v, want 403 without the bucket's region", err)
	}
	in := &awss3.CreateBucketInput{Bucket: bucket, CreateBucketConfiguration: &types.CreateBucketConfiguration{LocationConstraint: "us-west-2"}}
	if _, err := west.CreateBucket(t.Context(), in); sdkerr.AWSCode(err) != "BucketAlreadyExists" {
		t.Fatalf("create = %v", err)
	}
	if _, ok := s.LookupBucket("shared-data"); ok || len(s.Buckets()) != 1 {
		t.Fatalf("buckets = %+v, want only the account's own", s.Buckets())
	}
}

func TestAForeignBucketsGrantsAreReadsOnly(t *testing.T) {
	s := s3.New()
	if err := s.PutForeignBucket("theirs", "us-east-1", "s3:PutObject"); err == nil {
		t.Fatal("a grant of a write was taken")
	}
	if err := s.PutForeignBucket("theirs", "us-east-1", "s3:get*"); err != nil {
		t.Fatal(err)
	}
	c := newClient(t, s, "us-east-1")
	bucket := aws.String("theirs")
	if _, err := c.GetBucketTagging(t.Context(), &awss3.GetBucketTaggingInput{Bucket: bucket}); sdkerr.AWSCode(err) != "NoSuchTagSet" {
		t.Fatalf("granted tagging = %v, want NoSuchTagSet", err)
	}
	if out, err := c.GetBucketVersioning(t.Context(), &awss3.GetBucketVersioningInput{Bucket: bucket}); err != nil || out.Status != "" {
		t.Fatalf("granted versioning = %+v, %v", out, err)
	}
	if _, err := c.GetObject(t.Context(), &awss3.GetObjectInput{Bucket: bucket, Key: aws.String("k")}); sdkerr.AWSCode(err) != "AccessDenied" {
		t.Fatalf("an object read under s3:Get* = %v, want AccessDenied", err)
	}
	if _, err := c.HeadBucket(t.Context(), &awss3.HeadBucketInput{Bucket: bucket}); sdkerr.AWSCode(err) != "Forbidden" {
		t.Fatalf("head without s3:ListBucket = %v, want Forbidden", err)
	}
	if err := s.PutForeignBucket("theirs", "us-east-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetBucketTagging(t.Context(), &awss3.GetBucketTaggingInput{Bucket: bucket}); sdkerr.AWSCode(err) != "AccessDenied" {
		t.Fatalf("tagging once the grants are gone = %v", err)
	}
}
