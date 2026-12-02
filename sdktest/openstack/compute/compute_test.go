package compute_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/flavors"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/keypairs"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/external"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/extensions/layer3/floatingips"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/networks"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/ports"
	"github.com/gophercloud/gophercloud/v2/openstack/networking/v2/subnets"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/openstack/compute"
	"github.com/parallelworks/squall/sdktest/internal/osenv"
)

// microversion is the one a node provisioner pins, for tags in a create.
const microversion = "2.52"

type cloud struct {
	env               *osenv.Env
	compute, network  *gophercloud.ServiceClient
	private, external string
}

// setup serves a cloud with a private network on 10.0.0.0/24, or cidr, and
// an external network public on 172.24.4.0/24, as alice in demo.
func setup(t *testing.T, cidr string, o osenv.Options) *cloud {
	t.Helper()
	e := osenv.Start(t, o)
	cc, nc := osenv.Clients(t, e.Provider(t, osenv.Project), microversion)
	c := &cloud{env: e, compute: cc, network: nc}
	c.private = makeNetwork(t, nc, "private", cidr, false)
	c.external = makeNetwork(t, nc, "public", "172.24.4.0/24", true)
	return c
}

func makeNetwork(t *testing.T, nc *gophercloud.ServiceClient, name, cidr string, ext bool) string {
	t.Helper()
	n, err := networks.Create(t.Context(), nc, external.CreateOptsExt{
		CreateOptsBuilder: networks.CreateOpts{Name: name}, External: &ext,
	}).Extract()
	if err != nil {
		t.Fatalf("create network %s: %v", name, err)
	}
	if _, err := subnets.Create(t.Context(), nc, subnets.CreateOpts{NetworkID: n.ID, CIDR: cidr, IPVersion: gophercloud.IPv4}).Extract(); err != nil {
		t.Fatalf("create subnet %s: %v", cidr, err)
	}
	return n.ID
}

func (c *cloud) createOpts(name string, tags ...string) servers.CreateOpts {
	return servers.CreateOpts{
		Name: name, FlavorRef: "2", ImageRef: osenv.ImageID,
		Networks: []servers.Network{{UUID: c.private}},
		UserData: []byte("#!/bin/sh\necho started\n"),
		Tags:     tags,
	}
}

func (c *cloud) boot(t *testing.T, name string, tags ...string) *servers.Server {
	t.Helper()
	s, err := servers.Create(t.Context(), c.compute, c.createOpts(name, tags...), nil).Extract()
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return s
}

// waitFor polls the server until it has status, as a provisioner's poll
// loop does, and returns it.
func waitFor(t *testing.T, cc *gophercloud.ServiceClient, id, status string) *servers.Server {
	t.Helper()
	for range 20 {
		s, err := servers.Get(t.Context(), cc, id).Extract()
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
		if s.Status == status {
			return s
		}
		if s.Status == "ERROR" {
			t.Fatalf("server %s is in ERROR: %+v", id, s.Fault)
		}
	}
	t.Fatalf("server %s never reached %s", id, status)
	return nil
}

func waitGone(t *testing.T, cc *gophercloud.ServiceClient, id string) {
	t.Helper()
	for range 20 {
		_, err := servers.Get(t.Context(), cc, id).Extract()
		if gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
			return
		}
		if err != nil {
			t.Fatalf("get %s: %v", id, err)
		}
	}
	t.Fatalf("server %s was never deleted", id)
}

// addressOf returns the server's address of kind, fixed or floating.
func addressOf(s *servers.Server, kind string) string {
	for _, list := range s.Addresses {
		for _, a := range list.([]any) {
			m := a.(map[string]any)
			if m["OS-EXT-IPS:type"] == kind {
				return m["addr"].(string)
			}
		}
	}
	return ""
}

// TestProvisionAndTearDownANode follows a node provisioner: boot a tagged
// server, wait for it, give its port a floating IP from the pool named
// public, then delete it, wait for it to go and release the floating IP that
// deleting it left behind.
func TestProvisionAndTearDownANode(t *testing.T) {
	c := setup(t, "10.0.0.0/24", osenv.Options{Compute: []compute.Option{compute.WithSettleAfter(2)}})
	ctx := t.Context()
	created := c.boot(t, "node-1", "cluster=c1", "role=worker")
	if created.AdminPass == "" {
		t.Error("create answered no adminPass")
	}

	building, err := servers.Get(ctx, c.compute, created.ID).Extract()
	if err != nil || building.Status != "BUILD" || len(building.Addresses) != 0 {
		t.Fatalf("first get = %+v, %v; want BUILD with no addresses", building, err)
	}
	s := waitFor(t, c.compute, created.ID, "ACTIVE")
	fixed := addressOf(s, "fixed")
	if fixed != "10.0.0.2" || s.Tags == nil || !slices.Equal(*s.Tags, []string{"cluster=c1", "role=worker"}) {
		t.Fatalf("active server: fixed %q tags %v", fixed, s.Tags)
	}

	isExternal := true
	pages, err := networks.List(c.network, external.ListOptsExt{ListOptsBuilder: networks.ListOpts{Name: "public"}, External: &isExternal}).AllPages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pools, err := networks.ExtractNetworks(pages)
	if err != nil || len(pools) != 1 || pools[0].ID != c.external {
		t.Fatalf("external networks named public = %+v, %v", pools, err)
	}
	pages, err = ports.List(c.network, ports.ListOpts{DeviceID: s.ID}).AllPages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	serverPorts, err := ports.ExtractPorts(pages)
	if err != nil || len(serverPorts) != 1 || serverPorts[0].FixedIPs[0].IPAddress != fixed || serverPorts[0].DeviceOwner != "compute:nova" {
		t.Fatalf("server ports = %+v, %v", serverPorts, err)
	}
	fip, err := floatingips.Create(ctx, c.network, floatingips.CreateOpts{
		FloatingNetworkID: pools[0].ID, PortID: serverPorts[0].ID, FixedIP: fixed,
	}).Extract()
	if err != nil || fip.Status != "ACTIVE" || fip.FixedIP != fixed {
		t.Fatalf("create floating IP = %+v, %v", fip, err)
	}
	s, err = servers.Get(ctx, c.compute, s.ID).Extract()
	if err != nil || addressOf(s, "floating") != fip.FloatingIP {
		t.Fatalf("server addresses = %v, %v; want floating %s", s.Addresses, err, fip.FloatingIP)
	}

	if err := servers.Delete(ctx, c.compute, s.ID).ExtractErr(); err != nil {
		t.Fatal(err)
	}
	deleting, err := servers.Get(ctx, c.compute, s.ID).Extract()
	if err != nil || deleting.TaskState != "deleting" {
		t.Fatalf("get after delete = %+v, %v; want task_state deleting", deleting, err)
	}
	waitGone(t, c.compute, s.ID)

	pages, err = floatingips.List(c.network, floatingips.ListOpts{FloatingIP: fip.FloatingIP}).AllPages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	left, err := floatingips.ExtractFloatingIPs(pages)
	if err != nil || len(left) != 1 || left[0].PortID != "" || left[0].Status != "DOWN" {
		t.Fatalf("floating IPs after the delete = %+v, %v; want one, disassociated", left, err)
	}
	if err := floatingips.Delete(ctx, c.network, left[0].ID).ExtractErr(); err != nil {
		t.Fatal(err)
	}
	if n := len(c.env.Network.Ports()) + len(c.env.Network.FloatingIPs()); n != 0 {
		t.Errorf("%d ports and floating IPs left", n)
	}
}

// TestALostCreateLeavesAServerToFindByTag shows why a provisioner cleans up by
// tag: the create took effect, but the caller never learned the server's ID.
func TestALostCreateLeavesAServerToFindByTag(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "compute.servers.create", Nth: 1, Fault: fault.LoseResponse()})
	c := setup(t, "10.0.0.0/24", osenv.Options{Compute: []compute.Option{compute.WithFaults(faults)}})
	ctx := t.Context()
	if _, err := servers.Create(ctx, c.compute, c.createOpts("node-1", "cluster=c1"), nil).Extract(); err == nil {
		t.Fatal("create succeeded through a lost response")
	}
	pages, err := servers.List(c.compute, nil).AllPages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	all, err := servers.ExtractServers(pages)
	if err != nil || len(all) != 1 || all[0].Tags == nil || !slices.Contains(*all[0].Tags, "cluster=c1") {
		t.Fatalf("servers = %+v, %v; want the one the lost create made", all, err)
	}
	if err := servers.Delete(ctx, c.compute, all[0].ID).ExtractErr(); err != nil {
		t.Fatal(err)
	}
	if got := c.env.Compute.Instances(); len(got) != 0 {
		t.Errorf("instances left: %+v", got)
	}
}

func TestAFailedBuildEndsInErrorWithItsFault(t *testing.T) {
	faults := fault.New().Add(fault.Rule{
		Method: "compute.servers.create", Nth: 1,
		Fault: fault.FailOperation(http.StatusInternalServerError).WithMessage("No valid host was found. There are not enough hosts available."),
	})
	c := setup(t, "10.0.0.0/24", osenv.Options{Compute: []compute.Option{compute.WithFaults(faults)}})
	s := c.boot(t, "node-1")
	got, err := servers.Get(t.Context(), c.compute, s.ID).Extract()
	if err != nil || got.Status != "ERROR" || got.Fault.Code != 500 || !strings.HasPrefix(got.Fault.Message, "No valid host") {
		t.Fatalf("get = %+v, %v; want ERROR with the fault", got, err)
	}
	if n := len(c.env.Network.Ports()); n != 0 {
		t.Errorf("a failed build left %d ports", n)
	}
}

func TestABuildOnAFullSubnetFailsAfterTheCreate(t *testing.T) {
	c := setup(t, "10.0.0.0/30", osenv.Options{})
	first := waitFor(t, c.compute, c.boot(t, "node-1").ID, "ACTIVE")
	if addr := addressOf(first, "fixed"); addr != "10.0.0.2" {
		t.Fatalf("first server's address = %q", addr)
	}
	second, err := servers.Get(t.Context(), c.compute, c.boot(t, "node-2").ID).Extract()
	if err != nil || second.Status != "ERROR" || !strings.Contains(second.Fault.Message, "Failed to allocate the network(s)") {
		t.Fatalf("second server = %+v, %v; want ERROR for want of an address", second, err)
	}
}

func TestCreatesNovaRefuses(t *testing.T) {
	c := setup(t, "10.0.0.0/24", osenv.Options{Compute: []compute.Option{compute.WithQuota("instances", 1)}})
	ctx := t.Context()
	waitFor(t, c.compute, c.boot(t, "first").ID, "ACTIVE")
	old := *c.compute
	old.Microversion = "2.51"
	future := *c.compute
	future.Microversion = "2.200"
	unknownNet := c.createOpts("x")
	unknownNet.Networks = []servers.Network{{UUID: "9f3c1a2b-0000-4000-8000-000000000001"}}
	noImage := c.createOpts("x")
	noImage.ImageRef = "9f3c1a2b-0000-4000-8000-000000000002"
	for _, tc := range []struct {
		name   string
		client *gophercloud.ServiceClient
		opts   servers.CreateOptsBuilder
		status int
		says   string
	}{
		{"over quota", c.compute, c.createOpts("x"), http.StatusForbidden, "Quota exceeded for instances: Requested 1, but already used 1 of 1 instances"},
		{"an unknown network", c.compute, unknownNet, http.StatusBadRequest, "could not be found"},
		{"an unknown image", c.compute, noImage, http.StatusBadRequest, "Image"},
		{"tags before 2.52", &old, c.createOpts("x", "t"), http.StatusBadRequest, "'tags' was unexpected"},
		{"an unsupported microversion", &future, c.createOpts("x"), http.StatusNotAcceptable, "maximum is 2.96"},
		{"a key pair", c.compute, keypairs.CreateOptsExt{CreateOptsBuilder: c.createOpts("x"), KeyName: "mine"}, http.StatusBadRequest, "Invalid key_name provided."},
	} {
		_, err := servers.Create(ctx, tc.client, tc.opts, nil).Extract()
		if !gophercloud.ResponseCodeIs(err, tc.status) || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: %v, want %d saying %q", tc.name, err, tc.status, tc.says)
		}
	}
}

func TestStopAndStart(t *testing.T) {
	c := setup(t, "10.0.0.0/24", osenv.Options{})
	ctx := t.Context()
	id := c.boot(t, "node-1").ID
	if err := servers.Stop(ctx, c.compute, id).ExtractErr(); err != nil {
		t.Fatal(err)
	}
	s := waitFor(t, c.compute, id, "SHUTOFF")
	if s.PowerState != servers.SHUTDOWN {
		t.Errorf("power state = %v", s.PowerState)
	}
	if err := servers.Stop(ctx, c.compute, id).ExtractErr(); !gophercloud.ResponseCodeIs(err, http.StatusConflict) {
		t.Errorf("stopping a stopped server = %v, want 409", err)
	}
	if err := servers.Start(ctx, c.compute, id).ExtractErr(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, c.compute, id, "ACTIVE")
}

// TestAnInventoryPagesThroughServersWithTheirFlavors lists raw servers at the
// microversion that embeds flavors, a page at a time.
func TestAnInventoryPagesThroughServersWithTheirFlavors(t *testing.T) {
	c := setup(t, "10.0.0.0/24", osenv.Options{})
	for i := range 3 {
		c.boot(t, fmt.Sprintf("node-%d", i))
	}
	inventory := *c.compute
	inventory.Microversion = "2.53"
	pages, err := servers.List(&inventory, servers.ListOpts{Limit: 2}).AllPages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var raw []map[string]any
	if err := servers.ExtractServersInto(pages, &raw); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range raw {
		names = append(names, s["name"].(string))
		if f := s["flavor"].(map[string]any); f["original_name"] != "m1.small" {
			t.Errorf("flavor = %v", f)
		}
	}
	if !slices.Equal(names, []string{"node-2", "node-1", "node-0"}) {
		t.Errorf("names = %v, want newest first", names)
	}
}

func TestFlavorsPageAndFilter(t *testing.T) {
	c := setup(t, "10.0.0.0/24", osenv.Options{Compute: []compute.Option{
		compute.WithFlavor(compute.Flavor{ID: "gpu", Name: "g1.large", VCPUs: 8, RAM: 65536, Disk: 100, IsPublic: true, ExtraSpecs: map[string]string{"pci_passthrough:alias": "a100:1"}}),
	}})
	pages, err := flavors.ListDetail(c.compute, flavors.ListOpts{Limit: 2, MinRAM: 4096}).AllPages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got, err := flavors.ExtractFlavors(pages)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range got {
		names = append(names, f.Name)
	}
	if !slices.Equal(names, []string{"m1.medium", "m1.large", "m1.xlarge", "g1.large"}) {
		t.Errorf("flavors with 4 GiB or more = %v", names)
	}
}

func TestPolicyNeedsAttachNetworkToNameNetworks(t *testing.T) {
	policy := access.Allow("os_compute_api:servers:create")
	c := setup(t, "10.0.0.0/24", osenv.Options{Compute: []compute.Option{compute.WithPolicy(policy)}})
	_, err := servers.Create(t.Context(), c.compute, c.createOpts("x"), nil).Extract()
	if !gophercloud.ResponseCodeIs(err, http.StatusForbidden) || !strings.Contains(err.Error(), "os_compute_api:servers:create:attach_network") {
		t.Fatalf("create = %v, want 403 for attach_network", err)
	}
	if d := policy.Denials(); len(d) != 1 || !slices.Equal(d[0].Missing, []string{"os_compute_api:servers:create:attach_network"}) {
		t.Errorf("Denials() = %+v", d)
	}
}

func TestARevokedTokenIsRenewed(t *testing.T) {
	c := setup(t, "10.0.0.0/24", osenv.Options{})
	id := c.boot(t, "node-1").ID
	c.env.Identity.RevokeTokens()
	if _, err := servers.Get(t.Context(), c.compute, id).Extract(); err != nil {
		t.Fatalf("get after the token was revoked = %v, want a reauthenticated success", err)
	}
}

func TestAnotherProjectCannotSeeTheServer(t *testing.T) {
	c := setup(t, "10.0.0.0/24", osenv.Options{})
	id := c.boot(t, "node-1").ID
	other, _ := osenv.Clients(t, c.env.Provider(t, osenv.Other), microversion)
	if _, err := servers.Get(t.Context(), other, id).Extract(); !gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		t.Fatalf("get from another project = %v, want 404", err)
	}
}

// TestComputeAloneMakesUpAddresses serves compute with no identity or
// network stand-in, with the client pointed straight at it.
func TestComputeAloneMakesUpAddresses(t *testing.T) {
	s := compute.New(compute.WithImage(compute.Image{ID: osenv.ImageID}))
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	client := &gophercloud.ServiceClient{ProviderClient: &gophercloud.ProviderClient{HTTPClient: *srv.Client()}, Endpoint: srv.URL + "/v2.1/", Type: "compute"}
	net := "11111111-2222-4333-8444-555555555555"
	created, err := servers.Create(t.Context(), client, servers.CreateOpts{
		Name: "x", FlavorRef: "1", ImageRef: osenv.ImageID, Networks: []servers.Network{{UUID: net}},
	}, nil).Extract()
	if err != nil {
		t.Fatal(err)
	}
	got, err := servers.Get(t.Context(), client, created.ID).Extract()
	if err != nil || got.Status != "ACTIVE" || got.TenantID != "demo" || addressOf(got, "fixed") != "10.0.0.1" || got.Addresses[net] == nil {
		t.Fatalf("get = %+v, %v", got, err)
	}
}
