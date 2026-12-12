package sts_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"

	"github.com/parallelworks/squall/aws/sts"
	"github.com/parallelworks/squall/fault"
)

// Each access key reaches the identity the test gave it, and a fault stands
// in for a key STS refuses. Real tests point the official SDK at srv.URL
// with its base endpoint setting.
func Example() {
	faults := fault.New().Add(fault.Rule{
		Method: "sts.GetCallerIdentity", Resource: "AKIAREVOKED",
		Fault: fault.Reject(http.StatusForbidden, "InvalidClientTokenId").WithMessage("The security token included in the request is invalid."),
	})
	s := sts.New(sts.WithFaults(faults),
		sts.WithCaller(sts.Identity{Account: "111122223333", ARN: "arn:aws:iam::111122223333:user/ci", UserID: "AIDACKCEVSQ6C2EXAMPLE"}))
	srv := httptest.NewServer(s)
	defer srv.Close()

	whoami := func(key string) string {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("Action=GetCallerIdentity&Version=2011-06-15"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+key+"/20260101/us-east-1/sts/aws4_request, SignedHeaders=host, Signature=0")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err.Error()
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.Status + " " + regexp.MustCompile(`<(Account|Code)>[^<]+`).FindString(string(body))
	}
	fmt.Println(whoami("AKIAEXAMPLE"))
	fmt.Println(whoami("AKIAREVOKED"))
	// Output:
	// 200 OK <Account>111122223333
	// 403 Forbidden <Code>InvalidClientTokenId
}
