package graph_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/azure/graph"
)

// An application registered with WithApplication gets a token with the
// client credentials grant, and the token's roles are the Graph permissions
// the policy grants. Real tests use azidentity's ClientSecretCredential with
// srv.URL as the cloud's ActiveDirectoryAuthorityHost, srv.Client() as the
// transport, and DisableInstanceDiscovery.
func ExampleServer_Authority() {
	s := graph.New(graph.WithPolicy(access.Allow("User.ReadWrite.All", "Application.Read.All")),
		graph.WithApplication(graph.Application{ClientID: "00001111-aaaa-2222-bbbb-3333cccc4444", Secret: "secret"}))
	srv := httptest.NewTLSServer(s.Authority())
	defer srv.Close()

	resp, err := srv.Client().PostForm(srv.URL+"/00000000-0000-0000-0000-000000000001/oauth2/v2.0/token", url.Values{
		"grant_type": {"client_credentials"}, "client_id": {"00001111-aaaa-2222-bbbb-3333cccc4444"},
		"client_secret": {"secret"}, "scope": {"https://graph.microsoft.com/.default"},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	payload, _ := base64.RawURLEncoding.DecodeString(strings.Split(tok.AccessToken, ".")[1])
	var claims struct {
		Roles []string `json:"roles"`
	}
	_ = json.Unmarshal(payload, &claims)
	fmt.Println(resp.Status, claims.Roles)
	// Output: 200 OK [User.ReadWrite.All Application.Read.All]
}
