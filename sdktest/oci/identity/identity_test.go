package identity_test

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/identity"

	"github.com/parallelworks/squall/access"
	ociidentity "github.com/parallelworks/squall/oci/identity"
	"github.com/parallelworks/squall/sdktest/internal/ocienv"
)

func serviceError(t *testing.T, err error, status int, code string) {
	t.Helper()
	se, ok := common.IsServiceError(err)
	if !ok || se.GetHTTPStatusCode() != status || se.GetCode() != code || se.GetOpcRequestID() == "" {
		t.Fatalf("err = %v, want %d %s with a request ID", err, status, code)
	}
}

func TestAvailabilityDomainsResolveByZone(t *testing.T) {
	e := ocienv.Start(t, ocienv.Options{})
	c := e.IdentityClient(t)
	c.SetRegion(ocienv.Region)
	resp, err := c.ListAvailabilityDomains(t.Context(), identity.ListAvailabilityDomainsRequest{CompartmentId: new(ocienv.Compartment)})
	if err != nil || len(resp.Items) != 3 || resp.OpcRequestId == nil {
		t.Fatalf("list = %+v, %v", resp, err)
	}
	found := ""
	for _, ad := range resp.Items {
		if strings.HasSuffix(strings.ToUpper(*ad.Name), "-AD-2") {
			found = *ad.Name
		}
	}
	if found != ocienv.AD(2) {
		t.Errorf("AD-2 = %q, want %s", found, ocienv.AD(2))
	}
}

func TestTagNamespacesAcrossSubcompartmentsAndPages(t *testing.T) {
	var opts []ociidentity.Option
	for _, name := range []string{"billing", "ops", "finance"} {
		opts = append(opts, ociidentity.WithTagNamespace(ociidentity.TagNamespace{Name: name, Tags: []string{"owner"}, CompartmentID: ocienv.Compartment}))
	}
	e := ocienv.Start(t, ocienv.Options{Identity: append(opts, ociidentity.WithTagNamespace(ociidentity.TagNamespace{Name: "root", Tags: []string{"k"}}))})
	c := e.IdentityClient(t)
	var names []string
	req := identity.ListTagNamespacesRequest{CompartmentId: new(ocienv.Tenancy), IncludeSubcompartments: new(true), Limit: new(2)}
	for {
		resp, err := c.ListTagNamespaces(t.Context(), req)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		for _, ns := range resp.Items {
			if ns.LifecycleState != identity.TagNamespaceLifecycleStateActive || ns.TimeCreated == nil {
				t.Errorf("namespace = %+v", ns)
			}
			names = append(names, *ns.Name)
		}
		if resp.OpcNextPage == nil {
			break
		}
		req.Page = resp.OpcNextPage
	}
	if got := strings.Join(names, ","); got != "billing,finance,ops,root" {
		t.Errorf("namespaces = %s", got)
	}
	resp, err := c.ListTagNamespaces(t.Context(), identity.ListTagNamespacesRequest{CompartmentId: new(ocienv.Tenancy)})
	if err != nil || len(resp.Items) != 1 {
		t.Errorf("without subcompartments = %+v, %v", resp.Items, err)
	}
	tags, err := c.ListTags(t.Context(), identity.ListTagsRequest{TagNamespaceId: resp.Items[0].Id})
	if err != nil || len(tags.Items) != 1 || *tags.Items[0].Name != "k" {
		t.Errorf("tags = %+v, %v", tags.Items, err)
	}
}

func TestRequestsNeedARegisteredKey(t *testing.T) {
	e := ocienv.Start(t, ocienv.Options{})
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	e.Key = other
	c := e.IdentityClient(t)
	_, err = c.ListAvailabilityDomains(t.Context(), identity.ListAvailabilityDomainsRequest{CompartmentId: new(ocienv.Compartment)})
	serviceError(t, err, http.StatusUnauthorized, "NotAuthenticated")
}

func TestARegionWithNoStandInIsNotReached(t *testing.T) {
	e := ocienv.Start(t, ocienv.Options{})
	c := e.IdentityClient(t)
	c.SetRegion("us-phoenix-1")
	_, err := c.ListAvailabilityDomains(t.Context(), identity.ListAvailabilityDomainsRequest{CompartmentId: new(ocienv.Compartment)})
	if _, ok := common.IsServiceError(err); ok || err == nil || !strings.Contains(err.Error(), "identity.us-phoenix-1") {
		t.Errorf("another region = %v, want no answer", err)
	}
}

func TestPolicyHidesTagNamespaces(t *testing.T) {
	p := access.Allow()
	e := ocienv.Start(t, ocienv.Options{Identity: []ociidentity.Option{ociidentity.WithPolicy(p)}})
	_, err := e.IdentityClient(t).ListTagNamespaces(t.Context(), identity.ListTagNamespacesRequest{CompartmentId: new(ocienv.Tenancy)})
	serviceError(t, err, http.StatusNotFound, "NotAuthorizedOrNotFound")
	if d := p.Denials(); len(d) != 1 || d[0].Missing[0] != "TAG_NAMESPACE_INSPECT" {
		t.Errorf("denials = %v", d)
	}
	var se common.ServiceError
	if !errors.As(err, &se) {
		t.Errorf("%v is not a ServiceError", err)
	}
}
