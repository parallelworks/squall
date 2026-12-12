package arm_test

import (
	"fmt"
	"maps"
	"net/http"
	"testing"

	armresourcesv4 "github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources/v4"
)

// updateTags makes a Tags - Update At Scope call through the armresources
// version that calls it as a long-running operation, and polls it to the end.
func (c *clients) updateTags(t *testing.T, scope string, op armresourcesv4.TagsPatchOperation, tags map[string]*string) (armresourcesv4.TagsResource, error) {
	t.Helper()
	client, err := armresourcesv4.NewTagsClient(subscription, credential{}, c.options)
	if err != nil {
		t.Fatal(err)
	}
	p, err := client.BeginUpdateAtScope(t.Context(), scope, armresourcesv4.TagsPatchResource{Operation: &op, Properties: &armresourcesv4.Tags{Tags: tags}}, nil)
	res, err := wait(t, p, err)
	return res.TagsResource, err
}

func flatTags(tags map[string]*string) map[string]string {
	out := map[string]string{}
	for k, v := range tags {
		out[k] = *v
	}
	return out
}

func TestTagsUpdateAtScope(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, nil)
	pip := c.createPIP(t, "pip")
	for _, scope := range []string{groupResourceID(group), *pip.ID} {
		steps := []struct {
			op   armresourcesv4.TagsPatchOperation
			tags map[string]*string
			want map[string]string
		}{
			{armresourcesv4.TagsPatchOperationReplace, map[string]*string{"Owner": new("a"), "env": new("dev")}, map[string]string{"Owner": "a", "env": "dev"}},
			{armresourcesv4.TagsPatchOperationMerge, map[string]*string{"owner": new("b"), "team": new("web")}, map[string]string{"Owner": "b", "env": "dev", "team": "web"}},
			{armresourcesv4.TagsPatchOperationDelete, map[string]*string{"ENV": new(""), "team": new("other")}, map[string]string{"Owner": "b", "team": "web"}},
			{armresourcesv4.TagsPatchOperationDelete, map[string]*string{"team": new("web")}, map[string]string{"Owner": "b"}},
		}
		for _, step := range steps {
			got, err := c.updateTags(t, scope, step.op, step.tags)
			if err != nil || *got.ID != scope+"/providers/Microsoft.Resources/tags/default" || !maps.Equal(flatTags(got.Properties.Tags), step.want) {
				t.Fatalf("%s %v at %s = %+v, %v; want tags %v", step.op, flatTags(step.tags), scope, got, err, step.want)
			}
			read, err := c.tags.GetAtScope(t.Context(), scope, nil)
			if err != nil || !maps.Equal(flatTags(read.Properties.Tags), step.want) {
				t.Fatalf("tags at %s after %s = %+v, %v", scope, step.op, read.TagsResource, err)
			}
		}
	}
	got, err := c.pips.Get(t.Context(), group, "pip", nil)
	if err != nil || !maps.Equal(flatTags(got.Tags), map[string]string{"Owner": "b"}) {
		t.Fatalf("the public IP address's tags = %+v, %v", got.Tags, err)
	}
}

func TestTagsUpdateAtScopeRefusals(t *testing.T) {
	c := setup(t)
	c.createGroup(t, group, map[string]*string{"owner": new("a")})
	fifty := map[string]*string{}
	for i := range 50 {
		fifty[fmt.Sprintf("tag%d", i)] = new("v")
	}
	_, err := c.updateTags(t, groupResourceID(group), armresourcesv4.TagsPatchOperationMerge, fifty)
	if code(err) != "InvalidTags" || status(err) != http.StatusBadRequest {
		t.Fatalf("Merge to 51 tags = %v", err)
	}
	missing := groupResourceID(group) + "/providers/Microsoft.Network/publicIPAddresses/missing"
	if _, err := c.updateTags(t, missing, armresourcesv4.TagsPatchOperationMerge, fifty); code(err) != "ResourceNotFound" || status(err) != http.StatusNotFound {
		t.Fatalf("tags of a missing resource = %v", err)
	}
	if _, err := c.updateTags(t, groupResourceID("missing"), armresourcesv4.TagsPatchOperationMerge, fifty); code(err) != "ResourceGroupNotFound" {
		t.Fatalf("tags of a missing group = %v", err)
	}
	read, err := c.tags.GetAtScope(t.Context(), groupResourceID(group), nil)
	if err != nil || !maps.Equal(flatTags(read.Properties.Tags), map[string]string{"owner": "a"}) {
		t.Fatalf("tags after refusals = %+v, %v", read.TagsResource, err)
	}
}
