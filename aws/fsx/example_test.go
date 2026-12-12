package fsx_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/parallelworks/squall/aws/fsx"
	"github.com/parallelworks/squall/fault"
)

// The first create takes effect but its response is lost, so the caller sees
// an error even though the file system now exists. Repeating the create with
// the same ClientRequestToken returns that file system rather than making a
// second. Real tests point the official SDK at srv.URL with its base endpoint
// setting.
func Example() {
	faults := fault.New().Add(fault.Rule{Method: "fsx.CreateFileSystem", Nth: 1, Fault: fault.LoseResponse()})
	s := fsx.New(fsx.WithFaults(faults))
	srv := httptest.NewServer(s)
	defer srv.Close()

	create := func() (string, error) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"ClientRequestToken": "scratch-1",
"FileSystemType": "LUSTRE", "StorageCapacity": 1200, "SubnetIds": ["subnet-0123456789abcdef0"],
"LustreConfiguration": {"DeploymentType": "SCRATCH_2"}}`))
		req.Header.Set("X-Amz-Target", "AWSSimbaAPIService_v20180301.CreateFileSystem")
		req.Header.Set("Content-Type", "application/x-amz-json-1.1")
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKID/20260101/us-east-1/fsx/aws4_request, SignedHeaders=host, Signature=0")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return "", err
		}
		var out struct{ FileSystem struct{ FileSystemID string } }
		err = json.Unmarshal(body, &out)
		return out.FileSystem.FileSystemID, err
	}
	_, err := create()
	fmt.Println("create failed:", err != nil)
	id, _ := create()
	fmt.Println("create again:", id)

	for _, fs := range s.FileSystems() {
		fmt.Println("file system exists:", fs.FileSystemID, fs.Lifecycle, fs.Lustre.DeploymentType, fs.StorageCapacity)
	}
	fmt.Println(faults.Injected()[0])
	// Output:
	// create failed: true
	// create again: fs-00000000000000001
	// file system exists: fs-00000000000000001 CREATING SCRATCH_2 1200
	// #1 fsx.CreateFileSystem us-east-1/fs-00000000000000001: lose response
}
