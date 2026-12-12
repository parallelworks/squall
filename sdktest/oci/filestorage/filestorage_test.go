package filestorage_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/core"
	"github.com/oracle/oci-go-sdk/v65/filestorage"
	"github.com/oracle/oci-go-sdk/v65/identity"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	ocifilestorage "github.com/parallelworks/squall/oci/filestorage"
	"github.com/parallelworks/squall/sdktest/internal/ocienv"
)

type clients struct {
	e       *ocienv.Env
	files   filestorage.FileStorageClient
	network core.VirtualNetworkClient
	ids     identity.IdentityClient
}

func setup(t *testing.T, opts ...ocifilestorage.Option) clients {
	t.Helper()
	e := ocienv.Start(t, ocienv.Options{FileStorage: append([]ocifilestorage.Option{ocifilestorage.WithSettleAfter(2)}, opts...)})
	c := clients{e: e, files: e.FileStorageClient(t), network: e.Network(t), ids: e.IdentityClient(t)}
	c.files.SetRegion(ocienv.Region)
	c.network.SetRegion(ocienv.Region)
	c.ids.SetRegion(ocienv.Region)
	return c
}

func serviceError(t *testing.T, err error, status int, code string) common.ServiceError {
	t.Helper()
	se, ok := common.IsServiceError(err)
	if !ok || se.GetHTTPStatusCode() != status || se.GetCode() != code {
		t.Fatalf("err = %v, want %d %s", err, status, code)
	}
	return se
}

func isNotFound(err error) bool {
	se, ok := common.IsServiceError(err)
	return ok && se.GetHTTPStatusCode() == http.StatusNotFound
}

func poll(t *testing.T, what string, done func() bool) {
	t.Helper()
	for range 20 {
		if done() {
			return
		}
	}
	t.Fatalf("%s never happened", what)
}

// subnet makes a VCN with a subnet, in ad if it is set, and returns the
// subnet's OCID.
func subnet(t *testing.T, c clients, ad string) string {
	t.Helper()
	vcn, err := c.network.CreateVcn(t.Context(), core.CreateVcnRequest{CompartmentId: new(ocienv.Compartment), CidrBlocks: []string{"10.0.0.0/16"}})
	if err != nil {
		t.Fatalf("create vcn: %v", err)
	}
	req := core.CreateSubnetRequest{CompartmentId: new(ocienv.Compartment), VcnId: vcn.Id, CidrBlock: new("10.0.4.0/24")}
	if ad != "" {
		req.AvailabilityDomain = &ad
	}
	sn, err := c.network.CreateSubnet(t.Context(), req)
	if err != nil {
		t.Fatalf("create subnet: %v", err)
	}
	return *sn.Id
}

// provisioner provisions file systems as a provisioning service does: a file
// system per session, a mount target shared per availability domain and
// subnet, and an export of the file system on it.
type provisioner struct {
	c      clients
	ad     string
	subnet string
}

func (p provisioner) fileSystemFor(t *testing.T, session string, ads []string) *filestorage.FileSystemSummary {
	t.Helper()
	for _, ad := range ads {
		req := filestorage.ListFileSystemsRequest{CompartmentId: new(ocienv.Compartment), AvailabilityDomain: &ad, Limit: new(1)}
		for {
			resp, err := p.c.files.ListFileSystems(t.Context(), req)
			if err != nil {
				t.Fatalf("list file systems: %v", err)
			}
			for i, fs := range resp.Items {
				if fs.LifecycleState != filestorage.FileSystemSummaryLifecycleStateDeleted && fs.LifecycleState != filestorage.FileSystemSummaryLifecycleStateDeleting &&
					fs.FreeformTags["session-id"] == session {
					return &resp.Items[i]
				}
			}
			if resp.OpcNextPage == nil {
				break
			}
			req.Page = resp.OpcNextPage
		}
	}
	return nil
}

func (p provisioner) provision(t *testing.T, session string) (fs, mt, ip, export string) {
	t.Helper()
	ctx := t.Context()
	if p.fileSystemFor(t, session, []string{p.ad}) != nil {
		t.Fatalf("session %s already has a file system", session)
	}
	created, err := p.c.files.CreateFileSystem(ctx, filestorage.CreateFileSystemRequest{
		AvailabilityDomain: &p.ad, CompartmentId: new(ocienv.Compartment), DisplayName: new(session), FreeformTags: map[string]string{"session-id": session},
	})
	if err != nil || created.LifecycleState != filestorage.FileSystemLifecycleStateCreating {
		t.Fatalf("create file system = %+v, %v", created.FileSystem, err)
	}
	fs = *created.Id
	poll(t, "file system ACTIVE", func() bool {
		got, err := p.c.files.GetFileSystem(ctx, filestorage.GetFileSystemRequest{FileSystemId: &fs})
		if err != nil {
			t.Fatalf("get file system: %v", err)
		}
		return got.LifecycleState == filestorage.FileSystemLifecycleStateActive
	})

	mts, err := p.c.files.ListMountTargets(ctx, filestorage.ListMountTargetsRequest{CompartmentId: new(ocienv.Compartment), AvailabilityDomain: &p.ad})
	if err != nil {
		t.Fatalf("list mount targets: %v", err)
	}
	for _, m := range mts.Items {
		if m.LifecycleState == filestorage.MountTargetSummaryLifecycleStateActive && *m.SubnetId == p.subnet && m.FreeformTags["shared"] == "true" {
			mt = *m.Id
		}
	}
	if mt == "" {
		resp, err := p.c.files.CreateMountTarget(ctx, filestorage.CreateMountTargetRequest{
			AvailabilityDomain: &p.ad, CompartmentId: new(ocienv.Compartment), SubnetId: &p.subnet, DisplayName: new("shared-mt"),
			FreeformTags: map[string]string{"shared": "true"},
		})
		if err != nil {
			t.Fatalf("create mount target: %v", err)
		}
		mt = *resp.Id
	}
	var target filestorage.MountTarget
	poll(t, "mount target ACTIVE", func() bool {
		got, err := p.c.files.GetMountTarget(ctx, filestorage.GetMountTargetRequest{MountTargetId: &mt})
		if err != nil {
			t.Fatalf("get mount target: %v", err)
		}
		target = got.MountTarget
		return got.LifecycleState == filestorage.MountTargetLifecycleStateActive
	})
	if target.ExportSetId == nil || len(target.PrivateIpIds) != 1 {
		t.Fatalf("mount target = %+v", target)
	}
	addr, err := p.c.network.GetPrivateIp(ctx, core.GetPrivateIpRequest{PrivateIpId: &target.PrivateIpIds[0]})
	if err != nil {
		t.Fatalf("get private IP: %v", err)
	}
	ip = *addr.IpAddress

	resp, err := p.c.files.CreateExport(ctx, filestorage.CreateExportRequest{
		ExportSetId: target.ExportSetId, FileSystemId: &fs, Path: new("/" + session),
		ExportOptions: []filestorage.ClientOptions{{
			Source: new("10.0.0.0/16"), Access: filestorage.ClientOptionsAccessWrite, IdentitySquash: filestorage.ClientOptionsIdentitySquashNone,
		}},
	})
	if err != nil {
		t.Fatalf("create export: %v", err)
	}
	export = *resp.Id
	if o := resp.ExportOptions[0]; *o.AnonymousUid != 65534 || o.Access != filestorage.ClientOptionsAccessWrite {
		t.Errorf("export options = %+v", o)
	}
	poll(t, "export ACTIVE", func() bool {
		got, err := p.c.files.GetExport(ctx, filestorage.GetExportRequest{ExportId: &export})
		if err != nil {
			t.Fatalf("get export: %v", err)
		}
		return got.LifecycleState == filestorage.ExportLifecycleStateActive
	})
	return fs, mt, ip, export
}

func (p provisioner) remove(t *testing.T, session string) {
	t.Helper()
	ctx := t.Context()
	ads, err := p.c.ids.ListAvailabilityDomains(ctx, identity.ListAvailabilityDomainsRequest{CompartmentId: new(ocienv.Compartment)})
	if err != nil {
		t.Fatalf("list availability domains: %v", err)
	}
	var names []string
	for _, ad := range ads.Items {
		names = append(names, *ad.Name)
	}
	fs := p.fileSystemFor(t, session, names)
	if fs == nil {
		t.Fatalf("no file system for %s", session)
	}
	exports, err := p.c.files.ListExports(ctx, filestorage.ListExportsRequest{CompartmentId: new(ocienv.Compartment), FileSystemId: fs.Id})
	if err != nil || len(exports.Items) == 0 {
		t.Fatalf("list exports = %+v, %v", exports.Items, err)
	}
	set := exports.Items[0].ExportSetId
	exports, err = p.c.files.ListExports(ctx, filestorage.ListExportsRequest{CompartmentId: new(ocienv.Compartment), FileSystemId: fs.Id, ExportSetId: set})
	if err != nil {
		t.Fatalf("list exports: %v", err)
	}
	for _, ex := range exports.Items {
		if _, err := p.c.files.DeleteExport(ctx, filestorage.DeleteExportRequest{ExportId: ex.Id}); err != nil {
			t.Fatalf("delete export: %v", err)
		}
		poll(t, "export DELETED", func() bool {
			got, err := p.c.files.GetExport(ctx, filestorage.GetExportRequest{ExportId: ex.Id})
			return isNotFound(err) || (err == nil && got.LifecycleState == filestorage.ExportLifecycleStateDeleted)
		})
	}
	others, err := p.c.files.ListExports(ctx, filestorage.ListExportsRequest{CompartmentId: new(ocienv.Compartment), ExportSetId: set})
	if err != nil {
		t.Fatalf("list the export set's exports: %v", err)
	}
	shared := false
	for _, ex := range others.Items {
		shared = shared || (ex.LifecycleState != filestorage.ExportSummaryLifecycleStateDeleted && ex.LifecycleState != filestorage.ExportSummaryLifecycleStateDeleting)
	}
	if !shared {
		mts, err := p.c.files.ListMountTargets(ctx, filestorage.ListMountTargetsRequest{CompartmentId: new(ocienv.Compartment), AvailabilityDomain: &p.ad, ExportSetId: set})
		if err != nil || len(mts.Items) != 1 {
			t.Fatalf("mount targets of the export set = %+v, %v", mts.Items, err)
		}
		if _, err := p.c.files.DeleteMountTarget(ctx, filestorage.DeleteMountTargetRequest{MountTargetId: mts.Items[0].Id}); err != nil {
			t.Fatalf("delete mount target: %v", err)
		}
		poll(t, "mount target DELETED", func() bool {
			got, err := p.c.files.GetMountTarget(ctx, filestorage.GetMountTargetRequest{MountTargetId: mts.Items[0].Id})
			return isNotFound(err) || (err == nil && got.LifecycleState == filestorage.MountTargetLifecycleStateDeleted)
		})
	}
	if _, err := p.c.files.DeleteFileSystem(ctx, filestorage.DeleteFileSystemRequest{FileSystemId: fs.Id}); err != nil {
		t.Fatalf("delete file system: %v", err)
	}
	poll(t, "file system DELETED", func() bool {
		got, err := p.c.files.GetFileSystem(ctx, filestorage.GetFileSystemRequest{FileSystemId: fs.Id})
		return isNotFound(err) || (err == nil && got.LifecycleState == filestorage.FileSystemLifecycleStateDeleted)
	})
}

func TestFileSystemsShareAMountTargetUntilTheLastGoes(t *testing.T) {
	c := setup(t)
	p := provisioner{c: c, ad: ocienv.AD(1), subnet: subnet(t, c, "")}
	fs1, mt1, ip1, _ := p.provision(t, "s-1")
	fs2, mt2, ip2, _ := p.provision(t, "s-2")
	if mt1 != mt2 || ip1 != ip2 || ip1 != "10.0.4.2" || fs1 == fs2 {
		t.Fatalf("mount targets %s %s at %s %s for %s %s", mt1, mt2, ip1, ip2, fs1, fs2)
	}
	_, err := c.files.DeleteFileSystem(t.Context(), filestorage.DeleteFileSystemRequest{FileSystemId: &fs1})
	serviceError(t, err, http.StatusConflict, "Conflict")
	_, err = c.network.DeleteSubnet(t.Context(), core.DeleteSubnetRequest{SubnetId: &p.subnet})
	serviceError(t, err, http.StatusConflict, "Conflict")

	p.remove(t, "s-1")
	if got := c.e.FileStorage.MountTargets(); len(got) != 1 || got[0].LifecycleState != "ACTIVE" {
		t.Fatalf("after the first remove: %+v", got)
	}
	p.remove(t, "s-2")
	if got := c.e.FileStorage.MountTargets(); got[0].LifecycleState != "DELETED" {
		t.Fatalf("after the last remove: %+v", got)
	}
	if _, err := c.network.DeleteSubnet(t.Context(), core.DeleteSubnetRequest{SubnetId: &p.subnet}); err != nil {
		t.Errorf("delete the subnet after its mount target: %v", err)
	}
}

func TestAMountTargetNeedsASubnetInItsAvailabilityDomain(t *testing.T) {
	c := setup(t)
	sn := subnet(t, c, ocienv.AD(2))
	_, err := c.files.CreateMountTarget(t.Context(), filestorage.CreateMountTargetRequest{
		AvailabilityDomain: new(ocienv.AD(1)), CompartmentId: new(ocienv.Compartment), SubnetId: &sn,
	})
	serviceError(t, err, http.StatusBadRequest, "InvalidParameter")
	_, err = c.files.CreateMountTarget(t.Context(), filestorage.CreateMountTargetRequest{
		AvailabilityDomain: new(ocienv.AD(2)), CompartmentId: new(ocienv.Compartment), SubnetId: new("ocid1.subnet.oc1.iad.nope"),
	})
	serviceError(t, err, http.StatusBadRequest, "RelatedResourceNotAuthorizedOrNotFound")
}

func TestAMountTargetIsAdoptedByUpdatingItsTags(t *testing.T) {
	c := setup(t)
	sn := subnet(t, c, "")
	created, err := c.files.CreateMountTarget(t.Context(), filestorage.CreateMountTargetRequest{
		AvailabilityDomain: new(ocienv.AD(1)), CompartmentId: new(ocienv.Compartment), SubnetId: &sn, FreeformTags: map[string]string{"organization-id": "o"},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.e.FileStorage.Settle()
	updated, err := c.files.UpdateMountTarget(t.Context(), filestorage.UpdateMountTargetRequest{
		MountTargetId: created.Id, FreeformTags: map[string]string{"organization-id": "o", "shared": "true"},
	})
	if err != nil || updated.FreeformTags["shared"] != "true" || updated.LifecycleState != filestorage.MountTargetLifecycleStateActive {
		t.Fatalf("update = %+v, %v", updated.MountTarget, err)
	}
}

func TestAFailedFileSystemCreateEndsFailed(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "filestorage.fileSystems.create", Fault: fault.FailOperation(http.StatusInternalServerError)})
	c := setup(t, ocifilestorage.WithFaults(faults))
	created, err := c.files.CreateFileSystem(t.Context(), filestorage.CreateFileSystemRequest{
		AvailabilityDomain: new(ocienv.AD(1)), CompartmentId: new(ocienv.Compartment),
	})
	if err != nil {
		t.Fatal(err)
	}
	poll(t, "FAILED", func() bool {
		got, err := c.files.GetFileSystem(t.Context(), filestorage.GetFileSystemRequest{FileSystemId: created.Id})
		return err == nil && got.LifecycleState == filestorage.FileSystemLifecycleStateFailed
	})
}

func TestPolicyNeedsFileStoragePermissions(t *testing.T) {
	p := access.Allow("FILE_SYSTEM_INSPECT")
	c := setup(t, ocifilestorage.WithPolicy(p))
	_, err := c.files.CreateFileSystem(t.Context(), filestorage.CreateFileSystemRequest{
		AvailabilityDomain: new(ocienv.AD(1)), CompartmentId: new(ocienv.Compartment),
	})
	se := serviceError(t, err, http.StatusNotFound, "NotAuthorizedOrNotFound")
	if !strings.Contains(se.GetMessage(), "not found") {
		t.Errorf("message = %q", se.GetMessage())
	}
	if d := p.Denials(); len(d) != 1 || d[0].Missing[0] != "FILE_SYSTEM_CREATE" {
		t.Errorf("denials = %+v", d)
	}
}
