package core_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/oci/core"
)

// The first launch takes effect but its response is lost. A retry that sends
// the same opc-retry-token, as the OCI SDK's retry policy does, gets the
// instance the first launch made; one with a fresh token launches a second.
// Real tests point the SDK's ComputeClient at srv.URL, and pass WithIdentity.
func Example() {
	faults := fault.New().Add(fault.Rule{Method: "core.instances.launch", Nth: 1, Fault: fault.LoseResponse()})
	s := core.New(core.WithFaults(faults), core.WithImage(core.Image{ID: "ocid1.image.oc1.iad.example"}))
	srv := httptest.NewServer(s)
	defer srv.Close()

	post := func(path, token, body string) error {
		r, _ := http.NewRequest(http.MethodPost, srv.URL+"/20160918/"+path, strings.NewReader(body))
		r.Header.Set("opc-retry-token", token)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		return err
	}
	const c = `"compartmentId":"ocid1.compartment.oc1..example"`
	_ = post("vcns", "v", `{`+c+`,"cidrBlock":"10.0.0.0/16"}`)
	_ = post("subnets", "s", `{`+c+`,"vcnId":"`+s.Vcns()[0].ID+`","cidrBlock":"10.0.0.0/24"}`)
	launch := `{` + c + `,"availabilityDomain":"Sqll:US-ASHBURN-AD-1","shape":"VM.Standard2.1",
		"createVnicDetails":{"subnetId":"` + s.Subnets()[0].ID + `"},
		"sourceDetails":{"sourceType":"image","imageId":"ocid1.image.oc1.iad.example"}}`
	for _, token := range []string{"a", "a", "b"} {
		err := post("instances", token, launch)
		fmt.Printf("token %s: failed %v, %d instances\n", token, err != nil, len(s.Instances()))
	}
	// Output:
	// token a: failed true, 1 instances
	// token a: failed false, 1 instances
	// token b: failed false, 2 instances
}
