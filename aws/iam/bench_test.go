package iam_test

import (
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/iam"
)

func BenchmarkCreateAttachDelete(b *testing.B) {
	s := iam.New()
	const policy = "arn:aws:iam::aws:policy/ReadOnlyAccess"
	for b.Loop() {
		for _, f := range []map[string]string{
			{"Action": "CreateRole", "RoleName": "bench", "AssumeRolePolicyDocument": trustPolicy, "Tags.member.1.Key": "owner", "Tags.member.1.Value": "bench"},
			{"Action": "AttachRolePolicy", "RoleName": "bench", "PolicyArn": policy},
			{"Action": "ListAttachedRolePolicies", "RoleName": "bench"},
			{"Action": "DetachRolePolicy", "RoleName": "bench", "PolicyArn": policy},
			{"Action": "DeleteRole", "RoleName": "bench"},
		} {
			v := form(f["Action"])
			for k, val := range f {
				v.Set(k, val)
			}
			if code, body := do(b, s, authorization, v); code != http.StatusOK {
				b.Fatalf("%s = %d %s", f["Action"], code, body)
			}
		}
	}
}

// BenchmarkSimulateTwoPages simulates 150 actions, which take two pages.
func BenchmarkSimulateTwoPages(b *testing.B) {
	const principal = "arn:aws:iam::123456789012:user/ci"
	s := iam.New(iam.WithPrincipal(principal, access.Allow("ec2:*", "s3:Get*")))
	first := form("SimulatePrincipalPolicy", "PolicySourceArn", principal)
	for i := range 150 {
		first.Set("ActionNames.member."+strconv.Itoa(i+1), "ec2:Action"+strconv.Itoa(i))
	}
	second := maps.Clone(first)
	second.Set("Marker", "MTAw")
	for b.Loop() {
		for _, f := range [...]url.Values{first, second} {
			if code, body := do(b, s, authorization, f); code != http.StatusOK {
				b.Fatalf("simulate = %d %s", code, body)
			}
		}
	}
}
