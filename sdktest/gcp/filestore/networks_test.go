package filestore_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	gcompute "cloud.google.com/go/compute/apiv1"
	"cloud.google.com/go/compute/apiv1/computepb"
	"cloud.google.com/go/filestore/apiv1/filestorepb"
	"google.golang.org/api/option"
	sn "google.golang.org/api/servicenetworking/v1"
	"google.golang.org/grpc/codes"

	"github.com/parallelworks/squall/gcp/compute"
	"github.com/parallelworks/squall/gcp/filestore"
	"github.com/parallelworks/squall/gcp/servicenetworking"
)

const vpc = "https://www.googleapis.com/compute/v1/projects/" + project + "/global/networks/vpc"

type networks struct {
	compute  *gcompute.NetworksClient
	psa      *sn.APIService
	computes *compute.Server
	sn       *servicenetworking.Server
}

// serveNetworks serves a compute server holding the network vpc with a subnetwork on 10.0.0.0/20 and
// the private services access range psa on 10.100.0.0/20, and a Service Networking server that checks against it.
func serveNetworks(t *testing.T) *networks {
	t.Helper()
	n := &networks{computes: compute.New()}
	n.sn = servicenetworking.New(servicenetworking.WithCompute(n.computes))
	csrv := httptest.NewServer(n.computes)
	t.Cleanup(csrv.Close)
	ssrv := httptest.NewServer(n.sn)
	t.Cleanup(ssrv.Close)
	ctx := t.Context()
	co := []option.ClientOption{option.WithEndpoint(csrv.URL), option.WithoutAuthentication()}
	var err error
	if n.compute, err = gcompute.NewNetworksRESTClient(ctx, co...); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.compute.Close() })
	subnets, err := gcompute.NewSubnetworksRESTClient(ctx, co...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subnets.Close() })
	addresses, err := gcompute.NewGlobalAddressesRESTClient(ctx, co...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = addresses.Close() })
	if n.psa, err = sn.NewService(ctx, option.WithEndpoint(ssrv.URL+"/"), option.WithoutAuthentication()); err != nil {
		t.Fatal(err)
	}
	op, err := n.compute.Insert(ctx, &computepb.InsertNetworkRequest{Project: project, NetworkResource: &computepb.Network{Name: new("vpc"), AutoCreateSubnetworks: new(false)}})
	if err == nil {
		err = op.Wait(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	op, err = subnets.Insert(ctx, &computepb.InsertSubnetworkRequest{Project: project, Region: "us-central1", SubnetworkResource: &computepb.Subnetwork{
		Name: new("sub"), Network: new(vpc), IpCidrRange: new("10.0.0.0/20"),
	}})
	if err == nil {
		err = op.Wait(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	op, err = addresses.Insert(ctx, &computepb.InsertGlobalAddressRequest{Project: project, AddressResource: &computepb.Address{
		Name: new("psa"), Purpose: new("VPC_PEERING"), AddressType: new("INTERNAL"), Address: new("10.100.0.0"), PrefixLength: new(int32(20)), Network: new(vpc),
	}})
	if err == nil {
		err = op.Wait(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (n *networks) peerings(t *testing.T) []string {
	t.Helper()
	got, err := n.compute.Get(t.Context(), &computepb.GetNetworkRequest{Project: project, Network: "vpc"})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range got.GetPeerings() {
		out = append(out, p.GetName()+" "+p.GetState())
	}
	return out
}

func TestDirectPeeringPeersTheNetworkUntilTheLastInstanceGoes(t *testing.T) {
	n := serveNetworks(t)
	_, c := setup(t, filestore.WithCompute(n.computes))
	inst := create(t, c, "a", "a")
	if got := inst.GetNetworks()[0].GetReservedIpRange(); got != "10.0.16.0/29" {
		t.Errorf("block = %s, want the first past the subnetwork", got)
	}
	if p := n.peerings(t); len(p) != 1 || !strings.HasPrefix(p[0], "filestore-peer-") || !strings.HasSuffix(p[0], " ACTIVE") {
		t.Fatalf("peerings = %v, want one active filestore-peer-", p)
	}
	op, err := c.DeleteInstance(t.Context(), &filestorepb.DeleteInstanceRequest{Name: inst.GetName()})
	if err == nil {
		err = op.Wait(t.Context())
	}
	if err != nil {
		t.Fatal(err)
	}
	if p := n.peerings(t); len(p) != 0 {
		t.Errorf("peerings after the delete = %v, want none", p)
	}

	req := createRequest("lost", "a")
	req.Instance.Networks[0].Network = "missing"
	cop, err := c.CreateInstance(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cop.Wait(t.Context()); code(err) != codes.FailedPrecondition {
		t.Errorf("create on a missing network = %v, want FailedPrecondition", err)
	}
}

func TestPrivateServiceAccessNeedsAConnection(t *testing.T) {
	n := serveNetworks(t)
	_, c := setup(t, filestore.WithCompute(n.computes), filestore.WithServiceNetworking(n.sn))
	req := createRequest("a", "a")
	req.Instance.Networks[0].ConnectMode = filestorepb.NetworkConfig_PRIVATE_SERVICE_ACCESS
	req.Instance.Networks[0].ReservedIpRange = "psa"
	op, err := c.CreateInstance(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(t.Context()); code(err) != codes.FailedPrecondition {
		t.Fatalf("create without a connection = %v, want FailedPrecondition", err)
	}
	sop, err := n.psa.Services.Connections.Create("services/servicenetworking.googleapis.com", &sn.Connection{
		Network: "projects/" + project + "/global/networks/vpc", ReservedPeeringRanges: []string{"psa"},
	}).Context(t.Context()).Do()
	if err != nil || !sop.Done || sop.Error != nil {
		t.Fatalf("connect = %+v, %v", sop, err)
	}
	op, err = c.CreateInstance(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := op.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if network := inst.GetNetworks()[0]; network.GetReservedIpRange() != "10.100.0.0/29" || network.GetIpAddresses()[0] != "10.100.0.2" {
		t.Errorf("network = %+v, want a block of psa", network)
	}
	if p := n.peerings(t); len(p) != 1 || p[0] != "servicenetworking-googleapis-com ACTIVE" {
		t.Errorf("peerings = %v, want only the connection's", p)
	}
}
