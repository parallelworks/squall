package sagemaker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadsDoNotCreateRegionState(t *testing.T) {
	s := New()
	for _, call := range []struct{ op, body string }{
		{"DescribeDomain", `{"DomainId": "d-000000000001"}`},
		{"ListDomains", `{}`},
		{"ListUserProfiles", `{}`},
		{"DescribeUserProfile", `{"DomainId": "d-000000000001", "UserProfileName": "user-a"}`},
		{"ListSpaces", `{}`},
		{"ListApps", `{}`},
		{"ListEndpoints", `{}`},
		{"ListFeatureGroups", `{}`},
		{"ListMonitoringSchedules", `{}`},
		{"DeleteDomain", `{"DomainId": "d-000000000001"}`},
		{"DeleteEndpoint", `{"EndpointName": "ep"}`},
		{"DeleteFeatureGroup", `{"FeatureGroupName": "fg"}`},
		{"DeleteMonitoringSchedule", `{"MonitoringScheduleName": "ms"}`},
		{"ListTags", `{"ResourceArn": "arn:aws:sagemaker:eu-west-1:123456789012:domain/d-000000000001"}`},
		{"CreateUserProfile", `{"DomainId": "d-000000000001", "UserProfileName": "user-a"}`},
		{"CreatePresignedDomainUrl", `{"DomainId": "d-000000000001", "UserProfileName": "user-a"}`},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(call.body))
		req.Header.Set("X-Amz-Target", "SageMaker."+call.op)
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKID/20260101/eu-west-1/sagemaker/aws4_request")
		s.ServeHTTP(httptest.NewRecorder(), req)
	}
	s.LookupDomain("eu-west-1", "d-000000000001")
	s.LookupUserProfile("eu-west-1", "d-000000000001", "user-a")
	if len(s.regions) != 0 {
		t.Fatalf("regions = %v, want none after reads alone", len(s.regions))
	}
}
