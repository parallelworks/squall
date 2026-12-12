package graph_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/azure/graph"
)

func BenchmarkToken(b *testing.B) {
	s := graph.New(graph.WithApplication(app), graph.WithPolicy(access.Allow("User.ReadWrite.All", "Directory.*")))
	form := grant()
	for b.Loop() {
		if rec := post(b, s, tenantID, form); rec.Code != http.StatusOK {
			b.Fatalf("token = %d %s", rec.Code, rec.Body)
		}
	}
}

func BenchmarkListOrganization(b *testing.B) {
	for _, bc := range []struct {
		name string
		opts []graph.Option
	}{
		{"AnyToken", nil},
		{"TokenCheck", []graph.Option{graph.WithTokenCheck(), graph.WithApplication(app)}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			s := graph.New(bc.opts...)
			auth := "Bearer token"
			if len(bc.opts) > 0 {
				auth = "Bearer " + tokenOf(b, post(b, s, tenantID, grant()))
			}
			for b.Loop() {
				req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/v1.0/organization", http.NoBody)
				req.Header.Set("Authorization", auth)
				rec := httptest.NewRecorder()
				s.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					b.Fatalf("organization = %d %s", rec.Code, rec.Body)
				}
			}
		})
	}
}
