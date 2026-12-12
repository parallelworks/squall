package iam_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/iam"
)

// The first create takes effect but its response is lost, so the retry
// answers 409 and code under test must read the account an earlier attempt
// made. Real tests point the official client library at srv.URL with
// option.WithEndpoint.
func Example() {
	faults := fault.New().Add(fault.Rule{Method: "iam.projects.serviceAccounts.create", Nth: 1, Fault: fault.LoseResponse()})
	s := iam.New(iam.WithFaults(faults), iam.WithProject("my-project", 123))
	srv := httptest.NewServer(s)
	defer srv.Close()

	for range 2 {
		resp, err := http.Post(srv.URL+"/v1/projects/my-project/serviceAccounts", "application/json", strings.NewReader(`{"accountId":"uploader"}`))
		if err == nil {
			_, err = io.ReadAll(resp.Body)
			resp.Body.Close()
		}
		if err != nil {
			fmt.Println("create: the response was lost")
			continue
		}
		fmt.Println("create:", resp.StatusCode)
	}

	resp, err := http.Get(srv.URL + "/v1/projects/-/serviceAccounts/" + iam.Email("uploader", "my-project"))
	if err != nil {
		fmt.Println(err)
		return
	}
	resp.Body.Close()
	fmt.Println("get:", resp.StatusCode)

	sa, _ := s.LookupServiceAccount("uploader@my-project.iam.gserviceaccount.com")
	fmt.Println(sa.Name)
	// Output:
	// create: the response was lost
	// create: 409
	// get: 200
	// projects/my-project/serviceAccounts/uploader@my-project.iam.gserviceaccount.com
}
