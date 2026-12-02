package compute_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/parallelworks/squall/openstack/compute"
)

func BenchmarkCreateGetAndListServers(b *testing.B) {
	s := compute.New(compute.WithImage(compute.Image{ID: image}), compute.WithQuota("instances", -1),
		compute.WithQuota("cores", -1), compute.WithQuota("ram", -1))
	for i := range 1000 {
		if code, body := do(b, s, http.MethodPost, "/v2.1/servers", "2.52", create(fmt.Sprintf("node-%d", i))); code != http.StatusAccepted {
			b.Fatalf("seed = %d %v", code, body)
		}
	}
	for b.Loop() {
		code, body := do(b, s, http.MethodPost, "/v2.1/servers", "2.52", create("node"))
		if code != http.StatusAccepted {
			b.Fatalf("create = %d %v", code, body)
		}
		id := body["server"].(map[string]any)["id"].(string)
		if code, body := do(b, s, http.MethodGet, "/v2.1/servers/"+id, "2.52", ""); code != http.StatusOK {
			b.Fatalf("get = %d %v", code, body)
		}
		if code, body := do(b, s, http.MethodGet, "/v2.1/servers/detail?limit=100&name=node-5", "2.52", ""); code != http.StatusOK {
			b.Fatalf("list = %d %v", code, body)
		}
		if code, body := do(b, s, http.MethodDelete, "/v2.1/servers/"+id, "2.52", ""); code != http.StatusNoContent {
			b.Fatalf("delete = %d %v", code, body)
		}
	}
}
