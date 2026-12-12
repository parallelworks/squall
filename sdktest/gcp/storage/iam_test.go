package storage_test

import (
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"cloud.google.com/go/iam"
	"cloud.google.com/go/iam/apiv1/iampb"
	gcs "cloud.google.com/go/storage"
	"google.golang.org/genproto/googleapis/type/expr"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/storage"
)

const reader = "serviceAccount:reader@my-project.iam.gserviceaccount.com"

func TestBucketPolicyReadModifyWrite(t *testing.T) {
	s := storage.New()
	c := newClient(t, s)
	if err := c.Bucket("acl-bucket").Create(t.Context(), project, nil); err != nil {
		t.Fatal(err)
	}
	h := c.Bucket("acl-bucket").IAM()
	p, err := h.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Members("roles/storage.legacyBucketOwner"); !slices.Equal(got, []string{"projectEditor:" + project, "projectOwner:" + project}) {
		t.Errorf("legacyBucketOwner = %v", got)
	}
	if got := p.Members("roles/storage.legacyBucketReader"); !slices.Equal(got, []string{"projectViewer:" + project}) {
		t.Errorf("legacyBucketReader = %v", got)
	}
	if got := p.Roles(); len(got) != 2 {
		t.Errorf("a bucket without uniform access has roles %v, want only the legacy bucket ones", got)
	}

	p.Add(reader, "roles/storage.objectViewer")
	p.Add("group:team@example.com", "roles/storage.legacyBucketWriter")
	if err := h.SetPolicy(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	got, err := h.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasRole(reader, "roles/storage.objectViewer") || !got.HasRole("group:team@example.com", "roles/storage.legacyBucketWriter") || len(got.Roles()) != 4 {
		t.Errorf("policy read back = %v", got.InternalProto)
	}
	stored, ok := s.BucketPolicy("acl-bucket")
	if !ok || stored.ResourceID != "projects/_/buckets/acl-bucket" || stored.Kind != "storage#policy" || stored.Version != 1 || stored.Etag != "CAI=" {
		t.Errorf("BucketPolicy() = %+v, %v", stored, ok)
	}

	uniformBucket(t, c, "uniform-bucket")
	up, err := c.Bucket("uniform-bucket").IAM().Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !up.HasRole("projectOwner:"+project, "roles/storage.legacyObjectOwner") || !up.HasRole("projectViewer:"+project, "roles/storage.legacyObjectReader") {
		t.Errorf("a bucket created with uniform access lacks the legacy object roles: %v", up.InternalProto)
	}
}

func TestStalePolicyEtagFails(t *testing.T) {
	c := newClient(t, storage.New())
	if err := c.Bucket("acl-bucket").Create(t.Context(), project, nil); err != nil {
		t.Fatal(err)
	}
	h := c.Bucket("acl-bucket").IAM()
	p, err := h.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p.Add(reader, "roles/storage.objectViewer")
	if err := h.SetPolicy(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	p.Add("user:late@example.com", "roles/storage.objectViewer")
	wantErr(t, "a set with a stale etag", h.SetPolicy(t.Context(), p), http.StatusPreconditionFailed, "conditionNotMet", "pre-conditions")
	got, err := h.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.HasRole("user:late@example.com", "roles/storage.objectViewer") {
		t.Error("the refused set took effect")
	}
}

func TestSetPolicyFaults(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "storage.buckets.setIamPolicy", Resource: "b/acl-bucket", Nth: 1, Fault: fault.Unavailable()})
	s := storage.New(storage.WithFaults(faults))
	c := newClient(t, s)
	if err := c.Bucket("acl-bucket").Create(t.Context(), project, nil); err != nil {
		t.Fatal(err)
	}
	h := c.Bucket("acl-bucket").IAM()
	p, err := h.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p.Add(reader, "roles/storage.objectViewer")
	if err := h.SetPolicy(t.Context(), p); err != nil {
		t.Fatalf("the client retries a set with an etag past a 503: %v", err)
	}
	if got := faults.Injected(); len(got) != 1 {
		t.Errorf("faults = %v", got)
	}
	if stored, _ := s.BucketPolicy("acl-bucket"); !slices.ContainsFunc(stored.Bindings, func(b storage.Binding) bool { return slices.Contains(b.Members, reader) }) {
		t.Errorf("policy = %+v", stored)
	}

	faults.Add(fault.Rule{Method: "storage.buckets.setIamPolicy", Nth: 1, Fault: fault.LoseResponse()})
	p, err = h.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p.Add("user:lost@example.com", "roles/storage.objectViewer")
	err = h.SetPolicy(t.Context(), p)
	wantErr(t, "a set whose response was lost, retried by the client with the etag it took effect under", err, http.StatusPreconditionFailed, "conditionNotMet", "pre-conditions")
	got, err := h.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasRole("user:lost@example.com", "roles/storage.objectViewer") {
		t.Error("the set whose response was lost did not take effect")
	}
}

// A service account just made is not yet known to IAM everywhere, so a
// bucket policy naming it is refused until it propagates; callers retry.
func TestNewServiceAccountPropagates(t *testing.T) {
	var lookups atomic.Int32
	s := storage.New(storage.WithServiceAccountLookup(func(email string) bool {
		return email != "fresh@my-project.iam.gserviceaccount.com" || lookups.Add(1) > 2
	}))
	c := newClient(t, s)
	if err := c.Bucket("acl-bucket").Create(t.Context(), project, nil); err != nil {
		t.Fatal(err)
	}
	h := c.Bucket("acl-bucket").IAM()
	var errs []error
	for range 5 {
		p, err := h.Policy(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		p.Add("serviceAccount:fresh@my-project.iam.gserviceaccount.com", "roles/storage.objectViewer")
		if err = h.SetPolicy(t.Context(), p); err == nil {
			break
		}
		errs = append(errs, err)
	}
	if len(errs) != 2 {
		t.Fatalf("%d sets failed before the account propagated, want 2: %v", len(errs), errs)
	}
	for _, err := range errs {
		wantErr(t, "a set naming the new account", err, http.StatusBadRequest, "invalid", "Service account fresh@my-project.iam.gserviceaccount.com does not exist.")
	}
	got, err := h.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasRole("serviceAccount:fresh@my-project.iam.gserviceaccount.com", "roles/storage.objectViewer") {
		t.Errorf("policy = %v", got.InternalProto)
	}
}

func TestPolicyConditionsNeedUniformAccess(t *testing.T) {
	c := newClient(t, storage.New())
	if err := c.Bucket("acl-bucket").Create(t.Context(), project, nil); err != nil {
		t.Fatal(err)
	}
	condition := func(h *iam.Handle3) *iam.Policy3 {
		t.Helper()
		p, err := h.Policy(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		p.Bindings = append(p.Bindings, &iampb.Binding{
			Role: "roles/storage.objectViewer", Members: []string{reader},
			Condition: &expr.Expr{Title: "prefix", Expression: `resource.name.startsWith("projects/_/buckets/b/objects/reports/")`},
		})
		return p
	}
	h := c.Bucket("acl-bucket").IAM().V3()
	wantErr(t, "a condition on a bucket without uniform access", h.SetPolicy(t.Context(), condition(h)), http.StatusBadRequest, "invalid", "uniform bucket-level access")

	uniformBucket(t, c, "uniform-bucket")
	h = c.Bucket("uniform-bucket").IAM().V3()
	if err := h.SetPolicy(t.Context(), condition(h)); err != nil {
		t.Fatal(err)
	}
	p, err := h.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if p.Bindings[len(p.Bindings)-1].GetCondition().GetTitle() != "prefix" {
		t.Errorf("policy = %v", p.Bindings)
	}
	_, err = c.Bucket("uniform-bucket").IAM().Policy(t.Context())
	wantErr(t, "reading a conditional policy at version 1", err, http.StatusBadRequest, "invalid", "optionsRequestedPolicyVersion 3")
	_, err = c.Bucket("uniform-bucket").Update(t.Context(), gcs.BucketAttrsToUpdate{UniformBucketLevelAccess: &gcs.UniformBucketLevelAccess{Enabled: false}})
	wantErr(t, "turning uniform access off with a conditional policy", err, http.StatusBadRequest, "invalid", "conditions")
}

func TestPolicyRefusesWhatCloudStorageRefuses(t *testing.T) {
	c := newClient(t, storage.New())
	attrs := &gcs.BucketAttrs{PublicAccessPrevention: gcs.PublicAccessPreventionEnforced}
	if err := c.Bucket("private").Create(t.Context(), project, attrs); err != nil {
		t.Fatal(err)
	}
	h := c.Bucket("private").IAM()
	for _, tc := range []struct {
		member, role string
		code         int
		reason       string
	}{
		{"allUsers", "roles/storage.objectViewer", http.StatusPreconditionFailed, "conditionNotMet"},
		{"jane", "roles/storage.objectViewer", http.StatusBadRequest, "invalid"},
		{"user:jane", "roles/storage.objectViewer", http.StatusBadRequest, "invalid"},
		{"user:jane@example.com", "roles/viewer", http.StatusBadRequest, "invalid"},
		{"user:jane@example.com", "storage.objectViewer", http.StatusBadRequest, "invalid"},
	} {
		p, err := h.Policy(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		p.Add(tc.member, iam.RoleName(tc.role))
		wantErr(t, "granting "+tc.role+" to "+tc.member, h.SetPolicy(t.Context(), p), tc.code, tc.reason, "")
	}
	p, err := h.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p.Add("domain:example.com", "projects/my-project/roles/bucketReader")
	if err := h.SetPolicy(t.Context(), p); err != nil {
		t.Errorf("granting a custom role to a domain: %v", err)
	}
}

func TestPolicyChecksBucketIamPermissions(t *testing.T) {
	policy := access.Allow("storage.buckets.create", "storage.buckets.getIamPolicy", "storage.objects.list")
	s := storage.New(storage.WithPolicy(policy))
	c := newClient(t, s)
	if err := c.Bucket("acl-bucket").Create(t.Context(), project, nil); err != nil {
		t.Fatal(err)
	}
	h := c.Bucket("acl-bucket").IAM()
	p, err := h.Policy(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p.Add(reader, "roles/storage.objectViewer")
	wantErr(t, "a set without permission", h.SetPolicy(t.Context(), p), http.StatusForbidden, "forbidden", "storage.buckets.setIamPolicy")
	if d := policy.Denials(); len(d) != 1 || d[0].Method != "storage.buckets.setIamPolicy" || d[0].Resource != "b/acl-bucket" {
		t.Errorf("Denials() = %+v", d)
	}

	held, err := h.TestPermissions(t.Context(), []string{"storage.objects.list", "storage.objects.get", "storage.buckets.getIamPolicy"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held, []string{"storage.objects.list", "storage.buckets.getIamPolicy"}) {
		t.Errorf("TestPermissions = %v", held)
	}
	_, err = h.TestPermissions(t.Context(), []string{"storage.buckets.create"})
	wantCode(t, "testing a project permission", err, http.StatusBadRequest)
}
