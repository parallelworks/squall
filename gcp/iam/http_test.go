package iam_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/iam"
	"github.com/parallelworks/squall/gcp/resourcemanager"
)

const (
	accounts = "/v1/projects/p-project/serviceAccounts"
	email    = "deployer@p-project.iam.gserviceaccount.com"
	account  = accounts + "/" + email
)

func do(t *testing.T, s *iam.Server, method, path, body string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body)))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %v in %q", method, path, err, rec.Body)
	}
	return rec.Code, out
}

func seeded(t *testing.T) (*iam.Server, iam.ServiceAccount) {
	t.Helper()
	s := iam.New(iam.WithProject("p-project", 123))
	sa, err := s.PutServiceAccount("p-project", "deployer", iam.ServiceAccount{DisplayName: "Deployer"})
	if err != nil {
		t.Fatal(err)
	}
	return s, sa
}

func TestRequestsTheAPIRejects(t *testing.T) {
	s, _ := seeded(t)
	for _, tc := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"an unknown parameter", http.MethodGet, account + "?view=FULL", "", http.StatusBadRequest},
		{"another format", http.MethodGet, account + "?alt=proto", "", http.StatusBadRequest},
		{"enums as numbers", http.MethodGet, account + "?%24alt=json%3Benum-encoding%3Dint", "", http.StatusBadRequest},
		{"an unknown field", http.MethodPost, accounts, `{"accountId":"abcdef","x":1}`, http.StatusBadRequest},
		{"an output-only field", http.MethodPost, accounts, `{"accountId":"abcdef","serviceAccount":{"email":"a@b"}}`, http.StatusBadRequest},
		{"a long display name", http.MethodPost, accounts, `{"accountId":"abcdef","serviceAccount":{"displayName":"` + strings.Repeat("x", 101) + `"}}`, http.StatusBadRequest},
		{"a long description", http.MethodPost, accounts, `{"accountId":"abcdef","serviceAccount":{"description":"` + strings.Repeat("x", 257) + `"}}`, http.StatusBadRequest},
		{"a create under projects/-", http.MethodPost, "/v1/projects/-/serviceAccounts", `{"accountId":"abcdef"}`, http.StatusBadRequest},
		{"a list under projects/-", http.MethodGet, "/v1/projects/-/serviceAccounts", "", http.StatusBadRequest},
		{"a negative page size", http.MethodGet, accounts + "?pageSize=-1", "", http.StatusBadRequest},
		{"a page token the server did not give", http.MethodGet, accounts + "?pageToken=x", "", http.StatusBadRequest},
		{"an account ID in place of an email", http.MethodGet, accounts + "/deployer", "", http.StatusBadRequest},
		{"undelete by email", http.MethodPost, account + ":undelete", `{}`, http.StatusBadRequest},
		{"undelete of a live account", http.MethodPost, "/v1/projects/-/serviceAccounts/100000000000000000001:undelete", `{}`, http.StatusBadRequest},
		{"an unknown key type", http.MethodGet, account + "/keys?keyTypes=ALL", "", http.StatusBadRequest},
		{"an unspecified key type", http.MethodGet, account + "/keys?keyTypes=KEY_TYPE_UNSPECIFIED", "", http.StatusBadRequest},
		{"a repeated key type", http.MethodGet, account + "/keys?keyTypes=USER_MANAGED&keyTypes=USER_MANAGED", "", http.StatusBadRequest},
		{"a public key", http.MethodGet, account + "/keys/k?publicKeyType=TYPE_X509_PEM_FILE", "", http.StatusBadRequest},
		{"an unknown public key type", http.MethodGet, account + "/keys/k?publicKeyType=PEM", "", http.StatusBadRequest},
		{"a patch", http.MethodPatch, account, `{}`, http.StatusNotFound},
		{"an update", http.MethodPut, account, `{}`, http.StatusNotFound},
		{"signBlob", http.MethodPost, account + ":signBlob", `{}`, http.StatusNotFound},
		{"getIamPolicy", http.MethodPost, account + ":getIamPolicy", `{}`, http.StatusNotFound},
		{"a verb on get", http.MethodGet, account + ":enable", "", http.StatusNotFound},
		{"a key create", http.MethodPost, account + "/keys", `{}`, http.StatusNotFound},
		{"a key upload", http.MethodPost, account + "/keys:upload", `{}`, http.StatusNotFound},
		{"a key disable", http.MethodPost, account + "/keys/k:disable", `{}`, http.StatusNotFound},
		{"workload identity pools", http.MethodGet, "/v1/projects/p-project/locations/global/workloadIdentityPools", "", http.StatusNotFound},
		{"roles", http.MethodGet, "/v1/roles", "", http.StatusNotFound},
		{"an unknown project", http.MethodGet, "/v1/projects/q-project/serviceAccounts", "", http.StatusForbidden},
	} {
		if code, body := do(t, s, tc.method, tc.path, tc.body); code != tc.want {
			t.Errorf("%s = %d %v, want %d", tc.name, code, body, tc.want)
		}
	}
}

func TestAPIFieldNames(t *testing.T) {
	s, sa := seeded(t)
	code, got := do(t, s, http.MethodGet, account+"?fields=email&prettyPrint=false&alt=json", "")
	if code != http.StatusOK {
		t.Fatalf("get = %d %v", code, got)
	}
	want := map[string]any{
		"name": "projects/p-project/serviceAccounts/" + email, "projectId": "p-project", "uniqueId": sa.UniqueID, "email": email,
		"displayName": "Deployer", "etag": "MDEwMjE5MjA=", "oauth2ClientId": sa.UniqueID,
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("get = %v, want only %v", got, want)
	}
	_, list := do(t, s, http.MethodGet, accounts+"/"+sa.UniqueID+"/keys", "")
	if len(list) != 0 {
		t.Errorf("keys of an account with none = %v, want {}", list)
	}
}

func TestErrorShape(t *testing.T) {
	s, _ := seeded(t)
	code, got := do(t, s, http.MethodPost, accounts, `{"accountId":"deployer"}`)
	e := got["error"].(map[string]any)
	if code != http.StatusConflict || e["code"] != 409.0 || e["status"] != "ALREADY_EXISTS" || e["message"] != "Service account deployer already exists within project projects/p-project." {
		t.Errorf("conflict = %d %v", code, got)
	}
	code, got = do(t, s, http.MethodGet, "/v1/projects/-/serviceAccounts/missing@p-project.iam.gserviceaccount.com/keys", "")
	e = got["error"].(map[string]any)
	info := e["details"].([]any)[0].(map[string]any)
	if code != http.StatusForbidden || e["status"] != "PERMISSION_DENIED" || info["reason"] != "IAM_PERMISSION_DENIED" ||
		info["metadata"].(map[string]any)["permission"] != "iam.serviceAccountKeys.list" {
		t.Errorf("an unknown account under projects/- = %d %v", code, got)
	}
}

func TestPageSizeIsCapped(t *testing.T) {
	s := iam.New(iam.WithProject("p-project", 123))
	for i := range 101 {
		if _, err := s.PutServiceAccount("123", fmt.Sprintf("account-%03d", i), iam.ServiceAccount{}); err != nil {
			t.Fatal(err)
		}
	}
	_, got := do(t, s, http.MethodGet, accounts+"?pageSize=500", "")
	if n := len(got["accounts"].([]any)); n != 100 || got["nextPageToken"] == nil {
		t.Errorf("a page of 500 = %d accounts, token %v", n, got["nextPageToken"])
	}
	_, got = do(t, s, http.MethodGet, accounts+"?pageSize=500&pageToken="+got["nextPageToken"].(string), "")
	if n := len(got["accounts"].([]any)); n != 1 || got["nextPageToken"] != nil {
		t.Errorf("the last page = %d accounts, token %v", n, got["nextPageToken"])
	}
}

func TestSystemManagedKeysStay(t *testing.T) {
	s, sa := seeded(t)
	k, err := s.PutKey(sa.Email, "", iam.Key{KeyType: "SYSTEM_MANAGED"})
	if err != nil {
		t.Fatal(err)
	}
	if code, got := do(t, s, http.MethodDelete, "/v1/"+k.Name, ""); code != http.StatusBadRequest || got["error"].(map[string]any)["status"] != "FAILED_PRECONDITION" {
		t.Errorf("delete of a system-managed key = %d %v", code, got)
	}
	if len(s.Keys(sa.UniqueID)) != 1 {
		t.Error("the system-managed key went")
	}
}

func TestSeedingRefusesWhatTheAPIWould(t *testing.T) {
	s, sa := seeded(t)
	if _, err := s.PutServiceAccount("p-project", "deployer", iam.ServiceAccount{}); err == nil {
		t.Error("a second account with the same ID was stored")
	}
	if _, err := s.PutServiceAccount("p-project", "short", iam.ServiceAccount{}); err == nil {
		t.Error("an account ID of 5 characters was stored")
	}
	if _, err := s.PutServiceAccount("q-project", "abcdef", iam.ServiceAccount{}); err == nil {
		t.Error("an account was stored in a project the server does not hold")
	}
	for _, k := range []iam.Key{{KeyType: "OTHER"}, {KeyOrigin: "OTHER"}, {KeyAlgorithm: "KEY_ALG_RSA_4096"}, {ValidBeforeTime: "tomorrow"}} {
		if _, err := s.PutKey(sa.Email, "", k); err == nil {
			t.Errorf("PutKey(%+v) succeeded", k)
		}
	}
	if _, err := s.PutKey(sa.Email, "key-1", iam.Key{}); err == nil {
		t.Error("a key ID that is not 40 hexadecimal digits was stored")
	}
	const id = "0123456789abcdef0123456789abcdef01234567"
	if _, err := s.PutKey(sa.Email, id, iam.Key{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutKey(sa.UniqueID, id, iam.Key{}); err == nil {
		t.Error("a second key with the same ID was stored")
	}
	if _, err := s.PutKey("missing@p-project.iam.gserviceaccount.com", "", iam.Key{}); err == nil {
		t.Error("a key was stored on an unknown account")
	}
	if s.Keys("missing@p-project.iam.gserviceaccount.com") != nil {
		t.Error("an unknown account has keys")
	}
	for _, p := range []struct {
		id     string
		number int64
	}{{"p-project", 124}, {"q-project", 123}, {"Q", 5}, {"q-project", 0}} {
		if err := s.PutProject(p.id, p.number); err == nil {
			t.Errorf("PutProject(%q, %d) succeeded", p.id, p.number)
		}
	}
	if err := s.PutProject("p-project", 123); err != nil {
		t.Errorf("putting a held project again = %v", err)
	}
}

func TestUndeleteWindowRestartsWithEachDelete(t *testing.T) {
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	s := iam.New(iam.WithProject("p-project", 123), iam.WithClock(func() time.Time { return now }))
	sa, err := s.PutServiceAccount("p-project", "deployer", iam.ServiceAccount{})
	if err != nil {
		t.Fatal(err)
	}
	undelete := "/v1/projects/-/serviceAccounts/" + sa.UniqueID + ":undelete"
	for _, step := range []struct {
		days         int
		method, path string
		want         int
	}{
		{0, http.MethodDelete, account, http.StatusOK},
		{1, http.MethodPost, undelete, http.StatusOK},
		{2, http.MethodDelete, account, http.StatusOK},
		{31, http.MethodPost, undelete, http.StatusOK},
		{31, http.MethodDelete, account, http.StatusOK},
		{61, http.MethodPost, undelete, http.StatusForbidden},
	} {
		now = time.Date(2026, 3, 1+step.days, 0, 0, 0, 0, time.UTC)
		if code, got := do(t, s, step.method, step.path, `{}`); code != step.want {
			t.Fatalf("%s %s on day %d = %d %v, want %d", step.method, step.path, step.days, code, got, step.want)
		}
	}
}

func TestEmail(t *testing.T) {
	if got := iam.Email("deployer", "p-project"); got != email {
		t.Errorf("Email = %q", got)
	}
}

func TestResourceManagerProjectByNumber(t *testing.T) {
	rm := resourcemanager.New(resourcemanager.WithProject("linked-project", 777))
	s := iam.New(iam.WithResourceManager(rm))
	sa, err := s.PutServiceAccount("777", "abcdef", iam.ServiceAccount{})
	if err != nil || sa.ProjectID != "linked-project" {
		t.Fatalf("PutServiceAccount = %+v, %v", sa, err)
	}
	if code, got := do(t, s, http.MethodGet, "/v1/projects/777/serviceAccounts/"+sa.Email, ""); code != http.StatusOK {
		t.Errorf("get by project number = %d %v", code, got)
	}
}

func TestFailOperationRejects(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "iam.projects.serviceAccounts.create", Fault: fault.FailOperation(http.StatusInternalServerError)})
	s := iam.New(iam.WithProject("p-project", 123), iam.WithFaults(faults))
	if code, _ := do(t, s, http.MethodPost, accounts, `{"accountId":"deployer"}`); code != http.StatusInternalServerError {
		t.Errorf("create = %d, want 500", code)
	}
	if len(s.ServiceAccounts()) != 0 {
		t.Error("a create failed as an operation took effect")
	}
}
