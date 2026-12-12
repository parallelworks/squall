package filestorage_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/squall/oci/core"
	"github.com/parallelworks/squall/oci/filestorage"
)

// status sends a request without a body and returns only the status, so a
// benchmark measures the server rather than decoding its answer.
func status(s http.Handler, method, path string) int {
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec.Code
}

// minutes is a clock that moves on a minute each time it is read, so what a
// benchmark deletes ages out, as OCI drops it, rather than piling up.
func minutes() func() time.Time {
	var n atomic.Int64
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return func() time.Time { return start.Add(time.Duration(n.Add(1)) * time.Minute) }
}

func BenchmarkExportAndUnexport(b *testing.B) {
	n := core.New()
	s := filestorage.New(filestorage.WithNetwork(n), filestorage.WithClock(minutes()))
	set := mountTarget(b, s, subnet(b, n)).str("exportSetId")
	for i := range 500 {
		fs := fileSystem(b, s, fmt.Sprintf("fs-%d", i))
		must(b, export(b, s, set, fs, fmt.Sprintf("/fs-%d", i)), http.StatusOK)
	}
	fs := fileSystem(b, s, "fs")
	for b.Loop() {
		id := must(b, export(b, s, set, fs, "/fs"), http.StatusOK).id()
		for _, call := range []struct{ method, path string }{
			{http.MethodGet, "/20171215/exports/" + id},
			{http.MethodGet, "/20171215/exports?compartmentId=" + compartment + "&fileSystemId=" + fs},
			{http.MethodGet, "/20171215/fileSystems?compartmentId=" + compartment + "&availabilityDomain=" + ad + "&limit=100"},
			{http.MethodDelete, "/20171215/exports/" + id},
		} {
			if code := status(s, call.method, call.path); code >= 300 {
				b.Fatalf("%s %s = %d", call.method, call.path, code)
			}
		}
	}
}
