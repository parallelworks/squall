package s3_test

import (
	"errors"
	"io"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/parallelworks/squall/aws/s3"
	"github.com/parallelworks/squall/fault"
)

func TestDeleteObjectWithALostResponse(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "s3.DeleteObject", Nth: 1, Fault: fault.LoseResponse()})
	s := s3.New(s3.WithFaults(faults))
	c := newClient(t, s, "us-east-1")
	create(t, c, "logs")
	if _, err := s.PutObject("logs", "old", []byte("x")); err != nil {
		t.Fatal(err)
	}
	_, err := c.DeleteObject(t.Context(), &awss3.DeleteObjectInput{Bucket: aws.String("logs"), Key: aws.String("old")})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a delete whose response was lost = %v, want an unexpected EOF", err)
	}
	if got := s.ObjectVersions("logs"); len(got) != 0 {
		t.Fatalf("objects after a lost delete = %+v", got)
	}
}
