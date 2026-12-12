package arm_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/azure/arm"
	"github.com/parallelworks/squall/fault"
)

const nsgPath = groupPath + "/providers/Microsoft.Network/networkSecurityGroups/nsg"

// patchTags sends a Tags - Update At Scope of op with tags to scope.
func patchTags(t *testing.T, s *arm.Server, scope, op string, tags map[string]string) (int, map[string]any) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"operation": op, "properties": map[string]any{"tags": tags}})
	if err != nil {
		t.Fatal(err)
	}
	rec, body := do(t, s, http.MethodPatch, scope+"/providers/Microsoft.Resources/tags/default", string(b))
	return rec.Code, body
}

// tagsAt reads the tags at scope through a GET of its tags resource.
func tagsAt(t *testing.T, s *arm.Server, scope string) map[string]string {
	t.Helper()
	rec, body := do(t, s, http.MethodGet, scope+"/providers/Microsoft.Resources/tags/default", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET tags at %s = %d %v", scope, rec.Code, body)
	}
	return answeredTags(body)
}

func answeredTags(body map[string]any) map[string]string {
	props, _ := body["properties"].(map[string]any)
	raw, _ := props["tags"].(map[string]any)
	tags := map[string]string{}
	for k, v := range raw {
		tags[k] = fmt.Sprint(v)
	}
	return tags
}

func newTaggedScopes(t *testing.T, s *arm.Server) []string {
	t.Helper()
	if rec, body := do(t, s, http.MethodPut, groupPath, `{"location":"eastus","tags":{"env":"dev","owner":"a"}}`); rec.Code != http.StatusCreated {
		t.Fatalf("create group = %d %v", rec.Code, body)
	}
	if rec, body := do(t, s, http.MethodPut, nsgPath, `{"location":"eastus","tags":{"env":"dev","owner":"a"}}`); rec.Code != http.StatusCreated {
		t.Fatalf("create NSG = %d %v", rec.Code, body)
	}
	return []string{groupPath, nsgPath}
}

func TestTagsUpdateAtScope(t *testing.T) {
	for _, tc := range []struct {
		op         string
		tags, want map[string]string
	}{
		{"Merge", map[string]string{"owner": "b", "team": "web"}, map[string]string{"env": "dev", "owner": "b", "team": "web"}},
		{"Replace", map[string]string{"team": "web"}, map[string]string{"team": "web"}},
		{"Delete", map[string]string{"env": ""}, map[string]string{"owner": "a"}},
		{"Delete", map[string]string{"env": "dev", "owner": "b"}, map[string]string{"owner": "a"}},
		{"Delete", map[string]string{"missing": ""}, map[string]string{"env": "dev", "owner": "a"}},
	} {
		s := arm.New()
		for _, scope := range newTaggedScopes(t, s) {
			code, body := patchTags(t, s, scope, tc.op, tc.tags)
			if code != http.StatusOK || body["id"] != scope+"/providers/Microsoft.Resources/tags/default" || body["name"] != "default" ||
				body["type"] != "Microsoft.Resources/tags" || !maps.Equal(answeredTags(body), tc.want) {
				t.Errorf("%s %v at %s = %d %v, want tags %v", tc.op, tc.tags, scope, code, body, tc.want)
			}
			if got := tagsAt(t, s, scope); !maps.Equal(got, tc.want) {
				t.Errorf("tags at %s after %s %v = %v, want %v", scope, tc.op, tc.tags, got, tc.want)
			}
		}
		_, nsg := do(t, s, http.MethodGet, nsgPath, "")
		if got := fmt.Sprint(nsg["tags"]); got != fmt.Sprint(tc.want) {
			t.Errorf("the NSG's own tags after %s %v = %s, want %v", tc.op, tc.tags, got, tc.want)
		}
	}
}

// Tag names match without regard to case and values with it: a merged name
// keeps the spelling the tag has, and a name given with a value deletes only
// a tag with exactly that value.
func TestTagsUpdateMatchesNamesWithoutCase(t *testing.T) {
	s := arm.New()
	newGroup(t, s)
	if code, body := patchTags(t, s, groupPath, "Replace", map[string]string{"Owner": "a", "Env": "Dev"}); code != http.StatusOK {
		t.Fatalf("Replace = %d %v", code, body)
	}
	_, body := patchTags(t, s, groupPath, "Merge", map[string]string{"owner": "b"})
	if want := map[string]string{"Owner": "b", "Env": "Dev"}; !maps.Equal(answeredTags(body), want) {
		t.Fatalf("Merge of owner over Owner = %v, want %v", body, want)
	}
	_, body = patchTags(t, s, groupPath, "Delete", map[string]string{"ENV": "dev"})
	if want := map[string]string{"Owner": "b", "Env": "Dev"}; !maps.Equal(answeredTags(body), want) {
		t.Fatalf("Delete of ENV=dev with Env=Dev = %v, want %v", body, want)
	}
	_, body = patchTags(t, s, groupPath, "Delete", map[string]string{"ENV": "Dev", "OWNER": ""})
	if got := answeredTags(body); len(got) != 0 {
		t.Fatalf("Delete of ENV=Dev and OWNER = %v, want no tags", got)
	}
	code, body := patchTags(t, s, groupPath, "Merge", map[string]string{"team": "a", "Team": "b"})
	if code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(body), "differ only in case") {
		t.Fatalf("Merge of names that differ only in case = %d %v", code, body)
	}
}

func TestTagsUpdateKeepsAtMost50(t *testing.T) {
	s := arm.New()
	newGroup(t, s)
	fifty := map[string]string{}
	for i := range 50 {
		fifty[fmt.Sprintf("tag%d", i)] = "v"
	}
	if code, body := patchTags(t, s, groupPath, "Replace", fifty); code != http.StatusOK {
		t.Fatalf("Replace with 50 tags = %d %v", code, body)
	}
	if code, body := patchTags(t, s, groupPath, "Merge", map[string]string{"TAG0": "w"}); code != http.StatusOK {
		t.Fatalf("Merge of a tag the group has = %d %v", code, body)
	}
	fiftyOne := maps.Clone(fifty)
	fiftyOne["one-more"] = "v"
	for op, tags := range map[string]map[string]string{"Merge": {"one-more": "v"}, "Replace": fiftyOne} {
		code, body := patchTags(t, s, groupPath, op, tags)
		e, _ := body["error"].(map[string]any)
		if code != http.StatusBadRequest || e["code"] != "InvalidTags" ||
			e["message"] != "Too many tags specified. Requested tag count - '51'. Maximum number of tags allowed - '50'." {
			t.Errorf("%s to 51 tags = %d %v", op, code, body)
		}
	}
	if got := tagsAt(t, s, groupPath); len(got) != 50 || got["tag0"] != "w" {
		t.Fatalf("tags after refusals = %v", got)
	}
}

// A scope that does not exist answers as a GET of its tags does.
func TestTagsUpdateOfAMissingScope(t *testing.T) {
	s := arm.New()
	for i, scope := range []string{groupPath, nsgPath, nsgPath + "/securityRules/r"} {
		if i == 1 {
			newGroup(t, s)
		}
		get, want := do(t, s, http.MethodGet, scope+"/providers/Microsoft.Resources/tags/default", "")
		code, got := patchTags(t, s, scope, "Merge", map[string]string{"a": "b"})
		if get.Code != http.StatusNotFound || code != get.Code || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("PATCH tags at %s = %d %v, GET = %d %v", scope, code, got, get.Code, want)
		}
	}
}

func TestTagsUpdateNeedsTagsWrite(t *testing.T) {
	const write = "Microsoft.Resources/tags/write"
	s := arm.New(arm.WithPolicy(access.Allow("Microsoft.Resources/subscriptions/resourceGroups/write", "Microsoft.Resources/tags/read")))
	newGroup(t, s)
	code, body := patchTags(t, s, groupPath, "Merge", map[string]string{"a": "b"})
	if code != http.StatusForbidden || errorCode(body) != "AuthorizationFailed" || !strings.Contains(fmt.Sprint(body), write) {
		t.Fatalf("PATCH tags without %s = %d %v", write, code, body)
	}
	if got := tagsAt(t, s, groupPath); len(got) != 0 {
		t.Fatalf("tags after a refused PATCH = %v", got)
	}
	s = arm.New(arm.WithPolicy(access.Allow("Microsoft.Resources/subscriptions/resourceGroups/write", write)))
	newGroup(t, s)
	if code, body := patchTags(t, s, groupPath, "Merge", map[string]string{"a": "b"}); code != http.StatusOK {
		t.Fatalf("PATCH tags with %s = %d %v", write, code, body)
	}
}

func TestTagsUpdateRejectsWhatItDoesNotKnow(t *testing.T) {
	s := arm.New()
	newGroup(t, s)
	for _, body := range []string{
		`{"properties":{"tags":{"a":"b"}}}`,
		`{"operation":"Append","properties":{"tags":{"a":"b"}}}`,
		`{"operation":"Merge","properties":{"tags":{"a":1}}}`,
		`{"operation":"Merge","tags":{"a":"b"}}`,
		`{"operation":"Merge","properties":{"tags":{"a":"b"},"color":"red"}}`,
	} {
		rec, out := do(t, s, http.MethodPatch, groupPath+"/providers/Microsoft.Resources/tags/default", body)
		if rec.Code != http.StatusBadRequest || errorCode(out) != "InvalidRequestContent" {
			t.Errorf("PATCH %s = %d %v", body, rec.Code, out)
		}
	}
}

func TestTagsUpdateFaultsByAction(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "Microsoft.Resources/tags/write", Fault: fault.Unavailable()})
	s := arm.New(arm.WithFaults(faults))
	newGroup(t, s)
	if code, body := patchTags(t, s, groupPath, "Merge", map[string]string{"a": "b"}); code != http.StatusServiceUnavailable {
		t.Fatalf("PATCH tags with a fault = %d %v", code, body)
	}
	if got := tagsAt(t, s, groupPath); len(got) != 0 {
		t.Fatalf("tags after a rejected PATCH = %v", got)
	}
}
