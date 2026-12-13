package core_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/parallelworks/squall/access"
	ocicore "github.com/parallelworks/squall/oci/core"
	ociidentity "github.com/parallelworks/squall/oci/identity"
	"github.com/parallelworks/squall/sdktest/internal/ocienv"
)

const noEtagMatch = "The ETag specified in the request does not match the ETag for the resource."

var billing = ociidentity.WithTagNamespace(ociidentity.TagNamespace{Name: "billing", Tags: []string{"cost-center"}})

func blockstorage(t *testing.T, o ocienv.Options) (clients, core.BlockstorageClient) {
	t.Helper()
	c := setup(t, o)
	b := c.e.Blockstorage(t)
	b.SetRegion(ocienv.Region)
	return c, b
}

// tagged is what a resource shows of its tags, and its etag.
type tagged struct {
	etag     *string
	freeform map[string]string
	defined  map[string]map[string]any
}

type tagWriter func(etag *string, freeform map[string]string, defined map[string]map[string]any) (tagged, error)

// retag reads a resource's tags and etag with get and writes them back with
// update under that etag, merged with a freeform and a defined tag, as code
// that tags what it finds does. Writing them again under the same etag
// answers 412 NoEtagMatch, and a defined tag in a namespace the tenancy does
// not have 400.
func retag(t *testing.T, what string, get func() (tagged, error), update tagWriter) {
	t.Helper()
	before, err := get()
	if err != nil || before.etag == nil {
		t.Fatalf("get %s = %+v, %v", what, before, err)
	}
	freeform := map[string]string{"owner": "s-2"}
	maps.Copy(freeform, before.freeform)
	defined := map[string]map[string]any{"billing": {"cost-center": "d-2"}}
	maps.Copy(defined, before.defined)
	after, err := update(before.etag, freeform, defined)
	if err != nil || after.etag == nil || *after.etag == *before.etag || !maps.Equal(after.freeform, freeform) || after.defined["billing"]["cost-center"] != "d-2" {
		t.Fatalf("update %s under its etag = %+v, %v", what, after, err)
	}
	_, err = update(before.etag, freeform, defined)
	if se := serviceError(t, err, http.StatusPreconditionFailed, "NoEtagMatch"); se.GetMessage() != noEtagMatch {
		t.Errorf("update %s under a stale etag says %q", what, se.GetMessage())
	}
	_, err = update(after.etag, nil, map[string]map[string]any{"finance": {"cost-center": "d-3"}})
	serviceError(t, err, http.StatusBadRequest, "RelatedResourceNotAuthorizedOrNotFound")
}

func TestVolumesAndTheirBackupsAreTaggedUnderTheirEtags(t *testing.T) {
	_, blk := blockstorage(t, ocienv.Options{Identity: []ociidentity.Option{billing}, Core: []ocicore.Option{ocicore.WithSettleAfter(1)}})
	ctx := t.Context()
	vol, err := blk.CreateVolume(ctx, core.CreateVolumeRequest{
		CompartmentId: new(ocienv.Compartment), AvailabilityDomain: new(ocienv.AD(1)), DisplayName: new("data"), SizeInGBs: new(int64(50)), FreeformTags: tags,
	})
	if err != nil || vol.LifecycleState != core.VolumeLifecycleStateProvisioning || vol.Etag == nil || *vol.SizeInGBs != 50 || *vol.VpusPerGB != 10 {
		t.Fatalf("create volume = %+v, %v", vol.Volume, err)
	}
	poll(t, "an AVAILABLE volume", func() bool {
		got, err := blk.GetVolume(ctx, core.GetVolumeRequest{VolumeId: vol.Id})
		if err != nil {
			t.Fatalf("get volume: %v", err)
		}
		return got.LifecycleState == core.VolumeLifecycleStateAvailable
	})
	retag(t, "volume", func() (tagged, error) {
		got, err := blk.GetVolume(ctx, core.GetVolumeRequest{VolumeId: vol.Id})
		return tagged{got.Etag, got.FreeformTags, got.DefinedTags}, err
	}, func(etag *string, freeform map[string]string, defined map[string]map[string]any) (tagged, error) {
		got, err := blk.UpdateVolume(ctx, core.UpdateVolumeRequest{
			VolumeId: vol.Id, IfMatch: etag, FreeformTags: freeform, DefinedTags: defined,
		})
		return tagged{got.Etag, got.FreeformTags, got.DefinedTags}, err
	})
	_, err = blk.GetVolume(ctx, core.GetVolumeRequest{VolumeId: new("ocid1.volume.oc1.iad.aaaaaaaanope")})
	serviceError(t, err, http.StatusNotFound, "NotAuthorizedOrNotFound")

	backup, err := blk.CreateVolumeBackup(ctx, core.CreateVolumeBackupRequest{
		VolumeId: vol.Id, DisplayName: new("nightly"), Type: core.CreateVolumeBackupDetailsTypeFull,
	})
	if err != nil || backup.LifecycleState != core.VolumeBackupLifecycleStateRequestReceived || *backup.VolumeId != *vol.Id || backup.Type != core.VolumeBackupTypeFull ||
		!strings.HasPrefix(*backup.Id, "ocid1.volumebackup.") || *backup.CompartmentId != ocienv.Compartment {
		t.Fatalf("create volume backup = %+v, %v", backup.VolumeBackup, err)
	}
	poll(t, "an AVAILABLE volume backup", func() bool {
		got, err := blk.GetVolumeBackup(ctx, core.GetVolumeBackupRequest{VolumeBackupId: backup.Id})
		if err != nil {
			t.Fatalf("get volume backup: %v", err)
		}
		return got.LifecycleState == core.VolumeBackupLifecycleStateAvailable
	})
	retag(t, "volume backup", func() (tagged, error) {
		got, err := blk.GetVolumeBackup(ctx, core.GetVolumeBackupRequest{VolumeBackupId: backup.Id})
		return tagged{got.Etag, got.FreeformTags, got.DefinedTags}, err
	}, func(etag *string, freeform map[string]string, defined map[string]map[string]any) (tagged, error) {
		got, err := blk.UpdateVolumeBackup(ctx, core.UpdateVolumeBackupRequest{
			VolumeBackupId: backup.Id, IfMatch: etag, FreeformTags: freeform, DefinedTags: defined,
		})
		return tagged{got.Etag, got.FreeformTags, got.DefinedTags}, err
	})

	vols, err := blk.ListVolumes(ctx, core.ListVolumesRequest{CompartmentId: new(ocienv.Compartment), AvailabilityDomain: new(ocienv.AD(1))})
	if err != nil || len(vols.Items) != 1 || vols.Items[0].FreeformTags["owner"] != "s-2" {
		t.Errorf("list volumes = %+v, %v", vols.Items, err)
	}
	backups, err := blk.ListVolumeBackups(ctx, core.ListVolumeBackupsRequest{CompartmentId: new(ocienv.Compartment), VolumeId: vol.Id})
	if err != nil || len(backups.Items) != 1 || *backups.Items[0].Id != *backup.Id {
		t.Errorf("list volume backups = %+v, %v", backups.Items, err)
	}
	if _, err := blk.DeleteVolume(ctx, core.DeleteVolumeRequest{VolumeId: vol.Id}); err != nil {
		t.Fatalf("delete volume: %v", err)
	}
	poll(t, "a TERMINATED volume", func() bool {
		got, err := blk.GetVolume(ctx, core.GetVolumeRequest{VolumeId: vol.Id})
		if err != nil {
			t.Fatalf("get volume: %v", err)
		}
		return got.LifecycleState == core.VolumeLifecycleStateTerminated
	})
	if _, err := blk.DeleteVolumeBackup(ctx, core.DeleteVolumeBackupRequest{VolumeBackupId: backup.Id}); err != nil {
		t.Errorf("delete the backup of a deleted volume: %v", err)
	}
}

func TestABootVolumeComesWithItsInstance(t *testing.T) {
	c, blk := blockstorage(t, ocienv.Options{Identity: []ociidentity.Option{billing}, Core: []ocicore.Option{ocicore.WithSettleAfter(1)}})
	ctx := t.Context()
	b := buildNetwork(t, c, "net1", "10.0.0.0/16", nil)
	c.e.Core.Settle()
	inst, err := launch(t, c, *b.subnets[0].Id, "node-1")
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	bvs, err := blk.ListBootVolumes(ctx, core.ListBootVolumesRequest{CompartmentId: new(ocienv.Compartment), AvailabilityDomain: inst.AvailabilityDomain})
	if err != nil || len(bvs.Items) != 1 {
		t.Fatalf("list boot volumes = %+v, %v", bvs.Items, err)
	}
	bv := bvs.Items[0]
	if !strings.HasPrefix(*bv.Id, "ocid1.bootvolume.") || *bv.DisplayName != "node-1 (Boot Volume)" || *bv.SizeInGBs != 100 || *bv.ImageId != ocienv.ImageID || *bv.CompartmentId != ocienv.Compartment {
		t.Fatalf("boot volume = %+v", bv)
	}
	poll(t, "an AVAILABLE boot volume", func() bool {
		got, err := blk.GetBootVolume(ctx, core.GetBootVolumeRequest{BootVolumeId: bv.Id})
		if err != nil {
			t.Fatalf("get boot volume: %v", err)
		}
		return got.LifecycleState == core.BootVolumeLifecycleStateAvailable
	})
	retag(t, "boot volume", func() (tagged, error) {
		got, err := blk.GetBootVolume(ctx, core.GetBootVolumeRequest{BootVolumeId: bv.Id})
		return tagged{got.Etag, got.FreeformTags, got.DefinedTags}, err
	}, func(etag *string, freeform map[string]string, defined map[string]map[string]any) (tagged, error) {
		got, err := blk.UpdateBootVolume(ctx, core.UpdateBootVolumeRequest{
			BootVolumeId: bv.Id, IfMatch: etag, FreeformTags: freeform, DefinedTags: defined,
		})
		return tagged{got.Etag, got.FreeformTags, got.DefinedTags}, err
	})

	backup, err := blk.CreateBootVolumeBackup(ctx, core.CreateBootVolumeBackupRequest{
		BootVolumeId: bv.Id, DisplayName: new("golden"),
	})
	if err != nil || backup.LifecycleState != core.BootVolumeBackupLifecycleStateRequestReceived || *backup.BootVolumeId != *bv.Id ||
		backup.Type != core.BootVolumeBackupTypeIncremental || !strings.HasPrefix(*backup.Id, "ocid1.bootvolumebackup.") {
		t.Fatalf("create boot volume backup = %+v, %v", backup.BootVolumeBackup, err)
	}
	poll(t, "an AVAILABLE boot volume backup", func() bool {
		got, err := blk.GetBootVolumeBackup(ctx, core.GetBootVolumeBackupRequest{BootVolumeBackupId: backup.Id})
		if err != nil {
			t.Fatalf("get boot volume backup: %v", err)
		}
		return got.LifecycleState == core.BootVolumeBackupLifecycleStateAvailable
	})
	retag(t, "boot volume backup", func() (tagged, error) {
		got, err := blk.GetBootVolumeBackup(ctx, core.GetBootVolumeBackupRequest{BootVolumeBackupId: backup.Id})
		return tagged{got.Etag, got.FreeformTags, got.DefinedTags}, err
	}, func(etag *string, freeform map[string]string, defined map[string]map[string]any) (tagged, error) {
		got, err := blk.UpdateBootVolumeBackup(ctx, core.UpdateBootVolumeBackupRequest{
			BootVolumeBackupId: backup.Id, IfMatch: etag, FreeformTags: freeform, DefinedTags: defined,
		})
		return tagged{got.Etag, got.FreeformTags, got.DefinedTags}, err
	})
	backups, err := blk.ListBootVolumeBackups(ctx, core.ListBootVolumeBackupsRequest{CompartmentId: new(ocienv.Compartment), BootVolumeId: bv.Id})
	if err != nil || len(backups.Items) != 1 || backups.Items[0].FreeformTags["owner"] != "s-2" {
		t.Errorf("list boot volume backups = %+v, %v", backups.Items, err)
	}

	_, err = blk.DeleteBootVolume(ctx, core.DeleteBootVolumeRequest{BootVolumeId: bv.Id})
	serviceError(t, err, http.StatusConflict, "Conflict")
	if _, err := c.compute.TerminateInstance(ctx, core.TerminateInstanceRequest{InstanceId: inst.Id, PreserveBootVolume: new(true)}); err != nil {
		t.Fatalf("terminate: %v", err)
	}
	poll(t, "TERMINATED", func() bool { return state(t, c, *inst.Id) == core.InstanceLifecycleStateTerminated })
	kept, err := blk.GetBootVolume(ctx, core.GetBootVolumeRequest{BootVolumeId: bv.Id})
	if err != nil || kept.LifecycleState != core.BootVolumeLifecycleStateAvailable {
		t.Fatalf("a preserved boot volume = %+v, %v", kept.BootVolume, err)
	}
	if _, err := blk.DeleteBootVolume(ctx, core.DeleteBootVolumeRequest{BootVolumeId: bv.Id, IfMatch: kept.Etag}); err != nil {
		t.Fatalf("delete the preserved boot volume: %v", err)
	}

	other, err := launch(t, c, *b.subnets[0].Id, "node-2")
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if _, err := c.compute.TerminateInstance(ctx, core.TerminateInstanceRequest{InstanceId: other.Id}); err != nil {
		t.Fatalf("terminate: %v", err)
	}
	for _, id := range []string{*bv.Id, bootVolumeOf(t, blk, "node-2")} {
		poll(t, "a TERMINATED boot volume", func() bool {
			got, err := blk.GetBootVolume(ctx, core.GetBootVolumeRequest{BootVolumeId: &id})
			if err != nil {
				t.Fatalf("get boot volume: %v", err)
			}
			return got.LifecycleState == core.BootVolumeLifecycleStateTerminated
		})
	}
}

func bootVolumeOf(t *testing.T, blk core.BlockstorageClient, instance string) string {
	t.Helper()
	bvs, err := blk.ListBootVolumes(t.Context(), core.ListBootVolumesRequest{CompartmentId: new(ocienv.Compartment)})
	if err != nil {
		t.Fatalf("list boot volumes: %v", err)
	}
	for _, bv := range bvs.Items {
		if *bv.DisplayName == instance+" (Boot Volume)" {
			return *bv.Id
		}
	}
	t.Fatalf("no boot volume for %s", instance)
	return ""
}

func TestPolicyNeedsVolumePermissions(t *testing.T) {
	p := access.Allow("VOLUME_CREATE", "VOLUME_INSPECT")
	_, blk := blockstorage(t, ocienv.Options{Core: []ocicore.Option{ocicore.WithPolicy(p)}})
	ctx := t.Context()
	vol, err := blk.CreateVolume(ctx, core.CreateVolumeRequest{
		CompartmentId: new(ocienv.Compartment), AvailabilityDomain: new(ocienv.AD(1)),
	})
	if err != nil {
		t.Fatalf("create volume: %v", err)
	}
	got, err := blk.GetVolume(ctx, core.GetVolumeRequest{VolumeId: vol.Id})
	if err != nil {
		t.Fatalf("get volume: %v", err)
	}
	_, err = blk.UpdateVolume(ctx, core.UpdateVolumeRequest{VolumeId: vol.Id, IfMatch: got.Etag, FreeformTags: tags})
	serviceError(t, err, http.StatusNotFound, "NotAuthorizedOrNotFound")
	_, err = blk.CreateVolumeBackup(ctx, core.CreateVolumeBackupRequest{VolumeId: vol.Id})
	serviceError(t, err, http.StatusNotFound, "NotAuthorizedOrNotFound")
	var missing []string
	for _, d := range p.Denials() {
		missing = append(missing, d.Missing...)
	}
	if !slices.Equal(missing, []string{"VOLUME_UPDATE", "VOLUME_BACKUP_CREATE", "VOLUME_WRITE"}) {
		t.Errorf("missing = %v", missing)
	}
}
