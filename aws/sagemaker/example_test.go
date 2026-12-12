package sagemaker_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/parallelworks/squall/aws/sagemaker"
	"github.com/parallelworks/squall/fault"
)

// The first CreateDomain takes effect but its response is lost, so the
// caller sees an error even though the domain now exists. Domain names are
// not unique, so creating it again would make a second domain: code under
// test must find the one it made. Real tests point the official SDK at
// srv.URL with its base endpoint setting.
func Example() {
	faults := fault.New().Add(fault.Rule{Method: "sagemaker.CreateDomain", Nth: 1, Fault: fault.LoseResponse()})
	s := sagemaker.New(sagemaker.WithFaults(faults))
	srv := httptest.NewServer(s)
	defer srv.Close()

	call := func(op, body string, out any) error {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(body))
		req.Header.Set("X-Amz-Target", "SageMaker."+op)
		req.Header.Set("Content-Type", "application/x-amz-json-1.1")
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKID/20260101/us-east-1/sagemaker/aws4_request, SignedHeaders=host, Signature=0")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, out)
	}
	err := call("CreateDomain", `{"DomainName": "studio", "AuthMode": "IAM", "VpcId": "vpc-1", "SubnetIds": ["subnet-1"],
"DefaultUserSettings": {"ExecutionRole": "arn:aws:iam::123456789012:role/studio"}}`, &struct{}{})
	fmt.Println("create failed:", err != nil)

	var list struct {
		Domains []struct{ DomainId, DomainName, Status string }
	}
	_ = call("ListDomains", `{}`, &list)
	for _, d := range list.Domains {
		fmt.Println("found:", d.DomainName, d.DomainId, d.Status)
	}
	for _, d := range s.Domains() {
		fmt.Println("home file system:", d.HomeEFSFileSystemID != "", "url:", d.URL)
	}
	fmt.Println(faults.Injected()[0])
	// Output:
	// create failed: true
	// found: studio d-000000000001 InService
	// home file system: true url: https://d-000000000001.studio.us-east-1.sagemaker.aws
	// #1 sagemaker.CreateDomain us-east-1/domain/d-000000000001: lose response
}
