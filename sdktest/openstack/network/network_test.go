package network_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/external"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/networks"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/subnets"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/openstack/network"
	"github.com/parallelworks/squall/sdktest/internal/osenv"
)

func setup(t *testing.T, opts ...network.Option) (*osenv.Env, *gophercloud.ServiceClient) {
	t.Helper()
	e := osenv.Start(t, osenv.Options{Network: opts})
	_, nc := osenv.Clients(t, e.Provider(t, osenv.Project), "")
	return e, nc
}

func makeNetwork(t *testing.T, nc *gophercloud.ServiceClient, name string, ext bool) string {
	t.Helper()
	n, err := networks.Create(t.Context(), nc, external.CreateOptsExt{CreateOptsBuilder: networks.CreateOpts{Name: name}, External: &ext}).Extract()
	if err != nil {
		t.Fatalf("create network %s: %v", name, err)
	}
	return n.ID
}

func makeSubnet(t *testing.T, nc *gophercloud.ServiceClient, network, cidr string) *subnets.Subnet {
	t.Helper()
	sn, err := subnets.Create(t.Context(), nc, subnets.CreateOpts{NetworkID: network, CIDR: cidr, IPVersion: gophercloud.IPv4}).Extract()
	if err != nil {
		t.Fatalf("create subnet %s: %v", cidr, err)
	}
	return sn
}

func makePort(t *testing.T, nc *gophercloud.ServiceClient, network string) *ports.Port {
	t.Helper()
	p, err := ports.Create(t.Context(), nc, ports.CreateOpts{NetworkID: network, DeviceID: "server-1"}).Extract()
	if err != nil {
		t.Fatalf("create port: %v", err)
	}
	return p
}

func TestSubnetDefaultsAndAddresses(t *testing.T) {
	_, nc := setup(t)
	net := makeNetwork(t, nc, "private", false)
	sn := makeSubnet(t, nc, net, "10.0.0.0/24")
	if sn.GatewayIP != "10.0.0.1" || !slices.Equal(sn.AllocationPools, []subnets.AllocationPool{{Start: "10.0.0.2", End: "10.0.0.254"}}) || !sn.EnableDHCP {
		t.Fatalf("subnet = %+v", sn)
	}
	p := makePort(t, nc, net)
	if len(p.FixedIPs) != 1 || p.FixedIPs[0].IPAddress != "10.0.0.2" || !strings.HasPrefix(p.MACAddress, "fa:16:3e:") || p.Status != "DOWN" {
		t.Fatalf("port = %+v", p)
	}
	got, err := networks.Get(t.Context(), nc, net).Extract()
	if err != nil || !slices.Equal(got.Subnets, []string{sn.ID}) || got.CreatedAt.IsZero() {
		t.Fatalf("network = %+v, %v", got, err)
	}
}

func TestRequestsNeutronRefuses(t *testing.T) {
	_, nc := setup(t)
	ctx := t.Context()
	net := makeNetwork(t, nc, "private", false)
	makeSubnet(t, nc, net, "10.0.0.0/24")
	makePort(t, nc, net)
	for _, tc := range []struct {
		name   string
		err    error
		status int
		says   string
	}{
		{"an overlapping subnet", create(subnets.Create(ctx, nc, subnets.CreateOpts{NetworkID: net, CIDR: "10.0.0.128/25", IPVersion: 4}).Extract()), http.StatusBadRequest, "overlaps with another subnet"},
		{"a host CIDR", create(subnets.Create(ctx, nc, subnets.CreateOpts{NetworkID: net, CIDR: "10.1.0.1/24", IPVersion: 4}).Extract()), http.StatusBadRequest, "'10.1.0.0/24' is recommended"},
		{"a pool holding the gateway", create(subnets.Create(ctx, nc, subnets.CreateOpts{
			NetworkID: net, CIDR: "10.2.0.0/24", IPVersion: 4,
			AllocationPools: []subnets.AllocationPool{{Start: "10.2.0.1", End: "10.2.0.9"}},
		}).Extract()), http.StatusConflict, "Gateway ip 10.2.0.1 conflicts with allocation pool 10.2.0.1-10.2.0.9"},
		{"a taken address", create(ports.Create(ctx, nc, ports.CreateOpts{NetworkID: net, FixedIPs: []ports.IP{{IPAddress: "10.0.0.2"}}}).Extract()), http.StatusConflict, "already allocated"},
		{"an attribute Neutron does not know", create(ports.Create(ctx, nc, ports.CreateOpts{NetworkID: net, ValueSpecs: &map[string]string{"bogus": "1"}}).Extract()), http.StatusBadRequest, "Unrecognized attribute(s) 'bogus'"},
		{"a network with a port", networks.Delete(ctx, nc, net).ExtractErr(), http.StatusConflict, "There are one or more ports still in use on the network"},
		{"a floating IP from an internal network", create(floatingips.Create(ctx, nc, floatingips.CreateOpts{FloatingNetworkID: net}).Extract()), http.StatusBadRequest, "is not a valid external network"},
		{"an unknown filter", create(networks.List(nc, networks.ListOpts{Tags: "a"}).AllPages(ctx)), http.StatusBadRequest, "[tags] is invalid attribute for filtering"},
	} {
		if !gophercloud.ResponseCodeIs(tc.err, tc.status) || !strings.Contains(tc.err.Error(), tc.says) {
			t.Errorf("%s: %v, want %d saying %q", tc.name, tc.err, tc.status, tc.says)
		}
	}
}

func create[T any](_ T, err error) error { return err }

func TestFloatingIPsFollowTheirPort(t *testing.T) {
	_, nc := setup(t)
	ctx := t.Context()
	private := makeNetwork(t, nc, "private", false)
	makeSubnet(t, nc, private, "10.0.0.0/24")
	public := makeNetwork(t, nc, "public", true)
	makeSubnet(t, nc, public, "172.24.4.0/24")
	p := makePort(t, nc, private)

	fip, err := floatingips.Create(ctx, nc, floatingips.CreateOpts{FloatingNetworkID: public, PortID: p.ID}).Extract()
	if err != nil || fip.FloatingIP != "172.24.4.2" || fip.FixedIP != "10.0.0.2" || fip.Status != "ACTIVE" {
		t.Fatalf("create = %+v, %v", fip, err)
	}
	_, err = floatingips.Create(ctx, nc, floatingips.CreateOpts{FloatingNetworkID: public, PortID: p.ID}).Extract()
	if !gophercloud.ResponseCodeIs(err, http.StatusConflict) || !strings.Contains(err.Error(), "already has a floating IP") {
		t.Errorf("a second floating IP on the address = %v, want 409", err)
	}
	if err := ports.Delete(ctx, nc, p.ID).ExtractErr(); err != nil {
		t.Fatal(err)
	}
	got, err := floatingips.Get(ctx, nc, fip.ID).Extract()
	if err != nil || got.PortID != "" || got.FixedIP != "" || got.Status != "DOWN" {
		t.Fatalf("floating IP after its port went = %+v, %v; want it disassociated and kept", got, err)
	}
	q := makePort(t, nc, private)
	got, err = floatingips.Update(ctx, nc, fip.ID, floatingips.UpdateOpts{PortID: &q.ID}).Extract()
	if err != nil || got.PortID != q.ID || got.Status != "ACTIVE" {
		t.Fatalf("associate = %+v, %v", got, err)
	}
	if err := floatingips.Delete(ctx, nc, fip.ID).ExtractErr(); err != nil {
		t.Fatal(err)
	}
	if _, err := floatingips.Get(ctx, nc, fip.ID).Extract(); !gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		t.Fatalf("get after delete = %v, want 404", err)
	}
}

// TestALostFloatingIPCreateLeaksAnAddress shows the leak a retry without a
// lookup causes: the lost create took an address too.
func TestALostFloatingIPCreateLeaksAnAddress(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "network.floatingips.create", Nth: 1, Fault: fault.LoseResponse()})
	e, nc := setup(t, network.WithFaults(faults))
	public := makeNetwork(t, nc, "public", true)
	makeSubnet(t, nc, public, "172.24.4.0/24")
	if _, err := floatingips.Create(t.Context(), nc, floatingips.CreateOpts{FloatingNetworkID: public}).Extract(); err == nil {
		t.Fatal("create succeeded through a lost response")
	}
	if _, err := floatingips.Create(t.Context(), nc, floatingips.CreateOpts{FloatingNetworkID: public}).Extract(); err != nil {
		t.Fatal(err)
	}
	if got := e.Network.FloatingIPs(); len(got) != 2 {
		t.Fatalf("floating IPs = %d, want the lost one and the retry's", len(got))
	}
}

func TestListsPageAndFilter(t *testing.T) {
	_, nc := setup(t)
	for i := range 5 {
		makeNetwork(t, nc, fmt.Sprintf("net-%d", i), i == 4)
	}
	pages, err := networks.List(nc, networks.ListOpts{Limit: 2}).AllPages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	all, err := networks.ExtractNetworks(pages)
	if err != nil || len(all) != 5 {
		t.Fatalf("all networks = %d, %v", len(all), err)
	}
	ext := false
	pages, err = networks.List(nc, external.ListOptsExt{ListOptsBuilder: networks.ListOpts{SortKey: "name", SortDir: "desc"}, External: &ext}).AllPages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	internal, _ := networks.ExtractNetworks(pages)
	var names []string
	for _, n := range internal {
		names = append(names, n.Name)
	}
	if !slices.Equal(names, []string{"net-3", "net-2", "net-1", "net-0"}) {
		t.Errorf("internal networks by name descending = %v", names)
	}
}

func TestProjectsSeeTheirOwnAndExternalNetworks(t *testing.T) {
	e, nc := setup(t)
	private := makeNetwork(t, nc, "private", false)
	makeSubnet(t, nc, private, "10.0.0.0/24")
	public := makeNetwork(t, nc, "public", true)
	p := makePort(t, nc, private)
	_, other := osenv.Clients(t, e.Provider(t, osenv.Other), "")
	if _, err := ports.Get(t.Context(), other, p.ID).Extract(); !gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		t.Errorf("another project's port = %v, want 404", err)
	}
	if _, err := networks.Get(t.Context(), other, private).Extract(); !gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		t.Errorf("another project's network = %v, want 404", err)
	}
	if _, err := networks.Get(t.Context(), other, public).Extract(); err != nil {
		t.Errorf("an external network = %v, want it visible", err)
	}
}

func TestQuotasAndPolicy(t *testing.T) {
	policy := access.Allow("create_network", "create_network:router:external", "create_subnet", "create_floatingip")
	_, nc := setup(t, network.WithQuota("floatingip", 1), network.WithPolicy(policy))
	public := makeNetwork(t, nc, "public", true)
	makeSubnet(t, nc, public, "172.24.4.0/24")
	ctx := t.Context()
	fip, err := floatingips.Create(ctx, nc, floatingips.CreateOpts{FloatingNetworkID: public}).Extract()
	if err != nil {
		t.Fatal(err)
	}
	_, err = floatingips.Create(ctx, nc, floatingips.CreateOpts{FloatingNetworkID: public}).Extract()
	if !gophercloud.ResponseCodeIs(err, http.StatusConflict) || !strings.Contains(err.Error(), "Quota exceeded for resources: ['floatingip']") {
		t.Errorf("a second floating IP = %v, want 409 OverQuota", err)
	}
	if err := floatingips.Delete(ctx, nc, fip.ID).ExtractErr(); !gophercloud.ResponseCodeIs(err, http.StatusForbidden) || !strings.Contains(err.Error(), "(rule:delete_floatingip) is disallowed by policy") {
		t.Errorf("delete without delete_floatingip = %v, want 403", err)
	}
	if _, err := floatingips.Get(ctx, nc, fip.ID).Extract(); !gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		t.Errorf("get without get_floatingip = %v, want 404", err)
	}
	if unused := policy.Unused(); len(unused) != 0 {
		t.Errorf("Unused() = %v", unused)
	}
}
