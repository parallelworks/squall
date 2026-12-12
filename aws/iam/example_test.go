package iam_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"

	"github.com/parallelworks/squall/aws/iam"
	"github.com/parallelworks/squall/fault"
)

// The first create takes effect but its response is lost, so the caller sees
// an error even though the role now exists, and creating it again fails with
// EntityAlreadyExists. Code under test must adopt the role it made rather
// than fail. Real tests point the official SDK at srv.URL with its base
// endpoint setting.
func Example() {
	faults := fault.New().Add(fault.Rule{Method: "iam.CreateRole", Nth: 1, Fault: fault.LoseResponse()})
	s := iam.New(iam.WithFaults(faults))
	srv := httptest.NewServer(s)
	defer srv.Close()

	create := func() (string, error) {
		body := url.Values{
			"Action": {"CreateRole"}, "Version": {"2010-05-08"}, "RoleName": {"Builder"}, "Description": {"owner:job-1"},
			"AssumeRolePolicyDocument": {`{"Statement": {"Effect": "Allow", "Principal": {"Service": "ec2.amazonaws.com"}, "Action": "sts:AssumeRole"}}`},
		}
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(body.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKID/20260101/us-east-1/iam/aws4_request, SignedHeaders=host, Signature=0")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return regexp.MustCompile(`<Code>(\w+)</Code>`).FindString(string(b)), err
	}
	_, err := create()
	fmt.Println("create failed:", err != nil)
	code, _ := create()
	fmt.Println("create again:", code)

	r, _ := s.LookupRole("Builder")
	fmt.Println("role exists:", r.ARN, r.Description)
	fmt.Println(faults.Injected()[0])
	// Output:
	// create failed: true
	// create again: <Code>EntityAlreadyExists</Code>
	// role exists: arn:aws:iam::123456789012:role/Builder owner:job-1
	// #1 iam.CreateRole Builder: lose response
}
