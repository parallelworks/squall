package compute_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/openstack/compute"
)

// The first create takes effect but its response is lost, so the caller sees
// an error even though the server now exists. Code under test must find it,
// by its name or tags, rather than leave it running. Real tests point
// gophercloud at srv.URL+"/v2.1/", and pass WithIdentity and WithNetwork.
func Example() {
	faults := fault.New().Add(fault.Rule{Method: "compute.servers.create", Nth: 1, Fault: fault.LoseResponse()})
	s := compute.New(compute.WithFaults(faults), compute.WithImage(compute.Image{ID: "cirros"}))
	srv := httptest.NewServer(s)
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/v2.1/servers", "application/json",
		strings.NewReader(`{"server":{"name":"node-1","flavorRef":"1","imageRef":"cirros"}}`))
	if err == nil {
		_, err = resp.Body.Read(make([]byte, 1<<10))
		resp.Body.Close()
	}
	fmt.Println("create failed:", err != nil)

	for _, inst := range s.Instances() {
		fmt.Println(inst.Name, inst.Status)
	}
	fmt.Println(faults.Injected()[0])
	// Output:
	// create failed: true
	// node-1 ACTIVE
	// #1 compute.servers.create servers: lose response
}
