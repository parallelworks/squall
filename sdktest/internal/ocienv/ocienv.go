// Package ocienv serves the Oracle Cloud Infrastructure stand-ins together,
// as one tenancy's region, and points the OCI Go SDK's clients at them with a
// signing configuration provider made from a generated API key.
package ocienv

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/core"
	"github.com/oracle/oci-go-sdk/v65/filestorage"
	"github.com/oracle/oci-go-sdk/v65/identity"
	"github.com/oracle/oci-go-sdk/v65/objectstorage"

	ocicore "github.com/parallelworks/squall/oci/core"
	ocifilestorage "github.com/parallelworks/squall/oci/filestorage"
	ociidentity "github.com/parallelworks/squall/oci/identity"
	ociobjectstorage "github.com/parallelworks/squall/oci/objectstorage"
)

// The tenancy, user, compartment and image the environment seeds.
const (
	Tenancy     = "ocid1.tenancy.oc1..aaaaaaaasquall"
	User        = "ocid1.user.oc1..aaaaaaaaalice"
	Compartment = "ocid1.compartment.oc1..aaaaaaaaprojects"
	Region      = "us-ashburn-1"
	ImageID     = "ocid1.image.oc1.iad.aaaaaaaaoraclelinux9"
)

// AD is the name of the region's n-th availability domain.
func AD(n int) string { return fmt.Sprintf("Sqll:US-ASHBURN-AD-%d", n) }

var key = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

// Env is a set of stand-ins serving one region of a tenancy.
type Env struct {
	Identity      *ociidentity.Server
	Core          *ocicore.Server
	ObjectStorage *ociobjectstorage.Server
	FileStorage   *ocifilestorage.Server
	// Key is the user's API signing key.
	Key *rsa.PrivateKey
	// Fingerprint is the key's fingerprint.
	Fingerprint string
	routes      map[string]string
}

// Options configure the stand-ins of an [Env].
type Options struct {
	Identity      []ociidentity.Option
	Core          []ocicore.Option
	ObjectStorage []ociobjectstorage.Option
	FileStorage   []ocifilestorage.Option
}

// Start serves an identity server for a tenancy with the compartment
// Compartment and the user User, whose API key it registers, and core,
// object storage and file storage servers that check requests against it:
// the core one with the image ImageID, and the file storage one giving mount
// targets private IPs on the core one.
func Start(t *testing.T, o Options) *Env {
	t.Helper()
	e := &Env{Key: key(), routes: map[string]string{}}
	e.Identity = ociidentity.New(append([]ociidentity.Option{
		ociidentity.WithTenancy(Tenancy), ociidentity.WithRegion(Region),
		ociidentity.WithCompartment(ociidentity.Compartment{ID: Compartment, Name: "projects"}),
	}, o.Identity...)...)
	e.Fingerprint = e.Identity.AddAPIKey(User, &e.Key.PublicKey)
	e.Core = ocicore.New(append([]ocicore.Option{
		ocicore.WithIdentity(e.Identity), ocicore.WithImage(ocicore.Image{ID: ImageID, DisplayName: "Oracle-Linux-9"}),
	}, o.Core...)...)
	e.ObjectStorage = ociobjectstorage.New(append([]ociobjectstorage.Option{ociobjectstorage.WithIdentity(e.Identity)}, o.ObjectStorage...)...)
	e.FileStorage = ocifilestorage.New(append([]ocifilestorage.Option{
		ocifilestorage.WithIdentity(e.Identity), ocifilestorage.WithNetwork(e.Core),
	}, o.FileStorage...)...)
	e.Serve(t, e.Identity.Host(), e.Identity)
	e.Serve(t, e.Core.Host(), e.Core)
	e.Serve(t, e.ObjectStorage.Host(), e.ObjectStorage)
	e.Serve(t, e.FileStorage.Host(), e.FileStorage)
	return e
}

// Serve serves h for requests to host, such as iaas.us-ashburn-1.oraclecloud.com.
func (e *Env) Serve(t *testing.T, host string, h http.Handler) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	e.routes[host] = srv.URL
}

// Provider is the user's configuration provider, as an application that
// stores a tenancy, user, region, fingerprint and private key would make it.
func (e *Env) Provider() common.ConfigurationProvider {
	der := x509.MarshalPKCS1PrivateKey(e.Key)
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der}))
	return common.NewRawConfigurationProvider(Tenancy, User, Region, e.Fingerprint, pemKey, nil)
}

// Point makes c send its requests to the stand-in serving the host its
// endpoint names, keeping the host, so the request is signed for and reaches
// the region the client is set to, as after SetRegion.
func (e *Env) Point(c *common.BaseClient) {
	c.HTTPClient = router{routes: e.routes}
}

type router struct{ routes map[string]string }

func (r router) Do(req *http.Request) (*http.Response, error) {
	base, ok := r.routes[req.URL.Host]
	if !ok {
		return nil, fmt.Errorf("ocienv: no stand-in serves %s", req.URL.Host)
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	out := req.Clone(req.Context())
	out.Host = req.URL.Host
	out.URL.Scheme, out.URL.Host = u.Scheme, u.Host
	return http.DefaultClient.Do(out) //nolint:gosec // The request goes only to a test server Serve started.
}

// Compute returns a ComputeClient for the user's provider, pointed at the
// stand-ins.
func (e *Env) Compute(t *testing.T) core.ComputeClient {
	t.Helper()
	c, err := core.NewComputeClientWithConfigurationProvider(e.Provider())
	if err != nil {
		t.Fatalf("compute client: %v", err)
	}
	e.Point(&c.BaseClient)
	return c
}

// Network returns a VirtualNetworkClient for the user's provider, pointed at
// the stand-ins.
func (e *Env) Network(t *testing.T) core.VirtualNetworkClient {
	t.Helper()
	c, err := core.NewVirtualNetworkClientWithConfigurationProvider(e.Provider())
	if err != nil {
		t.Fatalf("virtual network client: %v", err)
	}
	e.Point(&c.BaseClient)
	return c
}

// Blockstorage returns a BlockstorageClient for the user's provider, pointed
// at the stand-ins.
func (e *Env) Blockstorage(t *testing.T) core.BlockstorageClient {
	t.Helper()
	c, err := core.NewBlockstorageClientWithConfigurationProvider(e.Provider())
	if err != nil {
		t.Fatalf("blockstorage client: %v", err)
	}
	e.Point(&c.BaseClient)
	return c
}

// IdentityClient returns an IdentityClient for the user's provider, pointed
// at the stand-ins.
func (e *Env) IdentityClient(t *testing.T) identity.IdentityClient {
	t.Helper()
	c, err := identity.NewIdentityClientWithConfigurationProvider(e.Provider())
	if err != nil {
		t.Fatalf("identity client: %v", err)
	}
	e.Point(&c.BaseClient)
	return c
}

// ObjectStorageClient returns an ObjectStorageClient for the user's
// provider, pointed at the stand-ins.
func (e *Env) ObjectStorageClient(t *testing.T) objectstorage.ObjectStorageClient {
	t.Helper()
	c, err := objectstorage.NewObjectStorageClientWithConfigurationProvider(e.Provider())
	if err != nil {
		t.Fatalf("object storage client: %v", err)
	}
	e.Point(&c.BaseClient)
	return c
}

// FileStorageClient returns a FileStorageClient for the user's provider,
// pointed at the stand-ins.
func (e *Env) FileStorageClient(t *testing.T) filestorage.FileStorageClient {
	t.Helper()
	c, err := filestorage.NewFileStorageClientWithConfigurationProvider(e.Provider())
	if err != nil {
		t.Fatalf("file storage client: %v", err)
	}
	e.Point(&c.BaseClient)
	return c
}
