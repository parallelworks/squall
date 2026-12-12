package storage_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/storage"
)

const policyPath = "/storage/v1/b/iam-bucket/iam"

func iamBucket(t *testing.T, opts ...storage.Option) *storage.Server {
	t.Helper()
	s := storage.New(opts...)
	if _, err := s.PutBucket(storage.Bucket{Name: "iam-bucket", Project: "p"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestBucketPolicyShape(t *testing.T) {
	s := iamBucket(t)
	code, body := do(t, s, http.MethodGet, policyPath+"?optionsRequestedPolicyVersion=3&userProject=p", "", "")
	want := `{"kind":"storage#policy","resourceId":"projects/_/buckets/iam-bucket","version":1,"bindings":[` +
		`{"role":"roles/storage.legacyBucketOwner","members":["projectEditor:p","projectOwner:p"]},` +
		`{"role":"roles/storage.legacyBucketReader","members":["projectViewer:p"]}],"etag":"CAE="}`
	if code != http.StatusOK || body != want {
		t.Fatalf("get = %d %s, want %s", code, body, want)
	}
	code, body = do(t, s, http.MethodPut, policyPath, "application/json",
		`{"kind":"storage#policy","resourceId":"ignored","bindings":[{"role":"roles/storage.objectViewer","members":["allUsers"]}],"etag":"CAE="}`)
	if code != http.StatusOK || !strings.Contains(body, `"etag":"CAI="`) || !strings.Contains(body, `"resourceId":"projects/_/buckets/iam-bucket"`) {
		t.Fatalf("set = %d %s", code, body)
	}
	code, body = do(t, s, http.MethodPut, policyPath, "application/json", `{"bindings":[]}`)
	if code != http.StatusOK || body != `{"kind":"storage#policy","resourceId":"projects/_/buckets/iam-bucket","version":1,"etag":"CAM="}` {
		t.Fatalf("a set without an etag = %d %s", code, body)
	}
	code, body = do(t, s, http.MethodPut, policyPath, "application/json", `{"bindings":[],"etag":"CAE="}`)
	if code != http.StatusPreconditionFailed || !strings.Contains(body, `"reason":"conditionNotMet"`) {
		t.Fatalf("a set with a stale etag = %d %s", code, body)
	}
}

func TestBucketPolicyRequestsTheAPIRejects(t *testing.T) {
	s := iamBucket(t)
	if err := s.PutForeignBucket("not-mine"); err != nil {
		t.Fatal(err)
	}
	binding := func(role, member string) string {
		return `{"bindings":[{"role":"` + role + `","members":["` + member + `"]}]}`
	}
	for _, tc := range []struct {
		name, method, target, body string
		code                       int
		reason                     string
	}{
		{"version 2", http.MethodGet, policyPath + "?optionsRequestedPolicyVersion=2", "", http.StatusBadRequest, "invalid"},
		{"a version that is not a number", http.MethodGet, policyPath + "?optionsRequestedPolicyVersion=x", "", http.StatusBadRequest, "invalid"},
		{"an unknown parameter", http.MethodGet, policyPath + "?requestedPolicyVersion=3", "", http.StatusBadRequest, "invalid"},
		{"a missing bucket", http.MethodGet, "/storage/v1/b/nobody/iam", "", http.StatusNotFound, "notFound"},
		{"someone else's bucket", http.MethodPut, "/storage/v1/b/not-mine/iam", `{}`, http.StatusForbidden, "forbidden"},
		{"an unknown field", http.MethodPut, policyPath, `{"auditConfigs":[]}`, http.StatusBadRequest, "invalid"},
		{"set version 2", http.MethodPut, policyPath, `{"version":2}`, http.StatusBadRequest, "invalid"},
		{"a basic role", http.MethodPut, policyPath, binding("roles/viewer", "user:a@example.com"), http.StatusBadRequest, "invalid"},
		{"another service's role", http.MethodPut, policyPath, binding("roles/compute.admin", "user:a@example.com"), http.StatusBadRequest, "invalid"},
		{"a role without roles/", http.MethodPut, policyPath, binding("storage.admin", "user:a@example.com"), http.StatusBadRequest, "invalid"},
		{"a custom role without a name", http.MethodPut, policyPath, binding("projects/p/roles/", "user:a@example.com"), http.StatusBadRequest, "invalid"},
		{"a member without a type", http.MethodPut, policyPath, binding("roles/storage.admin", "a@example.com"), http.StatusBadRequest, "invalid"},
		{"a user without an email", http.MethodPut, policyPath, binding("roles/storage.admin", "user:a"), http.StatusBadRequest, "invalid"},
		{"an unknown member type", http.MethodPut, policyPath, binding("roles/storage.admin", "team:a"), http.StatusBadRequest, "invalid"},
		{"a binding without members", http.MethodPut, policyPath, `{"bindings":[{"role":"roles/storage.admin"}]}`, http.StatusBadRequest, "invalid"},
		{
			"a condition at version 1", http.MethodPut, policyPath,
			`{"bindings":[{"role":"roles/storage.admin","members":["user:a@example.com"],"condition":{"expression":"true"}}]}`, http.StatusBadRequest, "invalid",
		},
		{
			"a condition without uniform access", http.MethodPut, policyPath,
			`{"version":3,"bindings":[{"role":"roles/storage.admin","members":["user:a@example.com"],"condition":{"expression":"true"}}]}`, http.StatusBadRequest, "invalid",
		},
		{"no permissions to test", http.MethodGet, policyPath + "/testPermissions", "", http.StatusBadRequest, "required"},
		{"a project permission", http.MethodGet, policyPath + "/testPermissions?permissions=storage.buckets.list", "", http.StatusBadRequest, "invalid"},
		{"another service's permission", http.MethodGet, policyPath + "/testPermissions?permissions=compute.instances.get", "", http.StatusBadRequest, "invalid"},
		{"a wildcard", http.MethodGet, policyPath + "/testPermissions?permissions=storage.objects.*", "", http.StatusBadRequest, "invalid"},
		{"a missing bucket's permissions", http.MethodGet, "/storage/v1/b/nobody/iam/testPermissions?permissions=storage.objects.get", "", http.StatusNotFound, "notFound"},
		{"a managed folder's policy", http.MethodGet, "/storage/v1/b/iam-bucket/managedFolders/a%2F/iam", "", http.StatusNotFound, "notFound"},
		{"an object's policy", http.MethodGet, "/storage/v1/b/iam-bucket/o/a/iam", "", http.StatusNotFound, "notFound"},
	} {
		code, body := do(t, s, tc.method, tc.target, "application/json", tc.body)
		if code != tc.code || !strings.Contains(body, `"reason":"`+tc.reason+`"`) {
			t.Errorf("%s = %d %s, want %d %s", tc.name, code, body, tc.code, tc.reason)
		}
	}
	if p, _ := s.BucketPolicy("iam-bucket"); p.Etag != "CAE=" {
		t.Errorf("a refused set changed the policy: %+v", p)
	}
}

func TestConditionalBucketPolicy(t *testing.T) {
	s := storage.New()
	if _, err := s.PutBucket(storage.Bucket{Name: "iam-bucket", Project: "p", IamConfiguration: &storage.IamConfiguration{UniformBucketLevelAccess: storage.UniformBucketLevelAccess{Enabled: true}}}); err != nil {
		t.Fatal(err)
	}
	p, ok := s.BucketPolicy("iam-bucket")
	if !ok || len(p.Bindings) != 4 || p.Bindings[2].Role != "roles/storage.legacyObjectOwner" || p.Bindings[3].Role != "roles/storage.legacyObjectReader" {
		t.Fatalf("a uniform bucket's policy = %+v", p)
	}
	p.Version = 3
	p.Bindings = append(p.Bindings, storage.Binding{Role: "roles/storage.objectViewer", Members: []string{"group:g@example.com"}, Condition: &storage.Expr{Title: "t", Expression: "request.time < timestamp('2030-01-01T00:00:00Z')"}})
	set, err := s.PutBucketPolicy("iam-bucket", p)
	if err != nil || set.Version != 3 || set.Etag != "CAI=" {
		t.Fatalf("PutBucketPolicy = %+v, %v", set, err)
	}
	if code, body := do(t, s, http.MethodGet, policyPath, "", ""); code != http.StatusBadRequest {
		t.Errorf("get at version 1 = %d %s", code, body)
	}
	code, body := do(t, s, http.MethodGet, policyPath+"?optionsRequestedPolicyVersion=3", "", "")
	var got storage.IamPolicy
	if err := json.Unmarshal([]byte(body), &got); code != http.StatusOK || err != nil || got.Version != 3 || got.Bindings[4].Condition.Title != "t" {
		t.Fatalf("get at version 3 = %d %s", code, body)
	}
	off := `{"iamConfiguration":{"uniformBucketLevelAccess":{"enabled":false}}}`
	if code, body := do(t, s, http.MethodPatch, "/storage/v1/b/iam-bucket", "application/json", off); code != http.StatusBadRequest || !strings.Contains(body, "conditions") {
		t.Fatalf("turning uniform access off = %d %s", code, body)
	}
	set.Bindings = set.Bindings[:4]
	set.Version = 1
	if _, err := s.PutBucketPolicy("iam-bucket", set); err != nil {
		t.Fatal(err)
	}
	if code, body := do(t, s, http.MethodPatch, "/storage/v1/b/iam-bucket", "application/json", off); code != http.StatusOK {
		t.Fatalf("turning uniform access off without conditions = %d %s", code, body)
	}
	if p, _ := s.BucketPolicy("iam-bucket"); len(p.Bindings) != 4 {
		t.Errorf("turning uniform access off changed the policy: %+v", p)
	}
}

func TestPublicAccessPreventionRefusesPublicMembers(t *testing.T) {
	s := storage.New()
	b := storage.Bucket{Name: "iam-bucket", Project: "p", IamConfiguration: &storage.IamConfiguration{PublicAccessPrevention: "inherited"}}
	if _, err := s.PutBucket(b); err != nil {
		t.Fatal(err)
	}
	public := `{"bindings":[{"role":"roles/storage.objectViewer","members":["allUsers"]}]}`
	if code, body := do(t, s, http.MethodPut, policyPath, "application/json", public); code != http.StatusOK {
		t.Fatalf("a public grant while inherited = %d %s", code, body)
	}
	if code, body := do(t, s, http.MethodPatch, "/storage/v1/b/iam-bucket", "application/json", `{"iamConfiguration":{"publicAccessPrevention":"enforced"}}`); code != http.StatusOK {
		t.Fatalf("enforce = %d %s", code, body)
	}
	if code, body := do(t, s, http.MethodPut, policyPath, "application/json", public); code != http.StatusOK {
		t.Errorf("keeping an existing public grant = %d %s", code, body)
	}
	code, body := do(t, s, http.MethodPut, policyPath, "application/json", `{"bindings":[{"role":"roles/storage.objectViewer","members":["allUsers","allAuthenticatedUsers"]}]}`)
	if code != http.StatusPreconditionFailed || !strings.Contains(body, "Public access prevention") {
		t.Errorf("adding a public grant = %d %s", code, body)
	}
}

func TestPolicySurvivesSoftDeleteAndRestore(t *testing.T) {
	s := iamBucket(t)
	if _, err := s.PutBucketPolicy("iam-bucket", storage.IamPolicy{Bindings: []storage.Binding{{Role: "roles/storage.admin", Members: []string{"user:a@example.com"}}}}); err != nil {
		t.Fatal(err)
	}
	b, _ := s.LookupBucket("iam-bucket")
	if code, body := do(t, s, http.MethodDelete, "/storage/v1/b/iam-bucket", "", ""); code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", code, body)
	}
	if _, ok := s.BucketPolicy("iam-bucket"); ok {
		t.Fatal("a deleted bucket has a policy")
	}
	if code, body := do(t, s, http.MethodPost, "/storage/v1/b/iam-bucket/restore?generation="+strconv.FormatInt(b.Generation, 10), "", ""); code != http.StatusOK {
		t.Fatalf("restore = %d %s", code, body)
	}
	if p, ok := s.BucketPolicy("iam-bucket"); !ok || len(p.Bindings) != 1 || p.Bindings[0].Role != "roles/storage.admin" || p.Etag != "CAI=" {
		t.Errorf("restored policy = %+v", p)
	}
}

func TestTestIamPermissionsAnswersFromThePolicy(t *testing.T) {
	policy := access.Allow("storage.objects.get", "storage.buckets.getIamPolicy")
	s := iamBucket(t, storage.WithPolicy(policy))
	if err := s.PutForeignBucket("not-mine"); err != nil {
		t.Fatal(err)
	}
	code, body := do(t, s, http.MethodGet, policyPath+"/testPermissions?permissions=storage.objects.get&permissions=storage.objects.delete&permissions=storage.objects.get", "", "")
	if code != http.StatusOK || body != `{"kind":"storage#testIamPermissionsResponse","permissions":["storage.objects.get"]}` {
		t.Errorf("testPermissions = %d %s", code, body)
	}
	code, body = do(t, s, http.MethodGet, "/storage/v1/b/not-mine/iam/testPermissions?permissions=storage.objects.get", "", "")
	if code != http.StatusOK || body != `{"kind":"storage#testIamPermissionsResponse"}` {
		t.Errorf("someone else's bucket = %d %s", code, body)
	}
	if len(policy.Denials()) != 0 || len(policy.Used()) != 0 {
		t.Errorf("testIamPermissions needed %v or was denied %v", policy.Used(), policy.Denials())
	}
	all := iamBucket(t)
	if _, body := do(t, all, http.MethodGet, policyPath+"/testPermissions?permissions=storage.managedFolders.setIamPolicy", "", ""); !strings.Contains(body, "storage.managedFolders.setIamPolicy") {
		t.Errorf("without a policy = %s", body)
	}
}

func TestPolicyCallsFaultByBucket(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "storage.buckets.getIamPolicy", Resource: "b/iam-bucket", Fault: fault.FailOperation(http.StatusInternalServerError)})
	s := iamBucket(t, storage.WithFaults(faults))
	if code, _ := do(t, s, http.MethodGet, policyPath, "", ""); code != http.StatusInternalServerError {
		t.Errorf("get = %d, want 500", code)
	}
	faults = fault.New().Add(fault.Rule{Method: "storage.buckets.setIamPolicy", Nth: 1, Fault: fault.FailAfter(http.StatusServiceUnavailable)})
	s = iamBucket(t, storage.WithFaults(faults))
	if code, _ := do(t, s, http.MethodPut, policyPath, "application/json", `{"bindings":[],"etag":"CAE="}`); code != http.StatusServiceUnavailable {
		t.Errorf("set = %d, want 503", code)
	}
	if p, _ := s.BucketPolicy("iam-bucket"); p.Etag != "CAI=" || len(p.Bindings) != 0 {
		t.Errorf("the set that failed after taking effect left %+v", p)
	}
}

func TestServiceAccountLookup(t *testing.T) {
	var asked []string
	known := map[string]bool{"known@p.iam.gserviceaccount.com": true}
	s := iamBucket(t, storage.WithServiceAccountLookup(func(email string) bool {
		asked = append(asked, email)
		return known[email]
	}))
	set := func(members ...string) (int, string) {
		b, _ := json.Marshal(storage.IamPolicy{Bindings: []storage.Binding{
			{Role: "roles/storage.objectViewer", Members: members},
			{Role: "roles/storage.objectCreator", Members: members},
		}})
		return do(t, s, http.MethodPut, policyPath, "application/json", string(b))
	}
	code, body := set("serviceAccount:known@p.iam.gserviceaccount.com", "deleted:serviceAccount:gone@p.iam.gserviceaccount.com", "user:a@example.com")
	if code != http.StatusOK || !slices.Equal(asked, []string{"known@p.iam.gserviceaccount.com"}) {
		t.Fatalf("set = %d %s, asked about %v", code, body, asked)
	}
	asked = nil
	code, body = set("serviceAccount:known@p.iam.gserviceaccount.com", "serviceAccount:new@p.iam.gserviceaccount.com", "serviceAccount:later@p.iam.gserviceaccount.com")
	want := `{"error":{"code":400,"message":"Service account new@p.iam.gserviceaccount.com does not exist.","errors":[{"message":"Service account new@p.iam.gserviceaccount.com does not exist.","domain":"global","reason":"invalid"}]}}`
	if code != http.StatusBadRequest || body != want {
		t.Fatalf("set naming an unknown account = %d %s, want %s", code, body, want)
	}
	if !slices.Equal(asked, []string{"known@p.iam.gserviceaccount.com", "new@p.iam.gserviceaccount.com"}) {
		t.Errorf("asked about %v, want the known account and then the first unknown one", asked)
	}
	if p, _ := s.BucketPolicy("iam-bucket"); p.Etag != "CAI=" {
		t.Errorf("the refused set changed the policy: %+v", p)
	}
	asked = nil
	if code, _ := set("serviceAccount:bad"); code != http.StatusBadRequest || len(asked) != 0 {
		t.Errorf("a malformed member = %d, asked about %v, want 400 before any lookup", code, asked)
	}
	if _, err := s.PutBucketPolicy("iam-bucket", storage.IamPolicy{Bindings: []storage.Binding{{Role: "roles/storage.admin", Members: []string{"serviceAccount:seeded@p.iam.gserviceaccount.com"}}}}); err != nil || len(asked) != 0 {
		t.Errorf("PutBucketPolicy = %v, asked about %v, want no lookup", err, asked)
	}
}

func TestPutBucketPolicyRefusesWhatSetRefuses(t *testing.T) {
	s := iamBucket(t)
	for _, p := range []storage.IamPolicy{
		{Etag: "CAI="},
		{Bindings: []storage.Binding{{Role: "roles/owner", Members: []string{"user:a@example.com"}}}},
		{Version: 3, Bindings: []storage.Binding{{Role: "roles/storage.admin", Members: []string{"user:a@example.com"}, Condition: &storage.Expr{Expression: "true"}}}},
	} {
		if _, err := s.PutBucketPolicy("iam-bucket", p); err == nil {
			t.Errorf("PutBucketPolicy(%+v) succeeded", p)
		}
	}
	if _, err := s.PutBucketPolicy("nobody", storage.IamPolicy{}); err == nil {
		t.Error("PutBucketPolicy on a missing bucket succeeded")
	}
	if _, ok := s.BucketPolicy("nobody"); ok {
		t.Error("a missing bucket has a policy")
	}
}
