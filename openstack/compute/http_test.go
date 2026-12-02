package compute_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/squall/openstack/compute"
)

const image = "6ba7b810-9dad-41d1-80b4-00c04fd430c8"

func do(tb testing.TB, s *compute.Server, method, path, version, body string) (int, map[string]any) {
	tb.Helper()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if version != "" {
		r.Header.Set("OpenStack-API-Version", "compute "+version)
	}
	s.ServeHTTP(rec, r)
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			tb.Fatalf("%s %s: %v in %q", method, path, err, rec.Body)
		}
	}
	return rec.Code, out
}

func create(name string) string {
	return `{"server":{"name":"` + name + `","flavorRef":"1","imageRef":"` + image + `","networks":"none"}}`
}

func TestRequestsNovaRefuses(t *testing.T) {
	s := compute.New(compute.WithImage(compute.Image{ID: image}))
	for _, tc := range []struct {
		name, method, path, version, body string
		want                              int
	}{
		{"a malformed version", http.MethodGet, "/v2.1/servers", "two", "", http.StatusBadRequest},
		{"a version too new", http.MethodGet, "/v2.1/servers", "2.97", "", http.StatusNotAcceptable},
		{"an unknown filter", http.MethodGet, "/v2.1/servers/detail?sort_key=name", "", "", http.StatusBadRequest},
		{"a bad name filter", http.MethodGet, "/v2.1/servers/detail?name=(", "", "", http.StatusBadRequest},
		{"no networks at 2.37", http.MethodPost, "/v2.1/servers", "2.37", `{"server":{"name":"a","flavorRef":"1","imageRef":"` + image + `"}}`, http.StatusBadRequest},
		{"networks none before 2.37", http.MethodPost, "/v2.1/servers", "2.36", create("a"), http.StatusBadRequest},
		{"a name with spaces around it", http.MethodPost, "/v2.1/servers", "2.37", create(" a"), http.StatusBadRequest},
		{"an unknown field", http.MethodPost, "/v2.1/servers", "2.37", `{"server":{"name":"a","flavorRef":"1","imageRef":"` + image + `","networks":"none","x":1}}`, http.StatusBadRequest},
		{"bad user data", http.MethodPost, "/v2.1/servers", "2.37", `{"server":{"name":"a","flavorRef":"1","imageRef":"` + image + `","networks":"none","user_data":"!!"}}`, http.StatusBadRequest},
		{"boot from volume", http.MethodPost, "/v2.1/servers", "2.37", `{"server":{"name":"a","flavorRef":"1","imageRef":"","networks":"none"}}`, http.StatusBadRequest},
		{"scheduler hints", http.MethodPost, "/v2.1/servers", "2.37", `{"server":{"name":"a","flavorRef":"1","imageRef":"` + image + `","networks":"none"},"os:scheduler_hints":{}}`, http.StatusBadRequest},
		{"an unknown flavor", http.MethodPost, "/v2.1/servers", "2.37", `{"server":{"name":"a","flavorRef":"99","imageRef":"` + image + `","networks":"none"}}`, http.StatusBadRequest},
		{"a server that does not exist", http.MethodGet, "/v2.1/servers/nope", "", "", http.StatusNotFound},
		{"an unimplemented action", http.MethodPost, "/v2.1/servers/nope/action", "", `{"reboot":{"type":"SOFT"}}`, http.StatusNotFound},
		{"an unimplemented API", http.MethodGet, "/v2.1/os-keypairs", "", "", http.StatusNotFound},
	} {
		if code, body := do(t, s, tc.method, tc.path, tc.version, tc.body); code != tc.want {
			t.Errorf("%s = %d %v, want %d", tc.name, code, body, tc.want)
		}
	}
}

func TestChangesFinishOnSettle(t *testing.T) {
	s := compute.New(compute.WithImage(compute.Image{ID: image}), compute.WithSettleAfter(-1))
	code, body := do(t, s, http.MethodPost, "/v2.1/servers", "2.37", create("a"))
	if code != http.StatusAccepted {
		t.Fatalf("create = %d %v", code, body)
	}
	id := body["server"].(map[string]any)["id"].(string)
	for range 3 {
		if _, got := do(t, s, http.MethodGet, "/v2.1/servers/"+id, "", ""); got["server"].(map[string]any)["status"] != "BUILD" {
			t.Fatalf("get = %v, want BUILD until Settle", got)
		}
	}
	s.Settle()
	if got := s.Instances(); len(got) != 1 || got[0].Status != "ACTIVE" || got[0].LaunchedAt.IsZero() {
		t.Fatalf("Instances() = %+v", got)
	}
	if code, _ := do(t, s, http.MethodDelete, "/v2.1/servers/"+id, "", ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d", code)
	}
	if got := s.Instances(); len(got) != 1 || got[0].TaskState != "deleting" {
		t.Fatalf("Instances() after delete = %+v", got)
	}
	s.Settle()
	if got := s.Instances(); len(got) != 0 {
		t.Fatalf("Instances() after Settle = %+v", got)
	}
}

func TestResponsesFollowTheMicroversion(t *testing.T) {
	s := compute.New(compute.WithImage(compute.Image{ID: image}))
	_, body := do(t, s, http.MethodPost, "/v2.1/servers", "2.37", create("a"))
	id := body["server"].(map[string]any)["id"].(string)
	for _, tc := range []struct {
		version     string
		hasTags     bool
		flavorField string
	}{{"2.1", false, "id"}, {"2.26", true, "id"}, {"2.47", true, "original_name"}} {
		_, got := do(t, s, http.MethodGet, "/v2.1/servers/"+id, tc.version, "")
		server := got["server"].(map[string]any)
		_, tags := server["tags"]
		_, flavor := server["flavor"].(map[string]any)[tc.flavorField]
		if tags != tc.hasTags || !flavor {
			t.Errorf("at %s: tags %v, flavor %v", tc.version, tags, server["flavor"])
		}
	}
}
