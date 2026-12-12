package filestore_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/squall/gcp/filestore"
)

func BenchmarkCreateGetDelete(b *testing.B) {
	s := filestore.New()
	do := func(method, path, body string) {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequestWithContext(b.Context(), method, path, strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			b.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body)
		}
	}
	const create = `{"tier":"BASIC_HDD","fileShares":[{"name":"vol1","capacityGb":"1024",` +
		`"nfsExportOptions":[{"ipRanges":["10.0.0.0/16"],"accessMode":2,"squashMode":1}]}],` +
		`"networks":[{"network":"default","modes":[1],"connectMode":1}],"labels":{"session-id":"s"}}`
	i := 0
	for b.Loop() {
		id := fmt.Sprintf("fs-%d", i)
		i++
		do(http.MethodPost, instances+"?instanceId="+id, create)
		do(http.MethodGet, instances+"/"+id+"?%24alt=json%3Benum-encoding%3Dint", "")
		do(http.MethodDelete, instances+"/"+id, "")
	}
}

func BenchmarkListEveryLocation(b *testing.B) {
	s := filestore.New()
	for i := range 1000 {
		in := filestore.Instance{
			Tier: "BASIC_HDD", FileShares: []filestore.FileShareConfig{{Name: "vol1", CapacityGb: 1024}},
			Networks: []filestore.NetworkConfig{{Network: "net-" + strconv.Itoa(i%50)}},
			Labels:   map[string]string{"session-id": strconv.Itoa(i % 10)},
		}
		if _, err := s.PutInstance("p", fmt.Sprintf("us-central1-%c", 'a'+i%3), fmt.Sprintf("fs-%d", i), in); err != nil {
			b.Fatal(err)
		}
	}
	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/v1/projects/p/locations/-/instances?pageSize=100", nil)
	for b.Loop() {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatal(rec.Body)
		}
	}
}
