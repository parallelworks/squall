package objectstorage_test

import (
	"errors"
	"io"
	"testing"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/objectstorage"

	"github.com/parallelworks/squall/fault"
	ociobjectstorage "github.com/parallelworks/squall/oci/objectstorage"
	"github.com/parallelworks/squall/sdktest/internal/ocienv"
)

func TestDeleteObjectWithALostResponse(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "objectstorage.objects.delete", Nth: 1, Fault: fault.LoseResponse()})
	e, c, ns := setup(t, ocienv.Options{ObjectStorage: []ociobjectstorage.Option{ociobjectstorage.WithFaults(faults)}})
	noRetry := common.NoRetryPolicy()
	c.SetCustomClientConfiguration(common.CustomClientConfiguration{RetryPolicy: &noRetry})
	bucket := "logs"
	if err := createBucket(t, c, ns, bucket, nil); err != nil {
		t.Fatal(err)
	}
	putObject(t, c, ns, bucket, "old", "x")
	_, err := c.DeleteObject(t.Context(), objectstorage.DeleteObjectRequest{NamespaceName: &ns, BucketName: &bucket, ObjectName: new("old")})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a delete whose response was lost = %v, want an unexpected EOF", err)
	}
	if got := e.ObjectStorage.Objects(bucket); len(got) != 0 {
		t.Fatalf("objects after a lost delete = %+v", got)
	}
}
