package sagemaker_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/squall/aws/sagemaker"
)

const auth = "AWS4-HMAC-SHA256 Credential=AKID/20260101/us-east-1/sagemaker/aws4_request, SignedHeaders=host, Signature=0"

// do sends one call straight to s and returns the status, error type and body.
func do(tb testing.TB, s *sagemaker.Server, op, body string) (int, string, string) {
	tb.Helper()
	req := httptest.NewRequestWithContext(tb.Context(), http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("X-Amz-Target", "SageMaker."+op)
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("Authorization", auth)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Header().Get("X-Amzn-ErrorType"), rec.Body.String()
}

const createDomain = `{"DomainName": "studio", "AuthMode": "IAM", "VpcId": "vpc-1", "SubnetIds": ["subnet-1"],
"DefaultUserSettings": {"ExecutionRole": "arn:aws:iam::123456789012:role/studio", "SecurityGroups": ["sg-1"]},
"Tags": [{"Key": "team", "Value": "ml"}]}`

// domainID creates a domain in s and returns its ID.
func domainID(tb testing.TB, s *sagemaker.Server) string {
	tb.Helper()
	code, typ, body := do(tb, s, "CreateDomain", createDomain)
	if code != http.StatusOK {
		tb.Fatalf("CreateDomain = %d %s %s", code, typ, body)
	}
	var out struct{ DomainId string }
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		tb.Fatal(err)
	}
	return out.DomainId
}

func TestErrorsUseTheJSONShape(t *testing.T) {
	s := sagemaker.New()
	code, typ, body := do(t, s, "DescribeDomain", `{"DomainId": "d-000000000009"}`)
	want := `{"__type":"ResourceNotFound","Message":"Domain arn:aws:sagemaker:us-east-1:123456789012:domain/d-000000000009 does not exist."}`
	if code != http.StatusBadRequest || typ != "ResourceNotFound" || strings.TrimSpace(body) != want {
		t.Fatalf("DescribeDomain = %d %s %s", code, typ, body)
	}
}

func TestRequestsTheServerCannotRead(t *testing.T) {
	s := sagemaker.New()
	id := domainID(t, s)
	for _, tc := range []struct {
		name, op, body string
		status         int
		code, message  string
	}{
		{"an unimplemented operation", "CreateApp", "{}", http.StatusNotFound, "UnknownOperationException", ""},
		{"malformed JSON", "ListDomains", "{", http.StatusBadRequest, "SerializationException", ""},
		{"a member of the wrong type", "ListDomains", `{"MaxResults": "ten"}`, http.StatusBadRequest, "SerializationException", ""},
		{"an unknown member", "ListApps", `{"AppTypeEquals": "JupyterLab"}`, http.StatusBadRequest, "ValidationException", `does not support the member \"AppTypeEquals\"`},
		{
			"missing required members", "CreateDomain", `{}`, http.StatusBadRequest, "ValidationException",
			"3 validation errors detected: Value null at 'domainName' failed to satisfy constraint: Member must not be null",
		},
		{"settings that are not an object", "CreateDomain", `{"DomainName": "x", "AuthMode": "IAM", "DefaultUserSettings": []}`, http.StatusBadRequest, "SerializationException", "DefaultUserSettings must be a JSON object"},
		{"a bad domain name", "CreateDomain", strings.Replace(createDomain, `"studio"`, `"-studio"`, 1), http.StatusBadRequest, "ValidationException", "at 'domainName' failed to satisfy constraint: Member must satisfy regular expression pattern"},
		{"a bad auth mode", "CreateDomain", strings.Replace(createDomain, `"IAM"`, `"OIDC"`, 1), http.StatusBadRequest, "ValidationException", "Member must satisfy enum value set: [SSO, IAM]"},
		{"a bad role", "CreateDomain", strings.Replace(createDomain, "arn:aws:iam::123456789012:role/studio", "studio", 1), http.StatusBadRequest, "ValidationException", "at 'defaultUserSettings.executionRole'"},
		{"no VPC", "CreateDomain", strings.Replace(createDomain, `"VpcId": "vpc-1", `, "", 1), http.StatusBadRequest, "ValidationException", "needs a VpcId and SubnetIds"},
		{"no role", "CreateDomain", strings.Replace(createDomain, `"ExecutionRole": "arn:aws:iam::123456789012:role/studio", `, "", 1), http.StatusBadRequest, "ValidationException", "must have an ExecutionRole"},
		{"duplicate tag keys", "CreateDomain", strings.Replace(createDomain, `}]}`, `}, {"Key": "team", "Value": "x"}]}`, 1), http.StatusBadRequest, "ValidationException", "Tag keys must be unique"},
		{"a bad domain ID", "DescribeDomain", `{"DomainId": "domain-1"}`, http.StatusBadRequest, "ValidationException", "at 'domainId'"},
		{"too many results", "ListUserProfiles", `{"MaxResults": 101}`, http.StatusBadRequest, "ValidationException", "Member must have value less than or equal to 100"},
		{"a bad sort order", "ListSpaces", `{"SortOrder": "Up"}`, http.StatusBadRequest, "ValidationException", "at 'sortOrder'"},
		{"a bad token", "ListDomains", `{"NextToken": "!"}`, http.StatusBadRequest, "ValidationException", "Invalid pagination token"},
		{"both app owners", "ListApps", `{"UserProfileNameEquals": "a", "SpaceNameEquals": "b"}`, http.StatusBadRequest, "ValidationException", "cannot both be set"},
		{"an app delete without an owner", "DeleteApp", `{"DomainId": "` + id + `", "AppType": "JupyterServer", "AppName": "default"}`, http.StatusBadRequest, "ValidationException", "Exactly one of"},
		{"too few tags asked for", "ListTags", `{"ResourceArn": "arn:aws:sagemaker:us-east-1:123456789012:domain/` + id + `", "MaxResults": 10}`, http.StatusBadRequest, "ValidationException", "greater than or equal to 50"},
		{"an ARN of another service", "ListTags", `{"ResourceArn": "arn:aws:ec2:us-east-1:123456789012:volume/vol-1"}`, http.StatusBadRequest, "ValidationException", "at 'resourceArn'"},
		{"a session too long", "CreatePresignedDomainUrl", `{"DomainId": "` + id + `", "UserProfileName": "u", "SessionExpirationDurationInSeconds": 86400}`, http.StatusBadRequest, "ValidationException", "less than or equal to 43200"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, typ, body := do(t, s, tc.op, tc.body)
			if code != tc.status || typ != tc.code || !strings.Contains(body, tc.message) {
				t.Fatalf("%s = %d %s %s, want %d %s %q", tc.op, code, typ, body, tc.status, tc.code, tc.message)
			}
		})
	}
}

func TestRequestsNeedASignature(t *testing.T) {
	s := sagemaker.New()
	for _, tc := range []struct {
		name, auth, code string
	}{
		{"no credentials", "", "MissingAuthenticationTokenException"},
		{"another algorithm", "AWS4-ECDSA-P256-SHA256 Credential=AKID/20260101/us-east-1/sagemaker/aws4_request", "IncompleteSignatureException"},
		{"a malformed scope", "AWS4-HMAC-SHA256 Credential=AKID/us-east-1", "IncompleteSignatureException"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader("{}"))
			req.Header.Set("X-Amz-Target", "SageMaker.ListDomains")
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || rec.Header().Get("X-Amzn-ErrorType") != tc.code {
				t.Fatalf("ListDomains = %d %s", rec.Code, rec.Body)
			}
		})
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || rec.Header().Get("X-Amzn-ErrorType") != "UnknownOperationException" {
		t.Fatalf("GET / = %d %s", rec.Code, rec.Body)
	}
}

func TestTimestampsAreEpochSeconds(t *testing.T) {
	s := sagemaker.New()
	id := domainID(t, s)
	_, _, body := do(t, s, "DescribeDomain", `{"DomainId": "`+id+`"}`)
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	created, ok := out["CreationTime"].(float64)
	if !ok || created < 1.7e9 {
		t.Fatalf("CreationTime = %v, want epoch seconds", out["CreationTime"])
	}
	settings, _ := json.Marshal(out["DefaultUserSettings"])
	if !strings.Contains(string(settings), `"ExecutionRole":"arn:aws:iam::123456789012:role/studio"`) {
		t.Fatalf("DefaultUserSettings = %s, want the settings as sent", settings)
	}
}
