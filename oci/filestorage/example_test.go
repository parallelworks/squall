package filestorage_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/parallelworks/squall/oci/core"
	"github.com/parallelworks/squall/oci/filestorage"
)

// A mount target takes a private IP in its subnet on the core stand-in, which
// keeps the subnet from being deleted until the mount target is gone. Real
// tests point the OCI SDK's FileStorageClient and VirtualNetworkClient at the
// servers, and pass WithIdentity.
func Example() {
	network := core.New()
	files := filestorage.New(filestorage.WithNetwork(network))
	net, fss := httptest.NewServer(network), httptest.NewServer(files)
	defer net.Close()
	defer fss.Close()

	call := func(method, url, body string) map[string]any {
		r, _ := http.NewRequest(method, url, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			return nil
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		out := map[string]any{"status": resp.StatusCode}
		_ = json.Unmarshal(b, &out)
		return out
	}
	const c = `"compartmentId":"ocid1.compartment.oc1..example"`
	vcn := call(http.MethodPost, net.URL+"/20160918/vcns", `{`+c+`,"cidrBlock":"10.0.0.0/16"}`)["id"]
	subnet := call(http.MethodPost, net.URL+"/20160918/subnets", fmt.Sprintf(`{%s,"vcnId":%q,"cidrBlock":"10.0.0.0/24"}`, c, vcn))["id"]
	mt := call(http.MethodPost, fss.URL+"/20171215/mountTargets", fmt.Sprintf(`{%s,"availabilityDomain":"Sqll:US-ASHBURN-AD-1","subnetId":%q}`, c, subnet))
	ip := call(http.MethodGet, net.URL+"/20160918/privateIps/"+mt["privateIpIds"].([]any)[0].(string), "")
	fmt.Println(ip["ipAddress"])
	fmt.Println(call(http.MethodDelete, net.URL+fmt.Sprint("/20160918/subnets/", subnet), "")["code"])
	call(http.MethodDelete, fss.URL+fmt.Sprint("/20171215/mountTargets/", mt["id"]), "")
	fmt.Println(call(http.MethodDelete, net.URL+fmt.Sprint("/20160918/subnets/", subnet), "")["status"])
	// Output:
	// 10.0.0.2
	// Conflict
	// 204
}
