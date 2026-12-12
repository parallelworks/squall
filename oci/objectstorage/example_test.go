package objectstorage_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/oci/objectstorage"
)

// The first bucket create takes effect but its response is lost, so the
// retry finds the name taken. A caller tells its own bucket from another's by
// the tags it gave it. Real tests point the OCI SDK's ObjectStorageClient at
// srv.URL, and pass WithIdentity.
func Example() {
	faults := fault.New().Add(fault.Rule{Method: "objectstorage.buckets.create", Nth: 1, Fault: fault.LoseResponse()})
	s := objectstorage.New(objectstorage.WithFaults(faults))
	srv := httptest.NewServer(s)
	defer srv.Close()

	create := `{"name":"results","compartmentId":"ocid1.compartment.oc1..example","freeformTags":{"session-id":"s-1"}}`
	for range 2 {
		resp, err := http.Post(srv.URL+"/n/squall/b", "application/json", strings.NewReader(create))
		var body []byte
		if err == nil {
			body, err = io.ReadAll(resp.Body)
			resp.Body.Close()
		}
		if err != nil {
			fmt.Println("create failed:", err != nil)
			continue
		}
		fmt.Println(resp.StatusCode, strings.Contains(string(body), "BucketAlreadyExists"))
	}
	fmt.Println(s.Buckets()[0].Name, s.Buckets()[0].FreeformTags["session-id"])
	// Output:
	// create failed: true
	// 409 true
	// results s-1
}
