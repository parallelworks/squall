package filestore_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/filestore"
)

// The first create takes effect but its response is lost, so the caller sees
// an error even though the instance now exists. Code under test must find it
// by its labels and adopt or delete it rather than leak it. Real tests point
// the official client library at srv.URL with option.WithEndpoint.
func Example() {
	faults := fault.New().Add(fault.Rule{Method: "file.projects.locations.instances.create", Nth: 1, Fault: fault.LoseResponse()})
	s := filestore.New(filestore.WithFaults(faults))
	srv := httptest.NewServer(s)
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/v1/projects/my-project/locations/us-central1-a/instances?instanceId=shared",
		"application/json", strings.NewReader(`{"tier":"BASIC_HDD",
			"fileShares":[{"name":"vol1","capacityGb":"1024"}],
			"networks":[{"network":"default"}],"labels":{"owner":"me"}}`))
	if err == nil {
		_, err = resp.Body.Read(make([]byte, 1<<10))
		resp.Body.Close()
	}
	fmt.Println("create failed:", err != nil)

	for _, in := range s.Instances() {
		fmt.Println(in.Name, in.State, in.Labels["owner"], in.Networks[0].IPAddresses[0])
	}
	fmt.Println(faults.Injected()[0])
	// Output:
	// create failed: true
	// projects/my-project/locations/us-central1-a/instances/shared READY me 10.0.0.2
	// #1 file.projects.locations.instances.create projects/my-project/locations/us-central1-a/instances/shared: lose response
}
