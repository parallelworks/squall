package arm_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/azure/arm"
	"github.com/parallelworks/squall/fault"
)

const instanceWrite = "Microsoft.Compute/virtualMachineScaleSets/virtualMachines/write"

func (c *clients) allVMs(t *testing.T, opts *armcompute.VirtualMachinesClientListAllOptions) ([]*armcompute.VirtualMachine, int, error) {
	t.Helper()
	var out []*armcompute.VirtualMachine
	pages := 0
	pager := c.vms.NewListAllPager(opts)
	for pager.More() {
		page, err := pager.NextPage(t.Context())
		if err != nil {
			return out, pages, err
		}
		pages++
		out = append(out, page.Value...)
	}
	return out, pages, nil
}

func TestListAllVirtualMachines(t *testing.T) {
	c := setup(t, arm.WithPageSize(1))
	c.createGroup(t, group, nil)
	c.createGroup(t, "other", nil)
	a := c.createVM(t, "vm-a", c.createNIC(t, group, "nic-a", nil))
	flexible := "/subscriptions/" + subscription + "/resourceGroups/other/providers/Microsoft.Compute/virtualMachineScaleSets/flex"
	body := vmBody(c.createNIC(t, "other", "nic-b", nil).ID)
	body.Properties.VirtualMachineScaleSet = &armcompute.SubResource{ID: new(flexible)}
	p, err := c.vms.BeginCreateOrUpdate(t.Context(), "other", "vm-b", body, nil)
	b, err := wait(t, p, err)
	if err != nil {
		t.Fatal(err)
	}
	vms, pages, err := c.allVMs(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, vm := range vms {
		ids = append(ids, *vm.ID)
	}
	if want := []string{*b.ID, *a.ID}; !slices.Equal(ids, want) || pages != 2 {
		t.Fatalf("VMs = %v in %d pages, want %v in 2", ids, pages, want)
	}
	if vms[0].Properties.InstanceView != nil {
		t.Fatal("a plain list shows instance views")
	}
	withStatus, _, err := c.allVMs(t, &armcompute.VirtualMachinesClientListAllOptions{StatusOnly: new("true")})
	if err != nil || len(withStatus) != 2 || withStatus[0].Properties.InstanceView == nil || len(withStatus[0].Properties.InstanceView.Statuses) == 0 {
		t.Fatalf("statusOnly = %+v, %v", withStatus, err)
	}
	filtered, _, err := c.allVMs(t, &armcompute.VirtualMachinesClientListAllOptions{
		Filter: new("virtualMachineScaleSet/id eq '" + flexible + "'"), Expand: new(armcompute.ExpandTypesForListVMsInstanceView),
	})
	if err != nil || len(filtered) != 1 || *filtered[0].ID != *b.ID || filtered[0].Properties.InstanceView == nil {
		t.Fatalf("VMs of a scale set = %+v, %v", filtered, err)
	}
	for name, opts := range map[string]*armcompute.VirtualMachinesClientListAllOptions{
		"another filter":                {Filter: new("name eq 'vm-a'")},
		"$expand without a filter":      {Expand: new(armcompute.ExpandTypesForListVMsInstanceView)},
		"a statusOnly that is not bool": {StatusOnly: new("yes")},
	} {
		if _, _, err := c.allVMs(t, opts); status(err) != http.StatusBadRequest {
			t.Errorf("%s = %v", name, err)
		}
	}

	c = setup(t, arm.WithPolicy(access.Allow("Microsoft.Compute/virtualMachines/write")))
	if _, _, err := c.allVMs(t, nil); code(err) != "AuthorizationFailed" || !strings.Contains(err.Error(), "Microsoft.Compute/virtualMachines/read") {
		t.Fatalf("listing without the read action = %v", err)
	}
}

// attachToInstance appends the disk at lun to a scale set VM's data disks, as
// a disk attach does: a get, then an update of the storage profile alone.
func (c *clients) attachToInstance(t *testing.T, set, instance string, disk *armcompute.DataDisk) error {
	t.Helper()
	vm, err := c.setVMs.Get(t.Context(), group, set, instance, nil)
	if err != nil {
		t.Fatal(err)
	}
	vm.Properties.StorageProfile.DataDisks = append(vm.Properties.StorageProfile.DataDisks, disk)
	return c.updateInstanceDisks(t, set, instance, vm.Properties.StorageProfile)
}

func (c *clients) updateInstanceDisks(t *testing.T, set, instance string, sp *armcompute.StorageProfile) error {
	t.Helper()
	p, err := c.setVMs.BeginUpdate(t.Context(), group, set, instance, armcompute.VirtualMachineScaleSetVM{
		Properties: &armcompute.VirtualMachineScaleSetVMProperties{StorageProfile: sp},
	}, nil)
	_, err = wait(t, p, err)
	return err
}

func instanceDisks(vm armcompute.VirtualMachineScaleSetVM) []string {
	var out []string
	for _, d := range vm.Properties.StorageProfile.DataDisks {
		out = append(out, string(*d.CreateOption)+" "+*d.ManagedDisk.ID)
	}
	return out
}

func TestScaleSetVMDataDisks(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	c.createGroup(t, dataGroup, nil)
	set := c.createScaleSet(t, "set", 2)
	first := c.dataDisk(t, "first")
	second := c.dataDisk(t, "second")
	vm0 := *set.ID + "/virtualMachines/0"

	got, err := c.setVMs.Get(t.Context(), group, "set", "0", nil)
	if err != nil || got.Properties.StorageProfile.DataDisks == nil || len(got.Properties.StorageProfile.DataDisks) != 0 {
		t.Fatalf("a new scale set VM's data disks = %+v, %v", got.Properties.StorageProfile, err)
	}
	disk := attach(0, first)
	disk.Name, disk.DeleteOption = new("first"), new(armcompute.DiskDeleteOptionTypesDelete)
	if err := c.attachToInstance(t, "set", "0", disk); err != nil {
		t.Fatal(err)
	}
	got, err = c.setVMs.Get(t.Context(), group, "set", "0", nil)
	if err != nil || !slices.Equal(instanceDisks(got.VirtualMachineScaleSetVM), []string{"Attach " + first}) ||
		*got.Properties.StorageProfile.DataDisks[0].Lun != 0 || *got.Properties.ProvisioningState != "Succeeded" {
		t.Fatalf("the scale set VM after the attach = %+v, %v", got.Properties.StorageProfile, err)
	}
	if listed := c.listScaleSetVMs(t, "set", false); !slices.Equal(instanceDisks(*listed[0]), []string{"Attach " + first}) || len(listed[1].Properties.StorageProfile.DataDisks) != 0 {
		t.Fatalf("listed scale set VMs' data disks = %v, %v", instanceDisks(*listed[0]), instanceDisks(*listed[1]))
	}
	d, err := c.disks.Get(t.Context(), dataGroup, "first", nil)
	if err != nil || d.ManagedBy == nil || *d.ManagedBy != vm0 || *d.Properties.DiskState != armcompute.DiskStateAttached {
		t.Fatalf("the attached disk = %+v, %v", d.Disk, err)
	}

	if err := c.attachToInstance(t, "set", "0", attach(0, second)); code(err) != "InvalidParameter" || !strings.Contains(err.Error(), "LUN 0") {
		t.Fatalf("a LUN used twice = %v", err)
	}
	if err := c.attachToInstance(t, "set", "1", attach(0, first)); code(err) != "OperationNotAllowed" || status(err) != http.StatusConflict {
		t.Fatalf("a disk another scale set VM holds = %v", err)
	}
	missing := strings.Replace(first, "/first", "/nope", 1)
	if err := c.attachToInstance(t, "set", "1", attach(0, missing)); code(err) != "NotFound" || status(err) != http.StatusNotFound {
		t.Fatalf("a disk that does not exist = %v", err)
	}
	fp, err := c.disks.BeginCreateOrUpdate(t.Context(), dataGroup, "far", diskBody("westus", 16), nil)
	far, err := wait(t, fp, err)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.attachToInstance(t, "set", "1", attach(0, *far.ID)); code(err) != "InvalidParameter" {
		t.Fatalf("a disk in another location = %v", err)
	}
	vm := c.createVM(t, "vm", c.createNIC(t, group, "nic", nil))
	if _, err := c.updateDisks(t, *vm.Name, []*armcompute.DataDisk{attach(0, first)}); code(err) != "OperationNotAllowed" {
		t.Fatalf("a VM attaching a disk a scale set VM holds = %v", err)
	}
	dp, err := c.disks.BeginDelete(t.Context(), dataGroup, "first", nil)
	if _, err = wait(t, dp, err); code(err) != "OperationNotAllowed" {
		t.Fatalf("deleting an attached disk = %v", err)
	}
	if _, err := c.setVMs.BeginUpdate(t.Context(), group, "set", "0", armcompute.VirtualMachineScaleSetVM{
		Properties: &armcompute.VirtualMachineScaleSetVMProperties{HardwareProfile: &armcompute.HardwareProfile{VMSize: new(armcompute.VirtualMachineSizeTypes("Standard_D4s_v5"))}},
	}, nil); status(err) != http.StatusBadRequest {
		t.Fatalf("an update the server does not model = %v", err)
	}
	if _, err := c.setVMs.BeginUpdate(t.Context(), group, "set", "7", armcompute.VirtualMachineScaleSetVM{}, nil); status(err) != http.StatusNotFound {
		t.Fatalf("updating a scale set VM that does not exist = %v", err)
	}

	if err := c.updateInstanceDisks(t, "set", "0", &armcompute.StorageProfile{DataDisks: []*armcompute.DataDisk{}}); err != nil {
		t.Fatal(err)
	}
	if h := c.holder(t, first); h != "" {
		t.Fatalf("a detached disk is held by %s", h)
	}
	if err := c.attachToInstance(t, "set", "1", attach(0, first)); err != nil {
		t.Fatalf("attaching the detached disk elsewhere = %v", err)
	}
}

func TestScaleSetVMDataDisksOutliveOrGoWithTheirVM(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	c.createGroup(t, dataGroup, nil)
	c.createScaleSet(t, "set", 2)
	kept, doomed := c.dataDisk(t, "kept"), c.dataDisk(t, "doomed")
	gone := attach(1, doomed)
	gone.DeleteOption = new(armcompute.DiskDeleteOptionTypesDelete)
	if err := c.attachToInstance(t, "set", "0", attach(0, kept)); err != nil {
		t.Fatal(err)
	}
	if err := c.attachToInstance(t, "set", "0", gone); err != nil {
		t.Fatal(err)
	}
	p, err := c.sets.BeginDeleteInstances(t.Context(), group, "set", armcompute.VirtualMachineScaleSetVMInstanceRequiredIDs{InstanceIDs: []*string{new("0")}}, nil)
	if _, err = wait(t, p, err); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range c.server.Disks() {
		ids = append(ids, d.ID+" "+d.VirtualMachine)
	}
	if want := []string{kept + " "}; !slices.Equal(ids, want) {
		t.Fatalf("disks after their scale set VM's delete = %v, want %v", ids, want)
	}
}

func TestScaleSetVMUpdateIsLongRunning(t *testing.T) {
	c := setup(t, arm.WithSettleAfter(1))
	c.createGroup(t, group, nil)
	c.createGroup(t, dataGroup, nil)
	c.createScaleSet(t, "set", 1)
	first := c.dataDisk(t, "first")
	vm, err := c.setVMs.Get(t.Context(), group, "set", "0", nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.setVMs.BeginUpdate(t.Context(), group, "set", "0", armcompute.VirtualMachineScaleSetVM{
		Properties: &armcompute.VirtualMachineScaleSetVMProperties{StorageProfile: &armcompute.StorageProfile{
			OSDisk: vm.Properties.StorageProfile.OSDisk, DataDisks: []*armcompute.DataDisk{attach(0, first)},
		}},
	}, nil)
	if err != nil || p.Done() {
		t.Fatalf("begin update = %v", err)
	}
	if got, err := c.setVMs.Get(t.Context(), group, "set", "0", nil); err != nil || *got.Properties.ProvisioningState != "Updating" {
		t.Fatalf("a scale set VM being updated = %+v, %v", got.Properties, err)
	}
	if _, err := p.PollUntilDone(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if got, err := c.setVMs.Get(t.Context(), group, "set", "0", nil); err != nil || *got.Properties.ProvisioningState != "Succeeded" || len(got.Properties.StorageProfile.DataDisks) != 1 {
		t.Fatalf("the updated scale set VM = %+v, %v", got.Properties, err)
	}
	renamed := *vm.Properties.StorageProfile.OSDisk
	renamed.Name = new("other")
	if err := c.updateInstanceDisks(t, "set", "0", &armcompute.StorageProfile{OSDisk: &renamed}); code(err) != "PropertyChangeNotAllowed" {
		t.Fatalf("renaming the OS disk = %v", err)
	}
}

func TestScaleSetVMUpdateFaultsAndActions(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: instanceWrite, Nth: 1, Fault: fault.FailOperation(http.StatusConflict)})
	c := setup(t, arm.WithFaults(faults))
	c.createGroup(t, group, nil)
	c.createGroup(t, dataGroup, nil)
	c.createScaleSet(t, "set", 1)
	first := c.dataDisk(t, "first")
	if err := c.attachToInstance(t, "set", "0", attach(0, first)); code(err) != "Conflict" {
		t.Fatalf("a failed update = %v", err)
	}
	if h := c.holder(t, first); h != "" {
		t.Fatalf("a failed update attached the disk to %s", h)
	}
	if err := c.attachToInstance(t, "set", "0", attach(0, first)); err != nil {
		t.Fatalf("the update again = %v", err)
	}

	c = setup(t, arm.WithPolicy(access.Allow(
		"Microsoft.Resources/subscriptions/resourceGroups/write", "Microsoft.Compute/virtualMachineScaleSets/write",
		"Microsoft.Compute/virtualMachineScaleSets/virtualMachines/read", "Microsoft.Compute/disks/write",
		"Microsoft.Network/virtualNetworks/subnets/join/action",
	)))
	c.createGroup(t, group, nil)
	c.createGroup(t, dataGroup, nil)
	c.createScaleSet(t, "set", 1)
	first = c.dataDisk(t, "first")
	if err := c.attachToInstance(t, "set", "0", attach(0, first)); code(err) != "AuthorizationFailed" || !strings.Contains(err.Error(), instanceWrite) {
		t.Fatalf("an update without %s = %v", instanceWrite, err)
	}
}
