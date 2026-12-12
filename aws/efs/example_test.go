package efs_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/parallelworks/squall/aws/efs"
	"github.com/parallelworks/squall/fault"
)

// The first create takes effect but its response is lost, so the caller sees
// an error even though the file system now exists. Creating it again with the
// same creation token fails with FileSystemAlreadyExists, which carries the
// ID of the file system the first call made, so code under test can adopt it
// rather than leak it. Real tests point the official SDK at srv.URL with its
// base endpoint setting.
func Example() {
	faults := fault.New().Add(fault.Rule{Method: "efs.CreateFileSystem", Nth: 1, Fault: fault.LoseResponse()})
	s := efs.New(efs.WithFaults(faults))
	srv := httptest.NewServer(s)
	defer srv.Close()

	create := func() (int, []byte, error) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/2015-02-01/file-systems",
			strings.NewReader(`{"CreationToken": "session-1", "ThroughputMode": "elastic", "Encrypted": true}`))
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKID/20260101/us-east-1/elasticfilesystem/aws4_request")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, body, err
	}
	_, _, err := create()
	fmt.Println("create failed:", err != nil)

	status, body, err := create()
	if err != nil {
		fmt.Println(err)
		return
	}
	var exists struct{ ErrorCode, FileSystemId string }
	if err := json.Unmarshal(body, &exists); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("create again:", status, exists.ErrorCode, exists.FileSystemId)

	for _, fs := range s.FileSystems() {
		fmt.Println("file system exists:", fs.FileSystemID, fs.CreationToken, fs.ThroughputMode, fs.LifeCycleState)
	}
	fmt.Println(faults.Injected()[0])
	// Output:
	// create failed: true
	// create again: 409 FileSystemAlreadyExists fs-00000000000000001
	// file system exists: fs-00000000000000001 session-1 elastic creating
	// #1 efs.CreateFileSystem us-east-1/fs-00000000000000001: lose response
}
