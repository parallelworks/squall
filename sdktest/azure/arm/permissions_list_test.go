package arm_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	azarm "github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/azure/arm"
	"github.com/parallelworks/squall/fault"
)

const permissionsRead = "Microsoft.Authorization/permissions/read"

type permissionBlock struct {
	Actions        []string `json:"actions"`
	NotActions     []string `json:"notActions"`
	DataActions    []string `json:"dataActions"`
	NotDataActions []string `json:"notDataActions"`
}

type permissionsPage struct {
	Value    []permissionBlock `json:"value"`
	NextLink string            `json:"nextLink"`
}

// subscriptionPermissions lists the caller's permissions at the
// subscription's scope through a raw ARM client, as armauthorization serves
// only group and resource scopes, returning them and the URLs of the pages
// after the first.
func (c *clients) subscriptionPermissions(t *testing.T) ([]permissionBlock, []string, error) {
	t.Helper()
	client, err := azarm.NewClient("squall-sdktest", "v0.0.1", credential{}, c.options)
	if err != nil {
		t.Fatal(err)
	}
	first := runtime.JoinPaths(client.Endpoint(), "/subscriptions/"+subscription+"/providers/Microsoft.Authorization/permissions") + "?api-version=2022-04-01"
	var nextLinks []string
	pager := runtime.NewPager(runtime.PagingHandler[permissionsPage]{
		More: func(p permissionsPage) bool { return p.NextLink != "" },
		Fetcher: func(ctx context.Context, p *permissionsPage) (permissionsPage, error) {
			link := first
			if p != nil {
				link = p.NextLink
				nextLinks = append(nextLinks, link)
			}
			resp, err := runtime.FetcherForNextLink(ctx, client.Pipeline(), link, func(ctx context.Context) (*policy.Request, error) {
				return runtime.NewRequest(ctx, http.MethodGet, link)
			}, nil)
			if err != nil {
				return permissionsPage{}, err
			}
			defer resp.Body.Close()
			var page permissionsPage
			err = runtime.UnmarshalAsJSON(resp, &page)
			return page, err
		},
	})
	var blocks []permissionBlock
	for pager.More() {
		page, err := pager.NextPage(t.Context())
		if err != nil {
			return blocks, nextLinks, err
		}
		blocks = append(blocks, page.Value...)
	}
	return blocks, nextLinks, nil
}

func TestPermissionsWithoutAPolicyAllowEverything(t *testing.T) {
	c := setup(t)
	blocks, _, err := c.subscriptionPermissions(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 1 || !slices.Equal(blocks[0].Actions, []string{"*"}) || !slices.Equal(blocks[0].DataActions, []string{"*"}) ||
		blocks[0].NotActions == nil || len(blocks[0].NotActions) != 0 {
		t.Fatalf("permissions = %+v", blocks)
	}
}

func TestPermissionsFollowThePolicy(t *testing.T) {
	const blobRead = "Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read"
	grants := []string{permissionsRead, "Microsoft.Compute/*", blobRead, "Microsoft.Storage/*", "Microsoft.Resources/subscriptions/resourceGroups/write"}
	c := setup(t, arm.WithPolicy(access.Allow(grants...)))
	blocks, _, err := c.subscriptionPermissions(t)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{permissionsRead, "Microsoft.Compute/*", "Microsoft.Storage/*", "Microsoft.Resources/subscriptions/resourceGroups/write"}
	if len(blocks) != 1 || !slices.Equal(blocks[0].Actions, want) || !slices.Equal(blocks[0].DataActions, []string{blobRead, "Microsoft.Storage/*"}) {
		t.Fatalf("permissions = %+v", blocks)
	}
	c.createGroup(t, group, nil)
	page, err := c.perms.NewListForResourceGroupPager(group, nil).NextPage(t.Context())
	if err != nil || len(page.Value) != 1 || *page.Value[0].Actions[1] != "Microsoft.Compute/*" || *page.Value[0].DataActions[0] != blobRead {
		t.Fatalf("permissions in the group = %+v, %v", page.Value, err)
	}
	if _, err := c.perms.NewListForResourceGroupPager("nope", nil).NextPage(t.Context()); code(err) != "ResourceGroupNotFound" {
		t.Fatalf("permissions in a group that does not exist = %v", err)
	}
	acct := c.createAccount(t, group, "st1")
	res, err := c.perms.NewListForResourcePager(group, "Microsoft.Storage", "", "storageAccounts", "st1", nil).NextPage(t.Context())
	if err != nil || len(res.Value) != 1 {
		t.Fatalf("permissions on %s = %+v, %v", *acct.ID, res.Value, err)
	}
}

func TestPermissionsPutBlobGrantsAmongDataActions(t *testing.T) {
	const superUser = "Microsoft.Storage/storageAccounts/blobServices/containers/blobs/runAsSuperUser/action"
	c := setup(t, arm.WithPolicy(access.Allow(permissionsRead, superUser, "Microsoft.Storage/*")))
	blocks, _, err := c.subscriptionPermissions(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 1 || !slices.Equal(blocks[0].Actions, []string{permissionsRead, "Microsoft.Storage/*"}) ||
		!slices.Equal(blocks[0].DataActions, []string{superUser, "Microsoft.Storage/*"}) {
		t.Fatalf("permissions = %+v", blocks)
	}
}

// rawGet answers a GET of path, which may spell its segments in any case, through a raw ARM client.
func (c *clients) rawGet(t *testing.T, path string) (*http.Response, error) {
	t.Helper()
	client, err := azarm.NewClient("squall-sdktest", "v0.0.1", credential{}, c.options)
	if err != nil {
		t.Fatal(err)
	}
	req, err := runtime.NewRequest(t.Context(), http.MethodGet, runtime.JoinPaths(client.Endpoint(), path)+"?api-version=2024-01-01")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Pipeline().Do(req)
	if err == nil && !runtime.HasStatusCode(resp, http.StatusOK) {
		err = runtime.NewResponseError(resp)
	}
	return resp, err
}

func TestTagsAtAScopeSpelledInLowerCase(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, map[string]*string{"owner": new("a")})
	pip := c.createPIP(t, "pip")
	for _, scope := range []string{groupResourceID(group), *pip.ID} {
		resp, err := c.rawGet(t, scope+"/providers/microsoft.resources/TAGS/default")
		if err != nil {
			t.Fatalf("tags at %s = %v", scope, err)
		}
		var body struct {
			ID string `json:"id"`
		}
		err = runtime.UnmarshalAsJSON(resp, &body)
		resp.Body.Close()
		if err != nil || body.ID != scope+"/providers/Microsoft.Resources/tags/default" {
			t.Fatalf("tags at %s = %+v, %v", scope, body, err)
		}
	}
}

func TestPermissionsNeedTheirAction(t *testing.T) {
	c := setup(t, arm.WithPolicy(access.Allow("Microsoft.Compute/*")))
	_, _, err := c.subscriptionPermissions(t)
	if code(err) != "AuthorizationFailed" || status(err) != http.StatusForbidden || !strings.Contains(err.Error(), permissionsRead) {
		t.Fatalf("listing permissions without %s = %v", permissionsRead, err)
	}
}

func TestPermissionsPage(t *testing.T) {
	roles := []arm.Permission{
		{Actions: []string{"*"}, NotActions: []string{"Microsoft.Authorization/*/Delete", "Microsoft.Authorization/*/Write"}},
		{Actions: []string{"*/read"}},
		{DataActions: []string{"Microsoft.Storage/storageAccounts/blobServices/containers/blobs/*"}, NotDataActions: []string{"Microsoft.Storage/storageAccounts/blobServices/containers/blobs/delete"}},
		{Actions: []string{"Microsoft.Network/*"}},
		{Actions: []string{"Microsoft.Compute/virtualMachines/read"}},
	}
	c := setup(t, arm.WithPageSize(2), arm.WithPermissions(roles...))
	blocks, nextLinks, err := c.subscriptionPermissions(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(nextLinks) != 2 || !strings.Contains(nextLinks[0], "%24skiptoken=") || !strings.Contains(nextLinks[0], "api-version=2022-04-01") {
		t.Fatalf("next links = %v", nextLinks)
	}
	if len(blocks) != len(roles) || !slices.Equal(blocks[0].NotActions, roles[0].NotActions) || !slices.Equal(blocks[2].NotDataActions, roles[2].NotDataActions) ||
		!slices.Equal(blocks[4].Actions, roles[4].Actions) {
		t.Fatalf("permissions across pages = %+v", blocks)
	}
	c.createGroup(t, group, nil)
	var n int
	pager := c.perms.NewListForResourceGroupPager(group, nil)
	for pager.More() {
		page, err := pager.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		n += len(page.Value)
	}
	if n != len(roles) {
		t.Fatalf("%d permissions in the group's pages, want %d", n, len(roles))
	}
}

func TestPermissionsFault(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: permissionsRead, Nth: 1, Fault: fault.Reject(http.StatusForbidden, "AuthorizationFailed")})
	c := setup(t, arm.WithFaults(faults))
	if _, _, err := c.subscriptionPermissions(t); code(err) != "AuthorizationFailed" || status(err) != http.StatusForbidden {
		t.Fatalf("a scripted refusal = %v", err)
	}
	if _, _, err := c.subscriptionPermissions(t); err != nil {
		t.Fatalf("the next call = %v", err)
	}
}
