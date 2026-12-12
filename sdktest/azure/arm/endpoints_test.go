package arm_test

import (
	"net/http"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v9"
)

func endpointBody(subnetID, target string, groups ...string) armnetwork.PrivateEndpoint {
	var ids []*string
	for _, g := range groups {
		ids = append(ids, new(g))
	}
	return armnetwork.PrivateEndpoint{
		Location: new(location),
		Properties: &armnetwork.PrivateEndpointProperties{
			Subnet:                     &armnetwork.Subnet{ID: new(subnetID)},
			CustomNetworkInterfaceName: new("pe-nic"),
			PrivateLinkServiceConnections: []*armnetwork.PrivateLinkServiceConnection{{
				Name:       new("link"),
				Properties: &armnetwork.PrivateLinkServiceConnectionProperties{PrivateLinkServiceID: new(target), GroupIDs: ids},
			}},
		},
	}
}

func (c *clients) putEndpoint(t *testing.T, body armnetwork.PrivateEndpoint) (armnetwork.PrivateEndpoint, error) {
	t.Helper()
	p, err := c.endpoints.BeginCreateOrUpdate(t.Context(), group, "pe", body, nil)
	res, err := wait(t, p, err)
	return res.PrivateEndpoint, err
}

func TestPrivateEndpointChecksItsTarget(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	acct := c.createAccount(t, group, "files1")
	disk, err := c.putDisk(t, "data", diskBody(location, 10))
	if err != nil {
		t.Fatal(err)
	}
	prefix := "/subscriptions/" + subscription + "/resourceGroups/" + group + "/providers/"
	for name, tc := range map[string]struct {
		target, groupID, code string
	}{
		"a target that does not exist": {prefix + "Microsoft.Storage/storageAccounts/nope", "file", "InvalidResourceReference"},
		"a type without Private Link":  {*disk.ID, "disk", "InvalidPrivateLinkServiceIdType"},
		"a group ID the target lacks":  {*acct.ID, "files", "PrivateEndpointBadRequest"},
	} {
		if _, err := c.putEndpoint(t, endpointBody(subnet, tc.target, tc.groupID)); code(err) != tc.code || status(err) != http.StatusBadRequest {
			t.Errorf("%s = %v, want 400 %s", name, err, tc.code)
		}
	}
	if _, err := c.putEndpoint(t, endpointBody(subnet, *acct.ID)); code(err) != "PrivateEndpointBadRequest" {
		t.Errorf("a connection with no group ID = %v", err)
	}
	if got := c.server.NetworkInterfaces(); len(got) != 0 {
		t.Fatalf("refused endpoints left interfaces: %+v", got)
	}
	pe, err := c.putEndpoint(t, endpointBody(subnet, *acct.ID, "FILE"))
	if err != nil {
		t.Fatal(err)
	}
	page, err := c.endpoints.NewListPager(group, nil).NextPage(t.Context())
	if err != nil || len(page.Value) != 1 || *page.Value[0].ID != *pe.ID {
		t.Fatalf("endpoints in the group = %v, %v", page.Value, err)
	}
}

func TestPrivateEndpointTakesAnAddressInItsSubnet(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	vnet := c.createVNet(t, "vnet", map[string]string{"endpoints": "10.1.2.0/24"})
	acct := c.createAccount(t, group, "files1")
	pe, err := c.putEndpoint(t, endpointBody(*vnet.ID+"/subnets/endpoints", *acct.ID, "file"))
	if err != nil {
		t.Fatal(err)
	}
	nic, err := c.nics.Get(t.Context(), group, "pe-nic", nil)
	if err != nil {
		t.Fatal(err)
	}
	ip := nic.Properties.IPConfigurations[0].Properties
	if *ip.PrivateIPAddress != "10.1.2.4" || *ip.Subnet.ID != *vnet.ID+"/subnets/endpoints" || *nic.Properties.PrivateEndpoint.ID != *pe.ID {
		t.Fatalf("the endpoint's interface = %+v", nic.Properties)
	}
	got := c.server.PrivateEndpoints()
	if len(got) != 1 || got[0].PrivateIPAddress != "10.1.2.4" || got[0].NetworkInterface != *nic.ID || got[0].Target != *acct.ID ||
		got[0].GroupID != "file" || got[0].Status != "Approved" {
		t.Fatalf("PrivateEndpoints = %+v", got)
	}
	if _, err := c.subnets.BeginDelete(t.Context(), group, "vnet", "endpoints", nil); code(err) != "InUseSubnetCannotBeDeleted" {
		t.Fatalf("deleting the endpoint's subnet = %v", err)
	}
}

func TestPrivateEndpointOwnsItsInterface(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	acct := c.createAccount(t, group, "files1")
	pe, err := c.putEndpoint(t, endpointBody(subnet, *acct.ID, "file"))
	if err != nil {
		t.Fatal(err)
	}
	nic, err := c.nics.Get(t.Context(), group, "pe-nic", nil)
	if err != nil {
		t.Fatal(err)
	}
	dp, err := c.nics.BeginDelete(t.Context(), group, "pe-nic", nil)
	if _, err = wait(t, dp, err); code(err) != "NicInUse" || status(err) != http.StatusBadRequest {
		t.Fatalf("deleting the endpoint's interface = %v", err)
	}
	if _, err := c.nics.BeginCreateOrUpdate(t.Context(), group, "pe-nic", nicBody(nil, nil), nil); status(err) != http.StatusBadRequest {
		t.Fatalf("replacing the endpoint's interface = %v", err)
	}
	vp, err := c.vms.BeginCreateOrUpdate(t.Context(), group, "vm", vmBody(nic.ID), nil)
	if _, err = wait(t, vp, err); code(err) != "NicInUse" {
		t.Fatalf("a VM on the endpoint's interface = %v", err)
	}
	if got := c.server.NetworkInterfaces(); len(got) != 1 || got[0].PrivateEndpoint != *pe.ID {
		t.Fatalf("NetworkInterfaces = %+v", got)
	}
	gp, err := c.groups.BeginDelete(t.Context(), group, nil)
	if _, err = wait(t, gp, err); err != nil {
		t.Fatalf("deleting the group = %v", err)
	}
	if got := c.server.Resources(); len(got) != 0 {
		t.Fatalf("left after deleting the group: %+v", got)
	}
}

func TestPrivateEndpointDisconnectedOnceItsTargetIsGone(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	acct := c.createAccount(t, group, "files1")
	if _, err := c.putEndpoint(t, endpointBody(subnet, *acct.ID, "file")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.accounts.Delete(t.Context(), group, "files1", nil); err != nil {
		t.Fatal(err)
	}
	pe, err := c.endpoints.Get(t.Context(), group, "pe", nil)
	if err != nil {
		t.Fatal(err)
	}
	state := pe.Properties.PrivateLinkServiceConnections[0].Properties.PrivateLinkServiceConnectionState
	if *state.Status != "Disconnected" || c.server.PrivateEndpoints()[0].Status != "Disconnected" {
		t.Fatalf("an endpoint whose target is gone = %+v", state)
	}
	pe.Tags = map[string]*string{"owner": new("a")}
	if _, err := c.putEndpoint(t, pe.PrivateEndpoint); err != nil {
		t.Fatalf("updating an endpoint whose target is gone = %v", err)
	}
}
