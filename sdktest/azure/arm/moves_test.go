package arm_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v9"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources/v3"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/azure/arm"
	"github.com/parallelworks/squall/fault"
)

const target = "import-1"

func groupResourceID(g string) string {
	return "/subscriptions/" + subscription + "/resourceGroups/" + g
}

func moveInfo(targetGroup string, ids ...string) armresources.MoveInfo {
	var resources []*string
	for _, id := range ids {
		resources = append(resources, new(id))
	}
	return armresources.MoveInfo{Resources: resources, TargetResourceGroup: new(groupResourceID(targetGroup))}
}

func (c *clients) validateMove(t *testing.T, info armresources.MoveInfo) error {
	t.Helper()
	p, err := c.resources.BeginValidateMoveResources(t.Context(), group, info, nil)
	_, err = wait(t, p, err)
	return err
}

func (c *clients) move(t *testing.T, info armresources.MoveInfo) error {
	t.Helper()
	p, err := c.resources.BeginMoveResources(t.Context(), group, info, nil)
	_, err = wait(t, p, err)
	return err
}

func TestMoveResourcesIntoAnotherGroup(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	c.createGroup(t, target, map[string]*string{"session-id": new("imp1")})
	body := diskBody(location, 10)
	body.Tags = map[string]*string{"owner": new("a")}
	disk, err := c.putDisk(t, "data", body)
	if err != nil {
		t.Fatal(err)
	}
	moved := strings.Replace(*disk.ID, "/resourceGroups/"+group+"/", "/resourceGroups/"+target+"/", 1)
	if _, err := c.tags.GetAtScope(t.Context(), moved, nil); status(err) != http.StatusNotFound {
		t.Fatalf("tags of a resource not moved yet = %v", err)
	}
	info := moveInfo(target, *disk.ID)
	if err := c.validateMove(t, info); err != nil {
		t.Fatal(err)
	}
	if _, err := c.disks.Get(t.Context(), group, "data", nil); err != nil {
		t.Fatalf("validating moved the disk: %v", err)
	}
	if err := c.move(t, info); err != nil {
		t.Fatal(err)
	}
	tags, err := c.tags.GetAtScope(t.Context(), moved, nil)
	if err != nil || *tags.Properties.Tags["owner"] != "a" || *tags.ID != moved+"/providers/Microsoft.Resources/tags/default" {
		t.Fatalf("tags at the moved ID = %+v, %v", tags, err)
	}
	if _, err := c.disks.Get(t.Context(), group, "data", nil); code(err) != "ResourceNotFound" {
		t.Fatalf("the disk at its old ID = %v", err)
	}
	got, err := c.disks.Get(t.Context(), target, "data", nil)
	if err != nil || *got.ID != moved || *got.Properties.DiskSizeGB != 10 {
		t.Fatalf("the disk in its new group = %+v, %v", got.Disk, err)
	}
	if res := c.server.Resources(); len(res) != 1 || res[0].ID != moved {
		t.Fatalf("Resources = %+v", res)
	}
	if err := c.validateMove(t, info); code(err) != "ResourceMoveProviderValidationFailed" || !strings.Contains(err.Error(), "MoveResourcesNotFound") {
		t.Fatalf("moving it again = %v", err)
	}
	groupTags, err := c.tags.GetAtScope(t.Context(), groupResourceID(target), nil)
	if err != nil || *groupTags.Properties.Tags["session-id"] != "imp1" {
		t.Fatalf("tags of the group = %+v, %v", groupTags, err)
	}
}

func TestMoveStorageAccountKeepsItsEndpointConnected(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	c.createGroup(t, target, nil)
	acct := c.createAccount(t, group, "files1")
	if _, err := c.shares.Create(t.Context(), group, "files1", "data", armstorage.FileShare{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.putEndpoint(t, endpointBody(subnet, *acct.ID, "file")); err != nil {
		t.Fatal(err)
	}
	if err := c.move(t, moveInfo(target, *acct.ID)); err != nil {
		t.Fatal(err)
	}
	moved, err := c.accounts.GetProperties(t.Context(), target, "files1", nil)
	if err != nil || !strings.Contains(*moved.ID, "/resourceGroups/"+target+"/") {
		t.Fatalf("the moved account = %+v, %v", moved.Account, err)
	}
	if share, err := c.shares.Get(t.Context(), target, "files1", "data", nil); err != nil || *share.ID != *moved.ID+"/fileServices/default/shares/data" {
		t.Fatalf("its share = %+v, %v", share, err)
	}
	pe, err := c.endpoints.Get(t.Context(), group, "pe", nil)
	if err != nil {
		t.Fatal(err)
	}
	conn := pe.Properties.PrivateLinkServiceConnections[0].Properties
	if *conn.PrivateLinkServiceID != *moved.ID || *conn.PrivateLinkServiceConnectionState.Status != "Approved" {
		t.Fatalf("the endpoint's connection = %+v", conn)
	}
}

func TestMoveNeedsItsDependentResources(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	c.createGroup(t, target, nil)
	pip := c.createPIP(t, "pip")
	np, err := c.nics.BeginCreateOrUpdate(t.Context(), group, "nic", nicBody(nil, pip.ID), nil)
	nic, err := wait(t, np, err)
	if err != nil {
		t.Fatal(err)
	}
	vm := c.createVM(t, "vm", nic.Interface)
	osDisk := *vm.Properties.StorageProfile.OSDisk.ManagedDisk.ID
	for name, tc := range map[string]struct {
		id      string
		missing []string
	}{
		"a public IP address an interface uses": {*pip.ID, []string{*nic.ID, *vm.ID, osDisk}},
		"a VM's OS disk":                        {osDisk, []string{*nic.ID, *pip.ID, *vm.ID}},
	} {
		err := c.validateMove(t, moveInfo(target, tc.id))
		if code(err) != "ResourceMoveProviderValidationFailed" || status(err) != http.StatusConflict || !strings.Contains(err.Error(), "MissingMoveDependentResources") {
			t.Fatalf("moving %s alone = %v", name, err)
		}
		for _, id := range tc.missing {
			if !strings.Contains(err.Error(), id) {
				t.Errorf("moving %s alone does not name %s: %v", name, id, err)
			}
		}
	}
	if err := c.validateMove(t, moveInfo(target, *pip.ID, *nic.ID)); status(err) != http.StatusBadRequest {
		t.Fatalf("moving a type the server does not move = %v", err)
	}
	spare := c.createPIP(t, "spare")
	if err := c.validateMove(t, moveInfo(target, *spare.ID)); err != nil {
		t.Fatalf("a public IP address nothing uses = %v", err)
	}
}

func TestMoveRequestErrors(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	c.createGroup(t, target, nil)
	c.createGroup(t, "other", nil)
	disk, err := c.putDisk(t, "data", diskBody(location, 10))
	if err != nil {
		t.Fatal(err)
	}
	prefix := groupResourceID(group) + "/providers/"
	if err := c.validateMove(t, moveInfo("nope", *disk.ID)); code(err) != "ResourceGroupNotFound" || status(err) != http.StatusBadRequest {
		t.Errorf("a target group that does not exist = %v", err)
	}
	other := groupResourceID("other") + "/providers/Microsoft.Compute/disks/data"
	if err := c.validateMove(t, moveInfo(target, other)); status(err) != http.StatusBadRequest {
		t.Errorf("a resource in another group = %v", err)
	}
	if err := c.validateMove(t, moveInfo(target, prefix+"Microsoft.Storage/storageAccounts/st1/fileServices/default")); code(err) != "ResourceNotTopLevel" {
		t.Errorf("a child resource = %v", err)
	}
	if err := c.validateMove(t, moveInfo(target, prefix+"Microsoft.Compute/disks/nope")); code(err) != "ResourceMoveProviderValidationFailed" ||
		!strings.Contains(err.Error(), "MoveResourcesNotFound") {
		t.Errorf("a resource that does not exist = %v", err)
	}
	if err := c.validateMove(t, moveInfo(group, *disk.ID)); status(err) != http.StatusBadRequest {
		t.Errorf("a move into its own group = %v", err)
	}
	dp, err := c.disks.BeginCreateOrUpdate(t.Context(), target, "data", diskBody(location, 5), nil)
	if _, err = wait(t, dp, err); err != nil {
		t.Fatal(err)
	}
	if err := c.validateMove(t, moveInfo(target, *disk.ID)); code(err) != "ResourceMoveProviderValidationFailed" || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a name the target holds = %v", err)
	}
}

func TestMoveHoldsBothGroups(t *testing.T) {
	c := setup(t, arm.WithSettleAfter(10))
	c.createGroup(t, group, nil)
	c.createGroup(t, target, nil)
	pip := c.createPIP(t, "pip")
	other := c.createPIP(t, "other")
	p, err := c.resources.BeginMoveResources(t.Context(), group, moveInfo(target, *pip.ID), nil)
	if err != nil {
		t.Fatal(err)
	}
	pollOnce(t, p)
	busy := func(err error) bool { return code(err) == "ResourcesBeingMoved" && status(err) == http.StatusConflict }
	if _, err := c.pips.BeginCreateOrUpdate(t.Context(), target, "new", armnetwork.PublicIPAddress{Location: new(location)}, nil); !busy(err) {
		t.Errorf("a write to the target group = %v", err)
	}
	if _, err := c.pips.BeginDelete(t.Context(), group, "other", nil); !busy(err) {
		t.Errorf("a delete in the source group = %v", err)
	}
	if _, err := c.resources.BeginValidateMoveResources(t.Context(), group, moveInfo(target, *other.ID), nil); !busy(err) {
		t.Errorf("another move from the group = %v", err)
	}
	if _, err := c.groups.BeginDelete(t.Context(), target, nil); !busy(err) {
		t.Errorf("deleting the target group = %v", err)
	}
	c.server.Settle()
	if _, err := p.PollUntilDone(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.pips.Get(t.Context(), target, "pip", nil); err != nil {
		t.Fatalf("the moved address = %v", err)
	}
	if _, err := c.pips.BeginDelete(t.Context(), group, "other", nil); err != nil {
		t.Fatalf("a delete once the move is done = %v", err)
	}
}

func TestMoveNeedsItsActions(t *testing.T) {
	const (
		validate = "Microsoft.Resources/subscriptions/resourceGroups/validateMoveResources/action"
		move     = "Microsoft.Resources/subscriptions/resourceGroups/moveResources/action"
		write    = "Microsoft.Resources/subscriptions/resourceGroups/write"
	)
	setupWith := func(t *testing.T, grants ...string) (*clients, string) {
		t.Helper()
		c := setup(t, arm.WithPolicy(access.Allow(slices.Concat(grants, []string{
			write, "Microsoft.Compute/disks/write", "Microsoft.Resources/subscriptions/operationresults/read",
		})...)))
		c.createGroup(t, group, nil)
		c.createGroup(t, target, nil)
		disk, err := c.putDisk(t, "data", diskBody(location, 10))
		if err != nil {
			t.Fatal(err)
		}
		return c, *disk.ID
	}
	c, disk := setupWith(t)
	if err := c.validateMove(t, moveInfo(target, disk)); code(err) != "AuthorizationFailed" || !strings.Contains(err.Error(), validate) {
		t.Fatalf("validating without %s = %v", validate, err)
	}
	if err := c.move(t, moveInfo(target, disk)); code(err) != "AuthorizationFailed" || !strings.Contains(err.Error(), move) {
		t.Fatalf("moving without %s = %v", move, err)
	}
	c, disk = setupWith(t, validate, move)
	if err := c.validateMove(t, moveInfo(target, disk)); err != nil {
		t.Fatal(err)
	}
	if err := c.move(t, moveInfo(target, disk)); err != nil {
		t.Fatal(err)
	}

	c = setup(t, arm.WithPolicy(access.Allow(validate, "Microsoft.Resources/subscriptions/resourceGroups/read")))
	if _, err := c.resources.BeginValidateMoveResources(t.Context(), group, moveInfo(target, groupResourceID(group)+"/providers/Microsoft.Compute/disks/data"), nil); code(err) != "LinkedAuthorizationFailed" ||
		!strings.Contains(err.Error(), write) || !strings.Contains(err.Error(), groupResourceID(target)) {
		t.Fatalf("validating without %s on the target = %v", write, err)
	}
}

func TestMoveFailedOperation(t *testing.T) {
	faults := fault.New().Add(fault.Rule{
		Method: "Microsoft.Resources/subscriptions/resourceGroups/moveResources/action", Nth: 1, Fault: fault.FailOperation(http.StatusConflict),
	})
	c := setup(t, arm.WithFaults(faults))
	c.createGroup(t, group, nil)
	c.createGroup(t, target, nil)
	pip := c.createPIP(t, "pip")
	if err := c.move(t, moveInfo(target, *pip.ID)); status(err) != http.StatusConflict {
		t.Fatalf("a failed move = %v", err)
	}
	if _, err := c.pips.Get(t.Context(), group, "pip", nil); err != nil {
		t.Fatalf("a failed move took effect: %v", err)
	}
	if err := c.move(t, moveInfo(target, *pip.ID)); err != nil {
		t.Fatalf("moving it again = %v", err)
	}
}
