package arm_test

import (
	"strings"
	"testing"

	"github.com/parallelworks/squall/azure/arm"
)

func TestMoveRewritesReferencesOutsideResourceBodies(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	c.createGroup(t, dataGroup, nil)
	c.createScaleSet(t, "set", 1)
	first := c.dataDisk(t, "first")
	if err := c.attachToInstance(t, "set", "0", attach(0, first)); err != nil {
		t.Fatal(err)
	}
	destination := c.createAccount(t, dataGroup, "costexports")
	if _, err := c.putExport(t, exportBody(*destination.ID)); err != nil {
		t.Fatal(err)
	}
	p, err := c.resources.BeginMoveResources(t.Context(), dataGroup, moveInfo(group, first, *destination.ID), nil)
	if _, err = wait(t, p, err); err != nil {
		t.Fatal(err)
	}
	inGroup := func(id string) string {
		return strings.Replace(id, "/resourceGroups/"+dataGroup+"/", "/resourceGroups/"+group+"/", 1)
	}
	vm, err := c.setVMs.Get(t.Context(), group, "set", "0", nil)
	if err != nil || *vm.Properties.StorageProfile.DataDisks[0].ManagedDisk.ID != inGroup(first) {
		t.Fatalf("the scale set VM's data disk after its move = %+v, %v", vm.Properties.StorageProfile.DataDisks, err)
	}
	if err := c.attachToInstance(t, "set", "0", attach(1, c.dataDisk(t, "second"))); err != nil {
		t.Fatalf("updating the scale set VM after its disk moved = %v", err)
	}
	export, err := c.exports.Get(t.Context(), subscriptionID, exportName, nil)
	if err != nil || *export.Properties.DeliveryInfo.Destination.ResourceID != inGroup(*destination.ID) {
		t.Fatalf("the export's destination after its account moved = %+v, %v", export.Properties, err)
	}
}

func TestMoveBetweenGroupsWhoseNamesChangeLengthInLowerCase(t *testing.T) {
	// U+023A is 2 bytes and lower-cases to 3; the Kelvin sign U+212A is 3 and lower-cases to 1.
	src, dst := "src-"+strings.Repeat(string(rune(0x23a)), 40), "dst-"+string(rune(0x212a))
	c := setup(t)
	c.createGroup(t, src, nil)
	c.createGroup(t, dst, nil)
	dp, err := c.disks.BeginCreateOrUpdate(t.Context(), src, "data", diskBody(location, 10), nil)
	if _, err = wait(t, dp, err); err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{src, dst}, {dst, src}} {
		from, to := step[0], step[1]
		id := groupResourceID(from) + "/providers/Microsoft.Compute/disks/data"
		p, err := c.resources.BeginMoveResources(t.Context(), from, moveInfo(to, id), nil)
		if _, err = wait(t, p, err); err != nil {
			t.Fatalf("moving the disk from %s to %s = %v", from, to, err)
		}
		got, err := c.disks.Get(t.Context(), to, "data", nil)
		if want := groupResourceID(to) + "/providers/Microsoft.Compute/disks/data"; err != nil || *got.ID != want {
			t.Fatalf("the disk in %s = %v, %v; want %s", to, got.ID, err, want)
		}
	}
}

func TestMoveValidationFailsOnceItsTargetIsGone(t *testing.T) {
	c := setup(t, arm.WithSettleAfter(1))
	c.createGroup(t, group, nil)
	c.createGroup(t, target, nil)
	pip := c.createPIP(t, "pip")
	vp, err := c.resources.BeginValidateMoveResources(t.Context(), group, moveInfo(target, *pip.ID), nil)
	if err != nil || vp.Done() {
		t.Fatalf("begin validation = %v", err)
	}
	dp, err := c.groups.BeginDelete(t.Context(), target, nil)
	if _, err = wait(t, dp, err); err != nil {
		t.Fatalf("deleting the target group during the validation = %v", err)
	}
	if _, err := vp.PollUntilDone(t.Context(), nil); code(err) != "ResourceGroupNotFound" {
		t.Fatalf("a validation whose target is gone = %v", err)
	}
}
