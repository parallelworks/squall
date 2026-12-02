package network_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/openstack/network"
)

// The first floating IP create takes effect but its response is lost, so a
// caller that simply retries allocates a second address and leaks the first.
// Real tests point gophercloud at srv.URL, and pass WithIdentity.
func Example() {
	faults := fault.New().Add(fault.Rule{Method: "network.floatingips.create", Nth: 1, Fault: fault.LoseResponse()})
	s := network.New(network.WithFaults(faults))
	srv := httptest.NewServer(s)
	defer srv.Close()

	post := func(path, body string) error {
		resp, err := http.Post(srv.URL+"/v2.0/"+path, "application/json", strings.NewReader(body))
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		return err
	}
	_ = post("networks", `{"network":{"name":"public","router:external":true}}`)
	public := s.Networks()[0].ID
	_ = post("subnets", `{"subnet":{"network_id":"`+public+`","cidr":"172.24.4.0/24"}}`)
	for range 2 {
		fmt.Println("create failed:", post("floatingips", `{"floatingip":{"floating_network_id":"`+public+`"}}`) != nil)
	}
	for _, f := range s.FloatingIPs() {
		fmt.Println(f.FloatingIPAddress, f.Status)
	}
	// Output:
	// create failed: true
	// create failed: false
	// 172.24.4.2 DOWN
	// 172.24.4.3 DOWN
}
