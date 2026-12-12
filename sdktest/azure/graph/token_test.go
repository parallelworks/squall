package graph_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	azauth "github.com/microsoft/kiota-authentication-azure-go"
	msgraph "github.com/microsoftgraph/msgraph-sdk-go"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/azure/graph"
)

const (
	tenantID   = "00000000-0000-0000-0000-000000000001"
	clientID   = "00001111-aaaa-2222-bbbb-3333cccc4444"
	secret     = "A1bC2dE3fH4iJ5kL6mN7oP8qR9sT0u"
	graphScope = "https://graph.microsoft.com/.default"
)

// credential returns a client secret credential that gets its tokens from
// s's authority, served over TLS as azidentity requires.
func credential(t *testing.T, s *graph.Server, secret string) *azidentity.ClientSecretCredential {
	t.Helper()
	srv := httptest.NewTLSServer(s.Authority())
	t.Cleanup(srv.Close)
	cred, err := azidentity.NewClientSecretCredential(tenantID, clientID, secret, &azidentity.ClientSecretCredentialOptions{
		Cloud:                    cloud.Configuration{ActiveDirectoryAuthorityHost: srv.URL},
		Transport:                srv.Client(),
		DisableInstanceDiscovery: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return cred
}

func claims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token %q is not a JWT", token)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var out map[string]any
	if err == nil {
		err = json.Unmarshal(payload, &out)
	}
	if err != nil {
		t.Fatalf("token payload: %v", err)
	}
	return out
}

func TestClientSecretCredential(t *testing.T) {
	granted := access.Allow("User.ReadWrite.All", "Application.Read.All")
	s := graph.New(graph.WithPolicy(granted), graph.WithApplication(graph.Application{ClientID: clientID, Secret: secret}))
	tok, err := credential(t, s, secret).GetToken(t.Context(), policy.TokenRequestOptions{Scopes: []string{graphScope}})
	if err != nil {
		t.Fatal(err)
	}
	if left := time.Until(tok.ExpiresOn); left < 59*time.Minute || left > time.Hour {
		t.Errorf("the token expires in %v", left)
	}
	c := claims(t, tok.Token)
	for k, want := range map[string]any{"aud": "https://graph.microsoft.com", "tid": tenantID, "appid": clientID, "idtyp": "app"} {
		if c[k] != want {
			t.Errorf("claim %s = %v, want %v", k, c[k], want)
		}
	}
	var roles []string
	for _, r := range c["roles"].([]any) {
		roles = append(roles, r.(string))
	}
	if !slices.Equal(roles, granted.Permissions()) {
		t.Errorf("roles = %v, want %v", roles, granted.Permissions())
	}

	_, err = credential(t, s, "wrong").GetToken(t.Context(), policy.TokenRequestOptions{Scopes: []string{graphScope}})
	afe, ok := errors.AsType[*azidentity.AuthenticationFailedError](err)
	if !ok || afe.RawResponse == nil || afe.RawResponse.StatusCode != http.StatusUnauthorized || !strings.Contains(err.Error(), "AADSTS7000215: Invalid client secret provided.") {
		t.Fatalf("a wrong secret = %v", err)
	}
}

// TestGraphWithIssuedTokens runs the Graph SDK with azidentity's credential,
// as production code does, against a Graph server that accepts only the
// tokens its authority issued.
func TestGraphWithIssuedTokens(t *testing.T) {
	s := graph.New(graph.WithPolicy(access.Allow("User.Read.All", "User.Create")), graph.WithTokenCheck(),
		graph.WithApplication(graph.Application{ClientID: clientID, Secret: secret}))
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	host, _ := url.Parse(srv.URL)
	auth, err := azauth.NewAzureIdentityAuthenticationProviderWithScopesAndValidHosts(credential(t, s, secret), []string{graphScope}, []string{host.Hostname()})
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := msgraph.NewGraphRequestAdapter(auth)
	if err != nil {
		t.Fatal(err)
	}
	adapter.SetBaseUrl(srv.URL + "/v1.0")
	client := msgraph.NewGraphServiceClient(adapter)
	created, err := client.Users().Post(t.Context(), newUser("user1@squall.onmicrosoft.com", "Passw0rd!"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Users().ByUserId(*created.GetId()).Get(t.Context(), nil); err != nil {
		t.Fatal(err)
	}

	adapter, err = msgraph.NewGraphRequestAdapter(bearer{})
	if err != nil {
		t.Fatal(err)
	}
	adapter.SetBaseUrl(srv.URL + "/v1.0")
	_, err = msgraph.NewGraphServiceClient(adapter).Users().ByUserId(*created.GetId()).Get(t.Context(), nil)
	if status, code, msg := odata(err); status != 401 || code != "InvalidAuthenticationToken" ||
		msg != "Protocol 'Bearer' failed to validate because The token could not be read." {
		t.Fatalf("a token the authority did not issue = %d %s %s", status, code, msg)
	}
}
