package iam_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/iam"
)

const (
	authorization = "AWS4-HMAC-SHA256 Credential=AKID/20260101/us-east-1/iam/aws4_request, SignedHeaders=host, Signature=0"
	trustPolicy   = `{"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Principal": {"Service": "ec2.amazonaws.com"}, "Action": "sts:AssumeRole"}]}`
)

// do sends one Query API call straight to s and returns the status and body.
func do(tb testing.TB, s *iam.Server, auth string, form url.Values) (int, string) {
	tb.Helper()
	req := httptest.NewRequestWithContext(tb.Context(), http.MethodPost, "/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func form(action string, kv ...string) url.Values {
	v := url.Values{"Action": {action}, "Version": {"2010-05-08"}}
	for i := 0; i < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

// tooManyTags is a CreateRole with 51 tags, keys that differ only in case among them.
func tooManyTags() url.Values {
	v := form("CreateRole", "RoleName", "r", "AssumeRolePolicyDocument", trustPolicy)
	for i := range 51 {
		n := strconv.Itoa(i + 1)
		key := "key" + strconv.Itoa(i/2)
		if i%2 == 1 {
			key = strings.ToUpper(key)
		}
		v.Set("Tags.member."+n+".Key", key)
		v.Set("Tags.member."+n+".Value", "v")
	}
	return v
}

func TestResponsesUseTheQueryShape(t *testing.T) {
	s := iam.New()
	code, body := do(t, s, authorization, form("CreateRole", "RoleName", "Builder", "AssumeRolePolicyDocument", trustPolicy, "Path", "/ci/"))
	for _, want := range []string{
		`<CreateRoleResponse xmlns="https://iam.amazonaws.com/doc/2010-05-08/"><CreateRoleResult><Role><Path>/ci/</Path><RoleName>Builder</RoleName><RoleId>AROA`,
		`<Arn>arn:aws:iam::123456789012:role/ci/Builder</Arn>`,
		`<AssumeRolePolicyDocument>%7B%22Version%22%3A%20%222012-10-17%22%2C%20`,
		`<MaxSessionDuration>3600</MaxSessionDuration></Role></CreateRoleResult><ResponseMetadata><RequestId>`,
	} {
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("create = %d %s, want %s", code, body, want)
		}
	}
	code, body = do(t, s, authorization, form("GetRole", "RoleName", "missing"))
	if want := `<ErrorResponse xmlns="https://iam.amazonaws.com/doc/2010-05-08/"><Error><Type>Sender</Type><Code>NoSuchEntity</Code>` +
		`<Message>The role with name missing cannot be found.</Message></Error><RequestId>`; code != http.StatusNotFound || !strings.Contains(body, want) {
		t.Fatalf("get = %d %s", code, body)
	}
	code, body = do(t, s, authorization, form("DeleteRole", "RoleName", "builder"))
	if want := `<DeleteRoleResponse xmlns="https://iam.amazonaws.com/doc/2010-05-08/"><ResponseMetadata><RequestId>`; code != http.StatusOK || !strings.Contains(body, want) {
		t.Fatalf("delete = %d %s", code, body)
	}
}

func TestRequestsTheServerCannotRead(t *testing.T) {
	s := iam.New()
	if code, body := do(t, s, authorization, form("CreateRole", "RoleName", "Existing", "AssumeRolePolicyDocument", trustPolicy)); code != http.StatusOK {
		t.Fatalf("create = %d %s", code, body)
	}
	simulate := func(kv ...string) url.Values {
		return form("SimulatePrincipalPolicy", append([]string{"PolicySourceArn", "arn:aws:iam::123456789012:role/Existing", "ActionNames.member.1", "ec2:RunInstances"}, kv...)...)
	}
	for _, tc := range []struct {
		name    string
		auth    string
		form    url.Values
		status  int
		code    string
		message string
	}{
		{"no credentials", "", form("GetRole", "RoleName", "Existing"), http.StatusForbidden, "MissingAuthenticationToken", ""},
		{"a malformed credential scope", "AWS4-HMAC-SHA256 Credential=AKID/us-east-1", form("GetRole"), http.StatusBadRequest, "IncompleteSignature", ""},
		{"no action", authorization, url.Values{"Version": {"2010-05-08"}}, http.StatusBadRequest, "MissingAction", ""},
		{"another version", authorization, url.Values{"Action": {"GetRole"}, "Version": {"2011-06-15"}}, http.StatusBadRequest, "InvalidParameterValue", ""},
		{"an unimplemented action", authorization, form("ListRoles"), http.StatusNotFound, "InvalidAction", "Could not find operation ListRoles"},
		{"an unsupported parameter", authorization, form("CreateRole", "RoleName", "r", "AssumeRolePolicyDocument", trustPolicy,
			"PermissionsBoundary", "arn:aws:iam::aws:policy/ReadOnlyAccess"), http.StatusBadRequest, "InvalidInput", "PermissionsBoundary"},
		{
			"missing parameters", authorization, form("CreateRole"), http.StatusBadRequest, "ValidationError",
			"2 validation errors detected: Value null at &#39;roleName&#39; failed to satisfy constraint: Member must not be null; Value null at &#39;assumeRolePolicyDocument&#39;",
		},
		{"a bad role name", authorization, form("GetRole", "RoleName", "has space"), http.StatusBadRequest, "ValidationError", "Member must satisfy regular expression pattern: [\\w+=,.@-]+"},
		{"a bad path", authorization, form("CreateRole", "RoleName", "r", "AssumeRolePolicyDocument", trustPolicy, "Path", "ci"), http.StatusBadRequest, "ValidationError", "at &#39;path&#39;"},
		{
			"a short session", authorization, form("CreateRole", "RoleName", "r", "AssumeRolePolicyDocument", trustPolicy, "MaxSessionDuration", "60"), http.StatusBadRequest,
			"ValidationError", "Member must have value greater than or equal to 3600",
		},
		{
			"a trust policy that is not JSON", authorization, form("CreateRole", "RoleName", "r", "AssumeRolePolicyDocument", "{"), http.StatusBadRequest,
			"MalformedPolicyDocument", "This policy contains invalid Json",
		},
		{"a trust policy with a resource", authorization, form("CreateRole", "RoleName", "r", "AssumeRolePolicyDocument",
			strings.Replace(trustPolicy, `"Action"`, `"Resource": "*", "Action"`, 1)), http.StatusBadRequest, "MalformedPolicyDocument", "Has prohibited field Resource"},
		{"a trust policy without a principal", authorization, form("CreateRole", "RoleName", "r", "AssumeRolePolicyDocument",
			`{"Statement": {"Effect": "Allow", "Action": "sts:AssumeRole"}}`), http.StatusBadRequest, "MalformedPolicyDocument", "Missing required field Principal"},
		{
			"a trust policy over the quota", authorization, form("CreateRole", "RoleName", "r", "AssumeRolePolicyDocument",
				strings.Replace(trustPolicy, `"sts:AssumeRole"`, `["sts:AssumeRole"`+strings.Repeat(`, "sts:TagSession"`, 200)+`]`, 1)), http.StatusConflict,
			"LimitExceeded", "Cannot exceed quota for ACLSizePerRole: 2048",
		},
		{
			"tags that differ in case", authorization, form("CreateRole", "RoleName", "r", "AssumeRolePolicyDocument", trustPolicy,
				"Tags.member.1.Key", "team", "Tags.member.1.Value", "a", "Tags.member.2.Key", "Team", "Tags.member.2.Value", "b"), http.StatusBadRequest,
			"InvalidInput", "Duplicate tag keys found",
		},
		{
			"too many tags", authorization, tooManyTags(), http.StatusBadRequest,
			"ValidationError", "1 validation error detected: Value at &#39;tags&#39; failed to satisfy constraint: Member must have length less than or equal to 50",
		},
		{
			"a tag without a value", authorization, form("CreateRole", "RoleName", "r", "AssumeRolePolicyDocument", trustPolicy, "Tags.member.1.Key", "team"),
			http.StatusBadRequest, "ValidationError", "Value null at &#39;tags.1.member.value&#39;",
		},
		{
			"an existing role", authorization, form("CreateRole", "RoleName", "EXISTING", "AssumeRolePolicyDocument", trustPolicy), http.StatusConflict,
			"EntityAlreadyExists", "Role with name EXISTING already exists.",
		},
		{
			"a malformed policy ARN", authorization, form("AttachRolePolicy", "RoleName", "Existing", "PolicyArn", "arn:aws:s3:::bucket/policy"),
			http.StatusBadRequest, "InvalidInput", "ARN arn:aws:s3:::bucket/policy is not valid.",
		},
		{
			"a customer policy nobody put", authorization, form("AttachRolePolicy", "RoleName", "Existing", "PolicyArn", "arn:aws:iam::123456789012:policy/Mine"),
			http.StatusNotFound, "NoSuchEntity", "Policy arn:aws:iam::123456789012:policy/Mine does not exist or is not attachable.",
		},
		{
			"another account's policy", authorization, form("AttachRolePolicy", "RoleName", "Existing", "PolicyArn", "arn:aws:iam::111122223333:policy/Theirs"),
			http.StatusNotFound, "NoSuchEntity", "",
		},
		{
			"a policy that is not attached", authorization, form("DetachRolePolicy", "RoleName", "Existing", "PolicyArn", "arn:aws:iam::aws:policy/ReadOnlyAccess"),
			http.StatusNotFound, "NoSuchEntity", "Policy arn:aws:iam::aws:policy/ReadOnlyAccess was not found.",
		},
		{"a list of a missing role", authorization, form("ListAttachedRolePolicies", "RoleName", "missing"), http.StatusNotFound, "NoSuchEntity", ""},
		{"a bad list marker", authorization, form("ListAttachedRolePolicies", "RoleName", "Existing", "Marker", "!!"), http.StatusBadRequest, "InvalidInput", ""},
		{
			"no action names", authorization, form("SimulatePrincipalPolicy", "PolicySourceArn", "arn:aws:iam::123456789012:role/Existing"), http.StatusBadRequest,
			"ValidationError", "Value null at &#39;actionNames&#39;",
		},
		{"a wildcard action", authorization, simulate("ActionNames.member.2", "ec2:Describe*"), http.StatusBadRequest, "InvalidInput", "ec2:Describe*"},
		{"an action without a service", authorization, simulate("ActionNames.member.2", "RunInstances"), http.StatusBadRequest, "InvalidInput", ""},
		{
			"an assumed role", authorization, simulate("PolicySourceArn", "arn:aws:sts::123456789012:assumed-role/Existing/session"), http.StatusBadRequest,
			"InvalidInput", "does not clearly define entity type and name",
		},
		{
			"an unknown user", authorization, simulate("PolicySourceArn", "arn:aws:iam::123456789012:user/nobody"), http.StatusNotFound,
			"NoSuchEntity", "The user with name nobody cannot be found.",
		},
		{"another account's role", authorization, simulate("PolicySourceArn", "arn:aws:iam::111122223333:role/Existing"), http.StatusNotFound, "NoSuchEntity", ""},
		{"a resource", authorization, simulate("ResourceArns.member.1", "*"), http.StatusBadRequest, "InvalidInput", "ResourceArns.member.1"},
		{"too many items", authorization, simulate("MaxItems", "1001"), http.StatusBadRequest, "ValidationError", "less than or equal to 1000"},
		{"a bad simulation marker", authorization, simulate("Marker", "MQ"), http.StatusBadRequest, "InvalidInput", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := do(t, s, tc.auth, tc.form)
			if code != tc.status || !strings.Contains(body, "<Code>"+tc.code+"</Code>") || !strings.Contains(body, tc.message) {
				t.Fatalf("= %d %s, want %d %s %q", code, body, tc.status, tc.code, tc.message)
			}
		})
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/roles", http.NoBody)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "<Code>InvalidAction</Code>") {
		t.Fatalf("GET /roles = %d %s", rec.Code, rec.Body)
	}
}

func TestSimulationPagesAHundredResultsByDefault(t *testing.T) {
	s := iam.New(iam.WithPrincipal("arn:aws:iam::123456789012:user/ci", access.Allow("ec2:*")))
	f := form("SimulatePrincipalPolicy", "PolicySourceArn", "arn:aws:iam::123456789012:user/division/CI")
	for i := range 150 {
		service := "ec2"
		if i%2 == 1 {
			service = "s3"
		}
		f.Set("ActionNames.member."+strconv.Itoa(i+1), service+":Action"+strconv.Itoa(i))
	}
	code, body := do(t, s, authorization, f)
	if code != http.StatusOK || strings.Count(body, "<EvalActionName>") != 100 || !strings.Contains(body, "<IsTruncated>true</IsTruncated>") {
		t.Fatalf("first page = %d %s", code, body)
	}
	for _, want := range []string{
		"<EvalActionName>ec2:Action0</EvalActionName><EvalResourceName>*</EvalResourceName><EvalDecision>allowed</EvalDecision><MatchedStatements></MatchedStatements><MissingContextValues></MissingContextValues>",
		"<EvalActionName>s3:Action1</EvalActionName><EvalResourceName>*</EvalResourceName><EvalDecision>implicitDeny</EvalDecision>",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("first page = %s, want %s", body, want)
		}
	}
	marker := body[strings.Index(body, "<Marker>")+len("<Marker>") : strings.Index(body, "</Marker>")]
	f.Set("Marker", marker)
	code, body = do(t, s, authorization, f)
	if code != http.StatusOK || strings.Count(body, "<EvalActionName>") != 50 || !strings.Contains(body, "<EvalActionName>ec2:Action100</EvalActionName>") ||
		!strings.Contains(body, "<IsTruncated>false</IsTruncated>") || strings.Contains(body, "<Marker>") {
		t.Fatalf("second page = %d %s", code, body)
	}
}

func TestSeedingRefusesWhatTheAPIWould(t *testing.T) {
	s := iam.New(iam.WithAccount("111122223333"), iam.WithAttachedPolicyLimit(1))
	r, err := s.PutRole(iam.Role{Name: "Seeded", AssumeRolePolicyDocument: trustPolicy, AttachedPolicies: []string{"arn:aws:iam::aws:policy/ReadOnlyAccess"}})
	if err != nil || r.ARN != "arn:aws:iam::111122223333:role/Seeded" || r.Path != "/" || r.MaxSessionDuration != 3600 || r.ID == "" {
		t.Fatalf("PutRole = %+v, %v", r, err)
	}
	for _, tc := range []struct {
		name string
		role iam.Role
	}{
		{"an existing name", iam.Role{Name: "seeded", AssumeRolePolicyDocument: trustPolicy}},
		{"no trust policy", iam.Role{Name: "r"}},
		{"a bad name", iam.Role{Name: "a b", AssumeRolePolicyDocument: trustPolicy}},
		{"a customer policy nobody put", iam.Role{Name: "r", AssumeRolePolicyDocument: trustPolicy, AttachedPolicies: []string{"arn:aws:iam::111122223333:policy/Mine"}}},
		{"too many policies", iam.Role{Name: "r", AssumeRolePolicyDocument: trustPolicy, AttachedPolicies: []string{"arn:aws:iam::aws:policy/A", "arn:aws:iam::aws:policy/B"}}},
		{"tags that differ in case", iam.Role{Name: "r", AssumeRolePolicyDocument: trustPolicy, Tags: map[string]string{"a": "1", "A": "2"}}},
	} {
		if _, err := s.PutRole(tc.role); err == nil {
			t.Errorf("PutRole with %s succeeded", tc.name)
		}
	}
	if err := s.PutPolicy("arn:aws:iam::111122223333:policy/team/Mine"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutRole(iam.Role{Name: "Custom", AssumeRolePolicyDocument: trustPolicy, AttachedPolicies: []string{"arn:aws:iam::111122223333:policy/team/Mine"}}); err != nil {
		t.Fatal(err)
	}
	for _, arn := range []string{"arn:aws:iam::123456789012:policy/Mine", "arn:aws:iam::111122223333:role/Mine"} {
		if err := s.PutPolicy(arn); err == nil {
			t.Errorf("PutPolicy(%s) succeeded", arn)
		}
	}
	for _, arn := range []string{"arn:aws:iam::123456789012:user/ci", "arn:aws:sts::111122223333:assumed-role/r/s", "arn:aws:iam::111122223333:root"} {
		if err := s.PutPrincipal(arn, nil); err == nil {
			t.Errorf("PutPrincipal(%s) succeeded", arn)
		}
	}
	if got := len(s.Roles()); got != 2 {
		t.Errorf("Roles() holds %d roles, want 2", got)
	}
	defer func() {
		if recover() == nil {
			t.Error("New with a bad account did not panic")
		}
	}()
	iam.New(iam.WithAccount("1234"))
}

func TestAZeroAttachedPolicyLimitIsNoLimit(t *testing.T) {
	for _, limit := range []int{0, -1} {
		s := iam.New(iam.WithAttachedPolicyLimit(limit))
		if code, body := do(t, s, authorization, form("CreateRole", "RoleName", "r", "AssumeRolePolicyDocument", trustPolicy)); code != http.StatusOK {
			t.Fatalf("create = %d %s", code, body)
		}
		for i := range 20 {
			if code, body := do(t, s, authorization, form("AttachRolePolicy", "RoleName", "r", "PolicyArn", "arn:aws:iam::aws:policy/P"+strconv.Itoa(i))); code != http.StatusOK {
				t.Fatalf("with limit %d, attach %d = %d %s", limit, i+1, code, body)
			}
		}
	}
}
