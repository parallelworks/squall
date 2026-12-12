package arm_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"

	"github.com/parallelworks/squall/azure/arm"
)

var blockDeletion = arm.PolicyModify{
	ResourceType: "Microsoft.Compute/galleries/images/versions",
	Field:        "properties.safetyProfile.blockDeletionBeforeEndOfLife",
	Value:        true,
}

// putVersion creates a gallery, image definition and disk, then the image
// version 1.0.0 made from the disk, deletable before an end of life of eol.
func (c *clients) putVersion(t *testing.T, eol time.Time) armcompute.GalleryImageVersion {
	t.Helper()
	gp, err := c.galleries.BeginCreateOrUpdate(t.Context(), group, "gallery", armcompute.Gallery{Location: new(location)}, nil)
	if _, err = wait(t, gp, err); err != nil {
		t.Fatal(err)
	}
	ip, err := c.images.BeginCreateOrUpdate(t.Context(), group, "gallery", "image", imageBody(armcompute.OperatingSystemTypesLinux), nil)
	if _, err = wait(t, ip, err); err != nil {
		t.Fatal(err)
	}
	if _, err := c.putDisk(t, "disk", diskBody(location, 10)); err != nil {
		t.Fatal(err)
	}
	body := versionBody(computePrefix + "disks/disk")
	body.Properties.SafetyProfile = &armcompute.GalleryImageVersionSafetyProfile{BlockDeletionBeforeEndOfLife: new(false)}
	body.Properties.PublishingProfile.EndOfLifeDate = new(eol)
	vp, err := c.versions.BeginCreateOrUpdate(t.Context(), group, "gallery", "image", "1.0.0", body, nil)
	res, err := wait(t, vp, err)
	if err != nil {
		t.Fatal(err)
	}
	return res.GalleryImageVersion
}

func (c *clients) versionBlocked(t *testing.T) bool {
	t.Helper()
	got, err := c.versions.Get(t.Context(), group, "gallery", "image", "1.0.0", nil)
	if err != nil {
		t.Fatal(err)
	}
	return *got.Properties.SafetyProfile.BlockDeletionBeforeEndOfLife
}

func TestPolicyModifyKeepsAnImageVersionFromBeingDeleted(t *testing.T) {
	c := setup(t, arm.WithPolicyModify(blockDeletion))
	c.createGroup(t, group, nil)
	created := c.putVersion(t, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC))
	if !*created.Properties.SafetyProfile.BlockDeletionBeforeEndOfLife || !c.versionBlocked(t) {
		t.Fatal("a create that asks for no block is not blocked")
	}
	up, err := c.versions.BeginUpdate(t.Context(), group, "gallery", "image", "1.0.0", armcompute.GalleryImageVersionUpdate{
		Properties: &armcompute.GalleryImageVersionProperties{
			SafetyProfile: &armcompute.GalleryImageVersionSafetyProfile{BlockDeletionBeforeEndOfLife: new(false)},
		},
	}, nil)
	if _, err = wait(t, up, err); err != nil {
		t.Fatalf("an update the assignment overrides = %v", err)
	}
	if !c.versionBlocked(t) {
		t.Fatal("an update lifted the block the assignment sets")
	}
	tagged, err := c.versions.BeginUpdate(t.Context(), group, "gallery", "image", "1.0.0", armcompute.GalleryImageVersionUpdate{
		Tags: map[string]*string{"k": new("v")},
	}, nil)
	if _, err = wait(t, tagged, err); err != nil || !c.versionBlocked(t) {
		t.Fatalf("an update without a safety profile = %v, blocked %v", err, c.versionBlocked(t))
	}
	dp, err := c.versions.BeginDelete(t.Context(), group, "gallery", "image", "1.0.0", nil)
	if _, err = wait(t, dp, err); code(err) != "OperationNotAllowed" || status(err) != http.StatusConflict {
		t.Fatalf("deleting the blocked version = %v", err)
	}
	gp, err := c.groups.BeginDelete(t.Context(), group, nil)
	_, err = wait(t, gp, err)
	if code(err) != "ResourceGroupDeletionBlocked" || !strings.Contains(err.Error(), "OperationNotAllowed") ||
		!strings.Contains(err.Error(), "versions/1.0.0") {
		t.Fatalf("deleting the group = %v", err)
	}
	if _, err := c.versions.Get(t.Context(), group, "gallery", "image", "1.0.0", nil); err != nil {
		t.Fatalf("the version after its group's delete = %v", err)
	}
}

func TestImageVersionDeletionBlockEndsAtEndOfLife(t *testing.T) {
	c := setup(t, arm.WithPolicyModify(blockDeletion))
	c.createGroup(t, group, nil)
	c.putVersion(t, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	if !c.versionBlocked(t) {
		t.Fatal("the version is not blocked")
	}
	dp, err := c.versions.BeginDelete(t.Context(), group, "gallery", "image", "1.0.0", nil)
	if _, err = wait(t, dp, err); err != nil {
		t.Fatalf("deleting a blocked version past its end of life = %v", err)
	}
}

func TestImageVersionDeletableWithoutTheAssignment(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	c.putVersion(t, time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC))
	if c.versionBlocked(t) {
		t.Fatal("a version that asks for no block is blocked")
	}
	gp, err := c.groups.BeginDelete(t.Context(), group, nil)
	if _, err = wait(t, gp, err); err != nil {
		t.Fatalf("deleting the group = %v", err)
	}
}

func TestPolicyModifyTagKeepsOtherTagsThroughAPatch(t *testing.T) {
	c := setup(t, arm.WithPolicyModify(arm.PolicyModify{
		ResourceType: "Microsoft.Compute/virtualMachines", Field: "tags.costCenter", Value: "cc-1",
	}))
	c.createGroup(t, group, nil)
	vm := c.createVM(t, "vm", c.createNIC(t, group, "nic", nil))
	tags := func() map[string]string {
		t.Helper()
		got, err := c.vms.Get(t.Context(), group, "vm", nil)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for k, v := range got.Tags {
			out[k] = *v
		}
		return out
	}
	if got := tags(); len(got) != 2 || got["session"] != "s" || got["costCenter"] != "cc-1" || *vm.Tags["costCenter"] != "cc-1" {
		t.Fatalf("tags after the create = %v", got)
	}
	if _, err := c.updateDisks(t, "vm", nil); err != nil {
		t.Fatal(err)
	}
	if got := tags(); len(got) != 2 || got["session"] != "s" || got["costCenter"] != "cc-1" {
		t.Fatalf("tags after a PATCH of properties alone = %v", got)
	}
	p, err := c.vms.BeginUpdate(t.Context(), group, "vm", armcompute.VirtualMachineUpdate{
		Tags: map[string]*string{"owner": new("a"), "CostCenter": new("old")},
	}, nil)
	if _, err = wait(t, p, err); err != nil {
		t.Fatal(err)
	}
	if got := tags(); len(got) != 2 || got["owner"] != "a" || got["CostCenter"] != "cc-1" {
		t.Fatalf("tags after a PATCH that sets tags = %v", got)
	}
}

func TestPolicyModifySetsATag(t *testing.T) {
	c := setup(t, arm.WithPolicyModify(arm.PolicyModify{
		ResourceType: "Microsoft.Network/publicIPAddresses", Field: "tags.costCenter", Value: "cc-1",
	}))
	c.createGroup(t, group, nil)
	pip := c.createPIP(t, "pip")
	if pip.Tags["costCenter"] == nil || *pip.Tags["costCenter"] != "cc-1" {
		t.Fatalf("tags = %v", pip.Tags)
	}
	nic := c.createNIC(t, group, "nic", nil)
	if _, ok := nic.Tags["costCenter"]; ok {
		t.Fatalf("an assignment on another type tagged the interface: %v", nic.Tags)
	}
}
