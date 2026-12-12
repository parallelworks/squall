package iam_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/squall/gcp/iam"
)

func BenchmarkCreateGetDelete(b *testing.B) {
	s := iam.New(iam.WithProject("p-project", 123))
	do := func(method, path, body string) {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequestWithContext(b.Context(), method, path, strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			b.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body)
		}
	}
	i := 0
	for b.Loop() {
		id := fmt.Sprintf("account-%d", i)
		i++
		do(http.MethodPost, accounts, `{"accountId":"`+id+`","serviceAccount":{"displayName":"Bench"}}`)
		do(http.MethodGet, accounts+"/"+iam.Email(id, "p-project"), "")
		do(http.MethodDelete, accounts+"/"+iam.Email(id, "p-project"), "")
	}
}

func BenchmarkListPage(b *testing.B) {
	s := iam.New(iam.WithProject("p-project", 123))
	for i := range 1000 {
		if _, err := s.PutServiceAccount("p-project", fmt.Sprintf("account-%04d", i), iam.ServiceAccount{}); err != nil {
			b.Fatal(err)
		}
	}
	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, accounts+"?pageSize=100", nil)
	for b.Loop() {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatal(rec.Body)
		}
	}
}

func BenchmarkListUserManagedKeys(b *testing.B) {
	s := iam.New(iam.WithProject("p-project", 123))
	sa, err := s.PutServiceAccount("p-project", "deployer", iam.ServiceAccount{})
	if err != nil {
		b.Fatal(err)
	}
	for i := range 10 {
		kind := "USER_MANAGED"
		if i%2 == 0 {
			kind = "SYSTEM_MANAGED"
		}
		if _, err := s.PutKey(sa.Email, "", iam.Key{KeyType: kind}); err != nil {
			b.Fatal(err)
		}
	}
	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/v1/projects/-/serviceAccounts/"+sa.Email+"/keys?keyTypes=USER_MANAGED", nil)
	for b.Loop() {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatal(rec.Body)
		}
	}
}
