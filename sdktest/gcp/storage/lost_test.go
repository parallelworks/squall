package storage_test

import (
	"errors"
	"io"
	"testing"

	gcs "cloud.google.com/go/storage"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/storage"
)

func TestObjectDeleteWithALostResponse(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "storage.objects.delete", Times: 2, Fault: fault.LoseResponse()})
	s := storage.New(storage.WithFaults(faults))
	c := newClient(t, s)
	if err := c.Bucket("logs").Create(t.Context(), project, nil); err != nil {
		t.Fatal(err)
	}
	write(t, c, "logs", "old", "x")
	pinned := write(t, c, "logs", "pinned", "x")

	if err := c.Bucket("logs").Object("old").Delete(t.Context()); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a delete whose response was lost = %v, want an unexpected EOF", err)
	}
	if got := len(faults.Injected()); got != 1 {
		t.Fatalf("%d faults injected, want 1: the client does not retry a delete without a generation", got)
	}
	// With a generation the delete is idempotent, so the client retries it
	// and the retry finds the object already gone.
	err := c.Bucket("logs").Object("pinned").Generation(pinned.Generation).Delete(t.Context())
	if !errors.Is(err, gcs.ErrObjectNotExist) {
		t.Fatalf("a retried delete whose response was lost = %v, want the retry's not found", err)
	}
	if got := s.Objects("logs"); len(got) != 0 {
		t.Fatalf("objects after lost deletes = %+v", got)
	}
}
