// Package osenv serves the OpenStack stand-ins together, as a cloud's
// identity, network and compute services, and authenticates to them through
// gophercloud.
package osenv

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack"

	"github.com/parallelworks/squall/openstack/compute"
	"github.com/parallelworks/squall/openstack/identity"
	"github.com/parallelworks/squall/openstack/network"
)

// Credentials of the user the environment seeds.
const (
	User      = "alice"
	Password  = "secret"
	Project   = "demo"
	ProjectID = "8f2b7c1e4d5a4b6c9e0f1a2b3c4d5e6f"
	Other     = "other"
	OtherID   = "0a1b2c3d4e5f40718293a4b5c6d7e8f9"
	ImageID   = "6ba7b810-9dad-41d1-80b4-00c04fd430c8"
)

// Env is a set of stand-ins serving one cloud.
type Env struct {
	Identity    *identity.Server
	Network     *network.Server
	Compute     *compute.Server
	IdentityURL string
}

// Options configure the stand-ins of an [Env].
type Options struct {
	Identity []identity.Option
	Network  []network.Option
	Compute  []compute.Option
}

// Start serves an identity server holding the user alice with the member
// role on the projects demo and other, a network server and a compute server
// with the image cirros, both checking tokens with the identity server, and
// lists them in its catalog.
func Start(t *testing.T, o Options) *Env {
	t.Helper()
	e := &Env{}
	e.Identity = identity.New(append([]identity.Option{
		identity.WithProject(identity.Project{ID: ProjectID, Name: Project}),
		identity.WithProject(identity.Project{ID: OtherID, Name: Other}),
		identity.WithUser(identity.User{Name: User, Password: Password, Projects: []string{Project, Other}}),
	}, o.Identity...)...)
	e.IdentityURL = serve(t, e.Identity)
	e.Network = network.New(append([]network.Option{network.WithIdentity(e.Identity)}, o.Network...)...)
	e.Identity.AddEndpoint("network", "", serve(t, e.Network))
	e.Compute = compute.New(append([]compute.Option{
		compute.WithIdentity(e.Identity), compute.WithNetwork(e.Network),
		compute.WithImage(compute.Image{ID: ImageID, Name: "cirros", MinDisk: 1, MinRAM: 64}),
	}, o.Compute...)...)
	e.Identity.AddEndpoint("compute", "", serve(t, e.Compute)+"/v2.1")
	return e
}

func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// AuthOptions are alice's credentials for project, as an application that
// stores a username, password, user domain and project would pass them.
func (e *Env) AuthOptions(project string) gophercloud.AuthOptions {
	return gophercloud.AuthOptions{
		IdentityEndpoint: e.IdentityURL + "/v3",
		Username:         User,
		Password:         Password,
		DomainName:       "Default",
		TenantName:       project,
		AllowReauth:      true,
	}
}

// Provider authenticates as alice in project.
func (e *Env) Provider(t *testing.T, project string) *gophercloud.ProviderClient {
	t.Helper()
	p, err := openstack.AuthenticatedClient(t.Context(), e.AuthOptions(project))
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	return p
}

// Clients returns compute and network clients for p, found in its catalog,
// with compute at microversion.
func Clients(t *testing.T, p *gophercloud.ProviderClient, microversion string) (computeClient, networkClient *gophercloud.ServiceClient) {
	t.Helper()
	var err error
	if computeClient, err = openstack.NewComputeV2(p, gophercloud.EndpointOpts{Region: "RegionOne"}); err != nil {
		t.Fatalf("compute client: %v", err)
	}
	computeClient.Microversion = microversion
	if networkClient, err = openstack.NewNetworkV2(p, gophercloud.EndpointOpts{Region: "RegionOne"}); err != nil {
		t.Fatalf("network client: %v", err)
	}
	return computeClient, networkClient
}
