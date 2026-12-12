package sts_test

import (
	"net/http"
	"testing"

	"github.com/parallelworks/squall/aws/sts"
)

func BenchmarkGetCallerIdentity(b *testing.B) {
	s := sts.New(sts.WithAccessKey("AKIAOTHER", sts.Identity{Account: "444455556666", ARN: "arn:aws:iam::444455556666:user/other", UserID: "AIDAOTHER"}))
	auth := authorization("AKIAOTHER")
	for b.Loop() {
		if code, body := do(b, s, auth, getCallerIdentity); code != http.StatusOK {
			b.Fatalf("GetCallerIdentity = %d %s", code, body)
		}
	}
}
