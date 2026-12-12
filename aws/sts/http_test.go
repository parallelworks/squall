package sts_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/parallelworks/squall/aws/sts"
)

func authorization(key string) string {
	return "AWS4-HMAC-SHA256 Credential=" + key + "/20260101/us-west-2/sts/aws4_request, SignedHeaders=host, Signature=0"
}

// do sends one Query API call straight to s and returns the status and body.
func do(tb testing.TB, s *sts.Server, auth string, form url.Values) (int, string) {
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

var getCallerIdentity = url.Values{"Action": {"GetCallerIdentity"}, "Version": {"2011-06-15"}}

func TestCallerIdentityByAccessKey(t *testing.T) {
	ci := sts.Identity{Account: "111122223333", ARN: "arn:aws:iam::111122223333:user/ci", UserID: "AIDAEXAMPLEUSER000001"}
	other := sts.Identity{Account: "444455556666", ARN: "arn:aws:sts::444455556666:assumed-role/deploy/job-1", UserID: "AROAEXAMPLEROLE000001:job-1"}
	s := sts.New(sts.WithCaller(ci), sts.WithAccessKey("AKIAOTHER", other))
	code, body := do(t, s, authorization("AKIAANY"), getCallerIdentity)
	if want := `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult>` +
		`<Arn>arn:aws:iam::111122223333:user/ci</Arn><UserId>AIDAEXAMPLEUSER000001</UserId><Account>111122223333</Account>` +
		`</GetCallerIdentityResult><ResponseMetadata><RequestId>`; code != http.StatusOK || !strings.Contains(body, want) {
		t.Fatalf("GetCallerIdentity = %d %s", code, body)
	}
	if code, body := do(t, s, authorization("AKIAOTHER"), getCallerIdentity); code != http.StatusOK || !strings.Contains(body, "<Account>444455556666</Account>") ||
		!strings.Contains(body, "<UserId>AROAEXAMPLEROLE000001:job-1</UserId>") {
		t.Fatalf("GetCallerIdentity with the other key = %d %s", code, body)
	}
	if got := s.Caller("AKIAOTHER"); got != other {
		t.Errorf("Caller = %+v", got)
	}
	if got := sts.New().Caller("AKIA"); got.Account != "123456789012" || got.ARN != "arn:aws:iam::123456789012:user/squall" {
		t.Errorf("default Caller = %+v", got)
	}
}

func TestRequestsTheServerCannotRead(t *testing.T) {
	s := sts.New()
	for _, tc := range []struct {
		name   string
		auth   string
		form   url.Values
		status int
		code   string
	}{
		{"no credentials", "", getCallerIdentity, http.StatusForbidden, "MissingAuthenticationToken"},
		{"another algorithm", "AWS4-ECDSA-P256-SHA256 Credential=AKID/20260101/sts/aws4_request", getCallerIdentity, http.StatusBadRequest, "IncompleteSignature"},
		{"a malformed credential scope", "AWS4-HMAC-SHA256 Credential=AKID/us-east-1", getCallerIdentity, http.StatusBadRequest, "IncompleteSignature"},
		{"no action", authorization("AKID"), url.Values{"Version": {"2011-06-15"}}, http.StatusBadRequest, "MissingAction"},
		{"no version", authorization("AKID"), url.Values{"Action": {"GetCallerIdentity"}}, http.StatusBadRequest, "MissingParameter"},
		{"another version", authorization("AKID"), url.Values{"Action": {"GetCallerIdentity"}, "Version": {"2010-05-08"}}, http.StatusBadRequest, "InvalidParameterValue"},
		{"an unimplemented action", authorization("AKID"), url.Values{"Action": {"AssumeRole"}, "Version": {"2011-06-15"}}, http.StatusNotFound, "InvalidAction"},
		{"a parameter", authorization("AKID"), url.Values{"Action": {"GetCallerIdentity"}, "Version": {"2011-06-15"}, "RoleArn": {"x"}}, http.StatusBadRequest, "InvalidParameterValue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := do(t, s, tc.auth, tc.form)
			if code != tc.status || !strings.Contains(body, "<Code>"+tc.code+"</Code>") || !strings.Contains(body, `<ErrorResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Error><Type>Sender</Type>`) {
				t.Fatalf("= %d %s, want %d %s", code, body, tc.status, tc.code)
			}
		})
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?Action=GetCallerIdentity&Version=2011-06-15&X-Amz-Credential=AKID%2F20260101%2Fus-east-1%2Fsts%2Faws4_request", http.NoBody)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<Account>123456789012</Account>") {
		t.Fatalf("presigned GET = %d %s", rec.Code, rec.Body)
	}
}

func TestNewRefusesAnIdentityThatIsNotOne(t *testing.T) {
	for _, tc := range []struct {
		name string
		opt  sts.Option
	}{
		{"a short account", sts.WithCaller(sts.Identity{Account: "1234", ARN: "arn:aws:iam::1234:user/a", UserID: "AIDA"})},
		{"an ARN in another account", sts.WithCaller(sts.Identity{Account: "111122223333", ARN: "arn:aws:iam::444455556666:user/a", UserID: "AIDA"})},
		{"no user ID", sts.WithAccessKey("AKID", sts.Identity{Account: "111122223333", ARN: "arn:aws:iam::111122223333:user/a"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("New did not panic")
				}
			}()
			sts.New(tc.opt)
		})
	}
}
