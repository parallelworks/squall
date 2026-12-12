package arm_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/storage/armstorage"

	"github.com/parallelworks/squall/azure/arm"
)

func (c *clients) containerNames(t *testing.T, opts *armstorage.BlobContainersClientListOptions) ([]string, int) {
	t.Helper()
	var names []string
	pages := 0
	pager := c.containers.NewListPager(group, "files1", opts)
	for pager.More() {
		page, err := pager.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, it := range page.Value {
			name := *it.Name
			if it.Properties.Deleted != nil && *it.Properties.Deleted {
				name += " deleted"
			}
			names = append(names, name)
		}
	}
	return names, pages
}

func (c *clients) sharePages(t *testing.T, opts *armstorage.FileSharesClientListOptions) ([]string, int) {
	t.Helper()
	var names []string
	pages := 0
	pager := c.shares.NewListPager(group, "files1", opts)
	for pager.More() {
		page, err := pager.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, it := range page.Value {
			name := *it.Name
			if it.Properties.SnapshotTime != nil {
				name += "@" + it.Properties.SnapshotTime.String()
			}
			names = append(names, name)
		}
	}
	return names, pages
}

func TestBlobContainersPage(t *testing.T) {
	c := setup(t, arm.WithPageSize(3))
	c.createGroup(t, group, nil)
	c.createAccount(t, group, "files1")
	if _, err := c.blob.SetServiceProperties(t.Context(), group, "files1", armstorage.BlobServiceProperties{
		BlobServiceProperties: &armstorage.BlobServicePropertiesProperties{
			ContainerDeleteRetentionPolicy: &armstorage.DeleteRetentionPolicy{Enabled: new(true), Days: new(int32(7))},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := range 7 {
		name := fmt.Sprintf("box%d", i)
		if _, err := c.containers.Create(t.Context(), group, "files1", name, armstorage.BlobContainer{}, nil); err != nil {
			t.Fatal(err)
		}
		want = append(want, name)
	}
	names, pages := c.containerNames(t, nil)
	if !slices.Equal(names, want) || pages != 3 {
		t.Fatalf("containers = %v in %d pages, want %v in 3", names, pages, want)
	}
	names, pages = c.containerNames(t, &armstorage.BlobContainersClientListOptions{Maxpagesize: new("2")})
	if !slices.Equal(names, want) || pages != 4 {
		t.Fatalf("containers 2 a page = %v in %d pages", names, pages)
	}
	for _, it := range []string{"box2", "box4"} {
		if _, err := c.containers.Delete(t.Context(), group, "files1", it, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.containers.Create(t.Context(), group, "files1", "box2", armstorage.BlobContainer{}, nil); err != nil {
		t.Fatal(err)
	}
	names, pages = c.containerNames(t, &armstorage.BlobContainersClientListOptions{Maxpagesize: new("1"), Include: new(armstorage.ListContainersIncludeDeleted)})
	if want := []string{"box0", "box1", "box2", "box2 deleted", "box3", "box4 deleted", "box5", "box6"}; !slices.Equal(names, want) || pages != len(want) {
		t.Fatalf("containers one a page with deleted ones = %v in %d pages, want %v", names, pages, want)
	}
	page, err := c.containers.NewListPager(group, "files1", &armstorage.BlobContainersClientListOptions{Maxpagesize: new("2")}).NextPage(t.Context())
	if err != nil || page.NextLink == nil || !strings.Contains(*page.NextLink, "%24skipToken=%2Ffiles1%2Fbox1") || !strings.Contains(*page.NextLink, "%24maxpagesize=2") {
		t.Fatalf("first page's next link = %v, %v", page.NextLink, err)
	}
	for _, size := range []string{"0", "x"} {
		_, err := c.containers.NewListPager(group, "files1", &armstorage.BlobContainersClientListOptions{Maxpagesize: new(size)}).NextPage(t.Context())
		if status(err) != http.StatusBadRequest {
			t.Errorf("$maxpagesize %s = %v", size, err)
		}
	}
}

func TestFileSharesPage(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	c.createAccount(t, group, "files1")
	var want []string
	for i := range 5 {
		name := fmt.Sprintf("share%d", i)
		if _, err := c.shares.Create(t.Context(), group, "files1", name, armstorage.FileShare{}, nil); err != nil {
			t.Fatal(err)
		}
		want = append(want, name)
	}
	if _, err := c.shares.Create(t.Context(), group, "files1", "share1", armstorage.FileShare{}, &armstorage.FileSharesClientCreateOptions{Expand: new("snapshots")}); err != nil {
		t.Fatal(err)
	}
	all, pages := c.sharePages(t, &armstorage.FileSharesClientListOptions{Expand: new("snapshots")})
	if len(all) != 6 || pages != 1 {
		t.Fatalf("shares without a page size = %v in %d pages", all, pages)
	}
	paged, pages := c.sharePages(t, &armstorage.FileSharesClientListOptions{Expand: new("snapshots"), Maxpagesize: new("1")})
	if !slices.Equal(paged, all) || pages != 6 {
		t.Fatalf("shares one a page = %v in %d pages, want %v", paged, pages, all)
	}
	names, pages := c.sharePages(t, &armstorage.FileSharesClientListOptions{Maxpagesize: new("2")})
	if !slices.Equal(names, want) || pages != 3 {
		t.Fatalf("shares two a page = %v in %d pages, want %v", names, pages, want)
	}
}

func TestScaleSetVMsPageAcrossChanges(t *testing.T) {
	c := setup(t, arm.WithPageSize(2))
	c.createGroup(t, group, nil)
	c.createScaleSet(t, "set", 5)
	pager := c.setVMs.NewListPager(group, "set", nil)
	first, err := pager.NextPage(t.Context())
	if err != nil || !slices.Equal(instanceIDs(first.Value), []string{"0", "1"}) || !pager.More() {
		t.Fatalf("first page = %v, %v", instanceIDs(first.Value), err)
	}
	dp, err := c.sets.BeginDeleteInstances(t.Context(), group, "set", armcompute.VirtualMachineScaleSetVMInstanceRequiredIDs{InstanceIDs: []*string{new("0")}}, nil)
	if _, err = wait(t, dp, err); err != nil {
		t.Fatal(err)
	}
	up, err := c.sets.BeginUpdate(t.Context(), group, "set", armcompute.VirtualMachineScaleSetUpdate{SKU: &armcompute.SKU{Capacity: new(int64(5))}}, nil)
	if _, err = wait(t, up, err); err != nil {
		t.Fatal(err)
	}
	var rest []string
	for pager.More() {
		page, err := pager.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		rest = append(rest, instanceIDs(page.Value)...)
	}
	if want := []string{"2", "3", "4", "5"}; !slices.Equal(rest, want) {
		t.Fatalf("pages after deleting 0 and adding 5 = %v, want %v", rest, want)
	}
}

func TestBlobContainersPageAcrossChanges(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	c.createAccount(t, group, "files1")
	create := func(name string) {
		t.Helper()
		if _, err := c.containers.Create(t.Context(), group, "files1", name, armstorage.BlobContainer{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 5 {
		create(fmt.Sprintf("box%d", i))
	}
	pager := c.containers.NewListPager(group, "files1", &armstorage.BlobContainersClientListOptions{Maxpagesize: new("2")})
	var names []string
	first, err := pager.NextPage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range first.Value {
		names = append(names, *it.Name)
	}
	if _, err := c.containers.Delete(t.Context(), group, "files1", "box1", nil); err != nil {
		t.Fatal(err)
	}
	create("box15")
	create("aaa")
	for pager.More() {
		page, err := pager.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range page.Value {
			names = append(names, *it.Name)
		}
	}
	if want := []string{"box0", "box1", "box15", "box2", "box3", "box4"}; !slices.Equal(names, want) {
		t.Fatalf("containers across a delete and creates = %v, want %v", names, want)
	}
}

func TestListsPageWithThePageSize(t *testing.T) {
	c := setup(t, arm.WithPageSize(2))
	c.createGroup(t, group, nil)
	var want []string
	for i := range 5 {
		disk, err := c.putDisk(t, fmt.Sprintf("d%d", i), diskBody(location, 10))
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, *disk.ID)
	}
	var got []string
	pages := 0
	pager := c.disks.NewListByResourceGroupPager(group, nil)
	for pager.More() {
		page, err := pager.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, d := range page.Value {
			got = append(got, *d.ID)
		}
	}
	if !slices.Equal(got, want) || pages != 3 {
		t.Fatalf("disks = %v in %d pages", got, pages)
	}
	if listed := c.groupResources(t, nil); len(listed) != 5 {
		t.Fatalf("the group's resources across pages = %d, want 5", len(listed))
	}
	first, err := c.resources.NewListByResourceGroupPager(group, nil).NextPage(t.Context())
	if err != nil || len(first.Value) != 2 || first.NextLink == nil {
		t.Fatalf("the group's first page = %d, %v, %v", len(first.Value), first.NextLink, err)
	}
}
