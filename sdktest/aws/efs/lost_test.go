package efs_test

import (
	"errors"
	"io"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsefs "github.com/aws/aws-sdk-go-v2/service/efs"

	"github.com/parallelworks/squall/aws/efs"
	"github.com/parallelworks/squall/fault"
)

func TestDeleteFileSystemWithALostResponse(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "efs.DeleteFileSystem", Nth: 1, Fault: fault.LoseResponse()})
	s := newServer(t, efs.WithFaults(faults))
	c := newClient(t, s, region)
	id := createFileSystem(t, c, "scratch")
	_, err := c.DeleteFileSystem(t.Context(), &awsefs.DeleteFileSystemInput{FileSystemId: aws.String(id)})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a delete whose response was lost = %v, want an unexpected EOF", err)
	}
	if got := s.FileSystems(); len(got) != 1 || got[0].LifeCycleState != "deleting" {
		t.Fatalf("file systems after a lost delete = %+v, want it deleting", got)
	}
}
