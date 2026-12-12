package sagemaker_test

import (
	"net/http"
	"testing"

	"github.com/parallelworks/squall/aws/sagemaker"
)

func BenchmarkDomainLifecycle(b *testing.B) {
	s := sagemaker.New()
	for b.Loop() {
		id := domainID(b, s)
		domain := `{"DomainId": "` + id + `"}`
		profile := `{"DomainId": "` + id + `", "UserProfileName": "default-user"}`
		for _, call := range []struct{ op, body string }{
			{"DescribeDomain", domain},
			{"CreateUserProfile", profile},
			{"DescribeUserProfile", profile},
			{"CreatePresignedDomainUrl", profile},
			{"ListApps", `{"DomainIdEquals": "` + id + `", "MaxResults": 100}`},
			{"DeleteUserProfile", profile},
			{"ListUserProfiles", `{"DomainIdEquals": "` + id + `", "MaxResults": 100}`},
			{"DeleteDomain", domain},
			{"ListDomains", `{}`},
		} {
			if code, typ, body := do(b, s, call.op, call.body); code != http.StatusOK {
				b.Fatalf("%s = %d %s %s", call.op, code, typ, body)
			}
		}
	}
}
