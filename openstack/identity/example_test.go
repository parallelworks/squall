package identity_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/parallelworks/squall/openstack/identity"
)

// A user with a role on the project demo authenticates with a password and
// gets a token scoped to it. Real tests authenticate with gophercloud's
// openstack.AuthenticatedClient, giving it srv.URL+"/v3", and serve the
// compute and network stand-ins with WithIdentity so that they check its
// tokens.
func Example() {
	s := identity.New(
		identity.WithProject(identity.Project{ID: "8f2b7c1e", Name: "demo"}),
		identity.WithUser(identity.User{Name: "alice", Password: "secret", Projects: []string{"demo"}}),
		identity.WithEndpoint("compute", "", "https://compute.example/v2.1"),
	)
	srv := httptest.NewServer(s)
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/v3/auth/tokens", "application/json", strings.NewReader(`{"auth":{
		"identity":{"methods":["password"],"password":{"user":{"name":"alice","domain":{"name":"Default"},"password":"secret"}}},
		"scope":{"project":{"name":"demo","domain":{"name":"Default"}}}}}`))
	if err != nil {
		panic(err)
	}
	resp.Body.Close()
	fmt.Println(resp.Status)

	t, ok := s.Validate(resp.Header.Get("X-Subject-Token"))
	fmt.Println(ok, t.UserName, t.ProjectName, t.Roles)
	s.RevokeTokens()
	_, ok = s.Validate(t.ID)
	fmt.Println(ok)
	// Output:
	// 201 Created
	// true alice demo [member reader]
	// false
}
