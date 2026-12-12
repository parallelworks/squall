package iam_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/googleapi"
	iamapi "google.golang.org/api/iam/v1"
	"google.golang.org/api/option"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/gcp/iam"
	"github.com/parallelworks/squall/gcp/resourcemanager"
)

const (
	project = "my-project"
	number  = 123456789
)

func setup(t *testing.T, opts ...iam.Option) (*iam.Server, *iamapi.Service) {
	t.Helper()
	s := iam.New(append([]iam.Option{iam.WithProject(project, number)}, opts...)...)
	return s, client(t, s)
}

func client(t *testing.T, h http.Handler) *iamapi.Service {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := iamapi.NewService(t.Context(), option.WithEndpoint(srv.URL), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// apiError returns err's HTTP status and google.rpc.Code name, or 0 and "".
func apiError(err error) (int, string) {
	e, ok := errors.AsType[*googleapi.Error](err)
	if !ok {
		return 0, ""
	}
	var body struct {
		Error struct{ Status string }
	}
	_ = json.Unmarshal([]byte(e.Body), &body)
	return e.Code, body.Error.Status
}

func create(t *testing.T, c *iamapi.Service, id, displayName string) *iamapi.ServiceAccount {
	t.Helper()
	sa, err := c.Projects.ServiceAccounts.Create("projects/"+project, &iamapi.CreateServiceAccountRequest{
		AccountId:      id,
		ServiceAccount: &iamapi.ServiceAccount{DisplayName: displayName},
	}).Context(t.Context()).Do()
	if err != nil {
		t.Fatalf("create %s: %v", id, err)
	}
	return sa
}

func TestCreateAndGetByEveryName(t *testing.T) {
	s, c := setup(t)
	sa := create(t, c, "mgmt-r1", "Service Account for Bucket b")
	const email = "mgmt-r1@my-project.iam.gserviceaccount.com"
	if sa.Email != email || sa.Name != "projects/my-project/serviceAccounts/"+email || sa.ProjectId != project ||
		sa.DisplayName != "Service Account for Bucket b" || len(sa.UniqueId) != 21 || sa.Oauth2ClientId != sa.UniqueId || sa.Etag == "" || sa.Disabled {
		t.Fatalf("create = %+v", sa)
	}
	for _, name := range []string{
		"projects/my-project/serviceAccounts/" + email,
		"projects/-/serviceAccounts/" + email,
		"projects/my-project/serviceAccounts/" + sa.UniqueId,
		"projects/-/serviceAccounts/" + sa.UniqueId,
		"projects/123456789/serviceAccounts/" + email,
	} {
		got, err := c.Projects.ServiceAccounts.Get(name).Context(t.Context()).Do()
		if err != nil {
			t.Fatalf("get %s: %v", name, err)
		}
		if got.Name != sa.Name || got.UniqueId != sa.UniqueId || got.Email != email {
			t.Errorf("get %s = %+v", name, got)
		}
	}
	if got, ok := s.LookupServiceAccount(sa.UniqueId); !ok || got.Email != email {
		t.Errorf("LookupServiceAccount = %+v, %v", got, ok)
	}
}

func TestCreateConflictThenGet(t *testing.T) {
	_, c := setup(t)
	first := create(t, c, "mgmt-r1", "first")
	_, err := c.Projects.ServiceAccounts.Create("projects/"+project, &iamapi.CreateServiceAccountRequest{AccountId: "mgmt-r1"}).Context(t.Context()).Do()
	if code, status := apiError(err); code != http.StatusConflict || status != "ALREADY_EXISTS" ||
		!strings.Contains(err.Error(), "Service account mgmt-r1 already exists within project projects/my-project.") {
		t.Fatalf("second create = %v, want 409 ALREADY_EXISTS", err)
	}
	got, err := c.Projects.ServiceAccounts.Get("projects/my-project/serviceAccounts/" + first.Email).Context(t.Context()).Do()
	if err != nil || got.UniqueId != first.UniqueId || got.DisplayName != "first" {
		t.Errorf("get after the conflict = %+v, %v", got, err)
	}
}

func TestAccountIDRules(t *testing.T) {
	s, c := setup(t)
	for _, id := range []string{"ro-r1", "a234567890123456789012345678901", "1abcdef", "Abcdef", "abc_def", "abcdef-", ""} {
		_, err := c.Projects.ServiceAccounts.Create("projects/"+project, &iamapi.CreateServiceAccountRequest{AccountId: id}).Context(t.Context()).Do()
		if code, status := apiError(err); code != http.StatusBadRequest || status != "INVALID_ARGUMENT" {
			t.Errorf("create %q = %v, want 400 INVALID_ARGUMENT", id, err)
		}
	}
	for _, id := range []string{"abcdef", "a23456789012345678901234567890", "a-b-c-1"} {
		create(t, c, id, "")
	}
	if got := len(s.ServiceAccounts()); got != 3 {
		t.Errorf("%d accounts, want 3", got)
	}
}

func TestUnknownAccounts(t *testing.T) {
	_, c := setup(t)
	const email = "missing@my-project.iam.gserviceaccount.com"
	_, err := c.Projects.ServiceAccounts.Get("projects/my-project/serviceAccounts/" + email).Context(t.Context()).Do()
	if code, status := apiError(err); code != http.StatusNotFound || status != "NOT_FOUND" {
		t.Errorf("get in the project = %v, want 404 NOT_FOUND", err)
	}
	_, err = c.Projects.ServiceAccounts.Get("projects/my-project/serviceAccounts/100000000000000000042").Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusNotFound {
		t.Errorf("get by an unknown unique ID = %v, want 404", err)
	}
	_, err = c.Projects.ServiceAccounts.Get("projects/-/serviceAccounts/" + email).Context(t.Context()).Do()
	if code, status := apiError(err); code != http.StatusForbidden || status != "PERMISSION_DENIED" ||
		!strings.Contains(err.Error(), "Permission 'iam.serviceAccounts.get' denied on resource (or it may not exist).") {
		t.Errorf("get under projects/- = %v, want 403 PERMISSION_DENIED, as the API documents", err)
	}
	_, err = c.Projects.ServiceAccounts.Create("projects/other-project", &iamapi.CreateServiceAccountRequest{AccountId: "abcdef"}).Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusForbidden {
		t.Errorf("create in a project the server does not hold = %v, want 403", err)
	}
	_, err = c.Projects.ServiceAccounts.Get("projects/my-project/serviceAccounts/mgmt-r1").Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusBadRequest {
		t.Errorf("get by account ID = %v, want 400", err)
	}
	_, err = c.Projects.ServiceAccounts.Delete("projects/my-project/serviceAccounts/" + email).Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusNotFound {
		t.Errorf("delete = %v, want 404", err)
	}
}

func TestAccountInAnotherProject(t *testing.T) {
	_, c := setup(t, iam.WithProject("other-project", 42))
	sa := create(t, c, "abcdef", "")
	_, err := c.Projects.ServiceAccounts.Get("projects/other-project/serviceAccounts/" + sa.Email).Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusNotFound {
		t.Errorf("get under another project = %v, want 404", err)
	}
}

func TestListPages(t *testing.T) {
	_, c := setup(t, iam.WithProject("other-project", 42))
	var want []string
	for i := range 25 {
		want = append(want, create(t, c, fmt.Sprintf("account-%02d", i), "").Email)
	}
	if _, err := c.Projects.ServiceAccounts.Create("projects/other-project", &iamapi.CreateServiceAccountRequest{AccountId: "elsewhere"}).Context(t.Context()).Do(); err != nil {
		t.Fatal(err)
	}
	var got []string
	pages := 0
	err := c.Projects.ServiceAccounts.List("projects/"+project).PageSize(10).Pages(t.Context(), func(resp *iamapi.ListServiceAccountsResponse) error {
		pages++
		for _, sa := range resp.Accounts {
			got = append(got, sa.Email)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pages != 3 || !slices.Equal(got, want) {
		t.Errorf("%d pages of %v, want 3 of %v", pages, got, want)
	}
	resp, err := c.Projects.ServiceAccounts.List("projects/" + project).Context(t.Context()).Do()
	if err != nil || len(resp.Accounts) != 20 || resp.NextPageToken == "" {
		t.Errorf("a default page = %d accounts, token %q, %v", len(resp.Accounts), resp.NextPageToken, err)
	}
}

func TestDeleteAndUndelete(t *testing.T) {
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	s, c := setup(t, iam.WithClock(func() time.Time { return now }))
	sa := create(t, c, "mgmt-r1", "")
	name := "projects/my-project/serviceAccounts/" + sa.Email
	if _, err := c.Projects.ServiceAccounts.Delete(name).Context(t.Context()).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Projects.ServiceAccounts.Get(name).Context(t.Context()).Do(); func() int { code, _ := apiError(err); return code }() != http.StatusNotFound {
		t.Fatalf("get after delete = %v, want 404", err)
	}
	if _, ok := s.LookupServiceAccount(sa.Email); ok {
		t.Fatal("LookupServiceAccount found the deleted account")
	}
	got, err := c.Projects.ServiceAccounts.Undelete("projects/-/serviceAccounts/"+sa.UniqueId, &iamapi.UndeleteServiceAccountRequest{}).Context(t.Context()).Do()
	if err != nil || got.RestoredAccount.Email != sa.Email || got.RestoredAccount.UniqueId != sa.UniqueId {
		t.Fatalf("undelete = %+v, %v", got, err)
	}
	if _, err := c.Projects.ServiceAccounts.Delete(name).Context(t.Context()).Do(); err != nil {
		t.Fatal(err)
	}
	again := create(t, c, "mgmt-r1", "")
	if again.UniqueId == sa.UniqueId {
		t.Fatal("a new account under a deleted one's name has its unique ID")
	}
	_, err = c.Projects.ServiceAccounts.Undelete("projects/-/serviceAccounts/"+sa.UniqueId, &iamapi.UndeleteServiceAccountRequest{}).Context(t.Context()).Do()
	if code, status := apiError(err); code != http.StatusBadRequest || status != "FAILED_PRECONDITION" {
		t.Fatalf("undelete while the email is taken = %v, want 400 FAILED_PRECONDITION", err)
	}
	if _, err := c.Projects.ServiceAccounts.Delete(name).Context(t.Context()).Do(); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * 24 * time.Hour)
	_, err = c.Projects.ServiceAccounts.Undelete("projects/my-project/serviceAccounts/"+sa.UniqueId, &iamapi.UndeleteServiceAccountRequest{}).Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusNotFound {
		t.Errorf("undelete 30 days on = %v, want 404", err)
	}
}

func TestDisableAndEnable(t *testing.T) {
	s, c := setup(t)
	sa := create(t, c, "mgmt-r1", "")
	if _, err := c.Projects.ServiceAccounts.Disable("projects/-/serviceAccounts/"+sa.Email, &iamapi.DisableServiceAccountRequest{}).Context(t.Context()).Do(); err != nil {
		t.Fatal(err)
	}
	got, err := c.Projects.ServiceAccounts.Get(sa.Name).Context(t.Context()).Do()
	if err != nil || !got.Disabled {
		t.Fatalf("get after disable = %+v, %v", got, err)
	}
	if _, err := c.Projects.ServiceAccounts.Enable(sa.Name, &iamapi.EnableServiceAccountRequest{}).Context(t.Context()).Do(); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.LookupServiceAccount(sa.Email); got.Disabled {
		t.Error("the account is still disabled")
	}
}

func TestKeys(t *testing.T) {
	s, c := setup(t)
	sa := create(t, c, "deployer", "")
	expiring, err := s.PutKey(sa.Email, "", iam.Key{ValidAfterTime: "2026-01-01T00:00:00Z", ValidBeforeTime: "2026-04-01T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	const id = "0123456789abcdef0123456789abcdef01234567"
	if _, err := s.PutKey(sa.UniqueId, id, iam.Key{KeyOrigin: "USER_PROVIDED"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutKey(sa.Email, "", iam.Key{KeyType: "SYSTEM_MANAGED", ValidBeforeTime: "2026-02-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}

	key, err := c.Projects.ServiceAccounts.Keys.Get("projects/-/serviceAccounts/" + sa.Email + "/keys/" + id).Context(t.Context()).Do()
	if err != nil {
		t.Fatal(err)
	}
	if key.Name != sa.Name+"/keys/"+id || key.KeyType != "USER_MANAGED" || key.KeyOrigin != "USER_PROVIDED" || key.KeyAlgorithm != "KEY_ALG_RSA_2048" ||
		key.ValidBeforeTime != "9999-12-31T23:59:59Z" || key.ValidAfterTime == "" || key.PrivateKeyData != "" {
		t.Errorf("get = %+v", key)
	}

	resp, err := c.Projects.ServiceAccounts.Keys.List("projects/-/serviceAccounts/" + sa.Email).KeyTypes("USER_MANAGED").Context(t.Context()).Do()
	if err != nil {
		t.Fatal(err)
	}
	var before []string
	for _, k := range resp.Keys {
		if k.KeyType != "USER_MANAGED" {
			t.Errorf("listed %+v", k)
		}
		before = append(before, k.ValidBeforeTime)
	}
	slices.Sort(before)
	if !slices.Equal(before, []string{expiring.ValidBeforeTime, "9999-12-31T23:59:59Z"}) {
		t.Errorf("user-managed keys expire at %v", before)
	}
	all, err := c.Projects.ServiceAccounts.Keys.List(sa.Name).Context(t.Context()).Do()
	if err != nil || len(all.Keys) != 3 {
		t.Fatalf("list = %+v, %v", all, err)
	}
	_, err = c.Projects.ServiceAccounts.Keys.List(sa.Name).KeyTypes("KEY_TYPE_UNSPECIFIED").Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusBadRequest {
		t.Errorf("list with KEY_TYPE_UNSPECIFIED = %v, want 400", err)
	}

	_, err = c.Projects.ServiceAccounts.Keys.Get(sa.Name + "/keys/ffffffffffffffffffffffffffffffffffffffff").Context(t.Context()).Do()
	if code, status := apiError(err); code != http.StatusNotFound || status != "NOT_FOUND" {
		t.Errorf("get of an unknown key = %v, want 404 NOT_FOUND", err)
	}
	_, err = c.Projects.ServiceAccounts.Keys.Get("projects/-/serviceAccounts/missing@my-project.iam.gserviceaccount.com/keys/" + id).Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusForbidden {
		t.Errorf("get of a key under projects/- of an unknown account = %v, want 403", err)
	}

	if _, err := c.Projects.ServiceAccounts.Keys.Delete(sa.Name + "/keys/" + id).Context(t.Context()).Do(); err != nil {
		t.Fatal(err)
	}
	if got := s.Keys(sa.Email); len(got) != 2 || slices.ContainsFunc(got, func(k iam.Key) bool { return strings.HasSuffix(k.Name, id) }) {
		t.Errorf("Keys() after delete = %+v", got)
	}
}

// The create's response is lost, so the caller retries, gets 409 and reads
// the account an earlier attempt made, as provisioning code that names its
// accounts does.
func TestLostCreateResponse(t *testing.T) {
	faults := fault.New().Add(fault.Rule{
		Method:   "iam.projects.serviceAccounts.create",
		Resource: "projects/my-project/serviceAccounts/mgmt-r1@my-project.iam.gserviceaccount.com",
		Nth:      1,
		Fault:    fault.LoseResponse(),
	})
	s, c := setup(t, iam.WithFaults(faults))
	req := &iamapi.CreateServiceAccountRequest{AccountId: "mgmt-r1"}
	if _, err := c.Projects.ServiceAccounts.Create("projects/"+project, req).Context(t.Context()).Do(); err == nil {
		t.Fatal("create with a lost response succeeded")
	}
	_, err := c.Projects.ServiceAccounts.Create("projects/"+project, req).Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusConflict {
		t.Fatalf("retried create = %v, want 409", err)
	}
	sa, err := c.Projects.ServiceAccounts.Get("projects/my-project/serviceAccounts/mgmt-r1@my-project.iam.gserviceaccount.com").Context(t.Context()).Do()
	if err != nil {
		t.Fatal(err)
	}
	if got := s.ServiceAccounts(); len(got) != 1 || got[0].UniqueID != sa.UniqueId || len(faults.Injected()) != 1 {
		t.Errorf("accounts %+v, faults %v", got, faults.Injected())
	}
}

func TestFailedDeleteTookEffect(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "iam.projects.serviceAccounts.delete", Nth: 1, Fault: fault.FailAfter(http.StatusInternalServerError)})
	_, c := setup(t, iam.WithFaults(faults))
	sa := create(t, c, "mgmt-r1", "")
	_, err := c.Projects.ServiceAccounts.Delete(sa.Name).Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusInternalServerError {
		t.Fatalf("delete = %v, want 500", err)
	}
	_, err = c.Projects.ServiceAccounts.Get(sa.Name).Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusNotFound {
		t.Errorf("get after the failed delete = %v, want 404", err)
	}
}

func TestPolicyRefusals(t *testing.T) {
	policy := access.Allow("iam.serviceAccounts.create", "iam.serviceAccountKeys.list")
	s, c := setup(t, iam.WithPolicy(policy))
	sa := create(t, c, "mgmt-r1", "")
	_, err := c.Projects.ServiceAccounts.Delete(sa.Name).Context(t.Context()).Do()
	if code, status := apiError(err); code != http.StatusForbidden || status != "PERMISSION_DENIED" || !strings.Contains(err.Error(), "iam.serviceAccounts.delete") {
		t.Fatalf("delete without permission = %v", err)
	}
	if _, ok := s.LookupServiceAccount(sa.Email); !ok {
		t.Fatal("a refused delete took effect")
	}
	if _, err := c.Projects.ServiceAccounts.Keys.List(sa.Name).KeyTypes("USER_MANAGED").Context(t.Context()).Do(); err != nil {
		t.Fatal(err)
	}
	if got := policy.Unused(); len(got) != 0 {
		t.Errorf("Unused() = %v", got)
	}
	if d := policy.Denials(); len(d) != 1 || d[0].Method != "iam.projects.serviceAccounts.delete" || d[0].Missing[0] != "iam.serviceAccounts.delete" {
		t.Errorf("Denials() = %+v", d)
	}
}

func TestProjectsOfResourceManager(t *testing.T) {
	rm := resourcemanager.New(resourcemanager.WithProject("linked-project", 777))
	s := iam.New(iam.WithResourceManager(rm))
	c := client(t, s)
	sa, err := c.Projects.ServiceAccounts.Create("projects/777", &iamapi.CreateServiceAccountRequest{AccountId: "abcdef"}).Context(t.Context()).Do()
	if err != nil {
		t.Fatal(err)
	}
	if sa.Email != "abcdef@linked-project.iam.gserviceaccount.com" || sa.ProjectId != "linked-project" {
		t.Errorf("create by project number = %+v", sa)
	}
	if _, err := c.Projects.ServiceAccounts.List("projects/linked-project").Context(t.Context()).Do(); err != nil {
		t.Error(err)
	}
	_, err = c.Projects.ServiceAccounts.List("projects/" + project).Context(t.Context()).Do()
	if code, _ := apiError(err); code != http.StatusForbidden {
		t.Errorf("list in a project neither server holds = %v, want 403", err)
	}
}
