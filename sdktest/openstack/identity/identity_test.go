package identity_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/regions"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/tokens"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/openstack/identity"
	"github.com/parallelworks/squall/sdktest/internal/osenv"
)

// TestValidateCredentialsScopedByProjectName authenticates as a credential
// check does: scoped to a project by name and domain, then comparing the
// project ID the token is scoped to.
func TestValidateCredentialsScopedByProjectName(t *testing.T) {
	e := osenv.Start(t, osenv.Options{})
	provider, err := openstack.NewClient(e.IdentityURL + "/v3")
	if err != nil {
		t.Fatal(err)
	}
	err = openstack.Authenticate(t.Context(), provider, gophercloud.AuthOptions{
		IdentityEndpoint: e.IdentityURL + "/v3", Username: osenv.User, Password: osenv.Password, DomainName: "Default",
		Scope: &gophercloud.AuthScope{ProjectName: osenv.Project, DomainName: "Default"},
	})
	if err != nil {
		t.Fatal(err)
	}
	result := provider.GetAuthResult().(tokens.CreateResult)
	project, err := result.ExtractProject()
	if err != nil || project.ID != osenv.ProjectID || project.Name != osenv.Project {
		t.Fatalf("project = %+v, %v", project, err)
	}
	catalog, err := result.ExtractServiceCatalog()
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, entry := range catalog.Entries {
		types = append(types, entry.Type)
	}
	if !slices.Equal(types, []string{"identity", "network", "compute"}) {
		t.Errorf("catalog types = %v", types)
	}
	token, err := result.ExtractToken()
	if err != nil || time.Until(token.ExpiresAt) < 59*time.Minute {
		t.Errorf("token = %+v, %v; want it to last an hour", token, err)
	}
}

func TestBadCredentialsAnswer401(t *testing.T) {
	e := osenv.Start(t, osenv.Options{Identity: []identity.Option{
		identity.WithProject(identity.Project{Name: "elsewhere"}),
	}})
	for name, mutate := range map[string]func(*gophercloud.AuthOptions){
		"a wrong password":       func(o *gophercloud.AuthOptions) { o.Password = "nope" },
		"an unknown user":        func(o *gophercloud.AuthOptions) { o.Username = "mallory" },
		"an unknown domain":      func(o *gophercloud.AuthOptions) { o.DomainName = "Elsewhere" },
		"an unknown project":     func(o *gophercloud.AuthOptions) { o.TenantName = "nope" },
		"a project with no role": func(o *gophercloud.AuthOptions) { o.TenantName = "elsewhere" },
		"an application credential": func(o *gophercloud.AuthOptions) {
			*o = gophercloud.AuthOptions{IdentityEndpoint: o.IdentityEndpoint, ApplicationCredentialID: "id", ApplicationCredentialSecret: "s"}
		},
	} {
		opts := e.AuthOptions(osenv.Project)
		mutate(&opts)
		if _, err := openstack.AuthenticatedClient(t.Context(), opts); !gophercloud.ResponseCodeIs(err, http.StatusUnauthorized) {
			t.Errorf("%s: %v, want 401", name, err)
		}
	}
}

func TestExpiredAndRevokedTokensAreRenewedWhenAllowed(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	e := osenv.Start(t, osenv.Options{Identity: []identity.Option{identity.WithClock(clock), identity.WithTokenLifetime(time.Minute)}})
	listRegions := func(p *gophercloud.ProviderClient) error {
		client, err := openstack.NewIdentityV3(p, gophercloud.EndpointOpts{})
		if err != nil {
			return err
		}
		_, err = regions.List(client, nil).AllPages(t.Context())
		return err
	}
	renewing := e.Provider(t, osenv.Project)
	opts := e.AuthOptions(osenv.Project)
	opts.AllowReauth = false
	fixed, err := openstack.AuthenticatedClient(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	now = now.Add(2 * time.Minute)
	mu.Unlock()
	if err := listRegions(fixed); !gophercloud.ResponseCodeIs(err, http.StatusUnauthorized) {
		t.Errorf("an expired token without reauthentication = %v, want 401", err)
	}
	if err := listRegions(renewing); err != nil {
		t.Errorf("an expired token with reauthentication = %v", err)
	}
	e.Identity.RevokeTokens()
	if err := listRegions(renewing); err != nil {
		t.Errorf("a revoked token with reauthentication = %v", err)
	}
}

func TestRegionsAreThoseTheCatalogNames(t *testing.T) {
	e := osenv.Start(t, osenv.Options{Identity: []identity.Option{identity.WithEndpoint("compute", "RegionTwo", "http://compute.example/v2.1")}})
	client, err := openstack.NewIdentityV3(e.Provider(t, osenv.Project), gophercloud.EndpointOpts{})
	if err != nil {
		t.Fatal(err)
	}
	pages, err := regions.List(client, nil).AllPages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := regions.ExtractRegions(pages)
	if err != nil || len(got) != 2 || got[0].ID != "RegionOne" || got[1].ID != "RegionTwo" {
		t.Fatalf("regions = %+v, %v", got, err)
	}
	if _, err := regions.Get(t.Context(), client, "RegionThree").Extract(); !gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		t.Errorf("get of a region that does not exist = %v, want 404", err)
	}
}

func TestFaultsAndPolicy(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "identity.tokens.create", Nth: 1, Fault: fault.Unavailable()})
	policy := access.Allow("identity:get_region")
	e := osenv.Start(t, osenv.Options{Identity: []identity.Option{identity.WithFaults(faults), identity.WithPolicy(policy)}})
	if _, err := openstack.AuthenticatedClient(t.Context(), e.AuthOptions(osenv.Project)); !gophercloud.ResponseCodeIs(err, http.StatusServiceUnavailable) {
		t.Fatalf("authenticate under a fault = %v, want 503", err)
	}
	client, err := openstack.NewIdentityV3(e.Provider(t, osenv.Project), gophercloud.EndpointOpts{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = regions.List(client, nil).AllPages(t.Context())
	if !gophercloud.ResponseCodeIs(err, http.StatusForbidden) || !strings.Contains(err.Error(), "identity:list_regions") {
		t.Errorf("list regions without identity:list_regions = %v, want 403", err)
	}
}
