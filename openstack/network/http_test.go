package network_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/squall/openstack/network"
)

func do(tb testing.TB, s *network.Server, method, path, body string) (int, map[string]any) {
	tb.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	var out map[string]any
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			tb.Fatalf("%s %s: %v in %q", method, path, err, rec.Body)
		}
	}
	return rec.Code, out
}

func id(body map[string]any, key string) string {
	return body[key].(map[string]any)["id"].(string)
}

func TestRequestsNeutronRefuses(t *testing.T) {
	s := network.New()
	_, net := do(t, s, http.MethodPost, "/v2.0/networks", `{"network":{"name":"n"}}`)
	n := id(net, "network")
	for _, tc := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"a bulk create", http.MethodPost, "/v2.0/networks", `{"networks":[{"name":"a"}]}`, http.StatusBadRequest},
		{"no resource key", http.MethodPost, "/v2.0/networks", `{"name":"a"}`, http.StatusBadRequest},
		{"a wrong type", http.MethodPost, "/v2.0/networks", `{"network":{"shared":"yes"}}`, http.StatusBadRequest},
		{"a name too long", http.MethodPost, "/v2.0/networks", `{"network":{"name":"` + strings.Repeat("a", 256) + `"}}`, http.StatusBadRequest},
		{"an IPv6 subnet", http.MethodPost, "/v2.0/subnets", `{"subnet":{"network_id":"` + n + `","cidr":"fd00::/64","ip_version":6}}`, http.StatusBadRequest},
		{"a subnet pool", http.MethodPost, "/v2.0/subnets", `{"subnet":{"network_id":"` + n + `","subnetpool_id":"p"}}`, http.StatusBadRequest},
		{"a gateway at the network address", http.MethodPost, "/v2.0/subnets", `{"subnet":{"network_id":"` + n + `","cidr":"10.0.0.0/24","gateway_ip":"10.0.0.0"}}`, http.StatusBadRequest},
		{"a pool outside the CIDR", http.MethodPost, "/v2.0/subnets", `{"subnet":{"network_id":"` + n + `","cidr":"10.0.0.0/24","allocation_pools":[{"start":"10.0.1.2","end":"10.0.1.9"}]}}`, http.StatusBadRequest},
		{"security groups", http.MethodPost, "/v2.0/ports", `{"port":{"network_id":"` + n + `","security_groups":["sg"]}}`, http.StatusBadRequest},
		{"a marker that names nothing", http.MethodGet, "/v2.0/networks?marker=nope", "", http.StatusNotFound},
		{"two sort keys", http.MethodGet, "/v2.0/networks?sort_key=name&sort_key=id", "", http.StatusBadRequest},
		{"a filter that is not a boolean", http.MethodGet, "/v2.0/networks?shared=maybe", "", http.StatusBadRequest},
		{"fields", http.MethodGet, "/v2.0/networks?fields=id", "", http.StatusBadRequest},
		{"an update of a network", http.MethodPut, "/v2.0/networks/" + n, `{"network":{"name":"b"}}`, http.StatusNotFound},
		{"routers", http.MethodGet, "/v2.0/routers", "", http.StatusNotFound},
	} {
		if code, body := do(t, s, tc.method, tc.path, tc.body); code != tc.want {
			t.Errorf("%s = %d %v, want %d", tc.name, code, body, tc.want)
		}
	}
}

func TestPortsFilterOnFixedIPs(t *testing.T) {
	s := network.New()
	_, net := do(t, s, http.MethodPost, "/v2.0/networks", `{"network":{"name":"n"}}`)
	n := id(net, "network")
	_, sn := do(t, s, http.MethodPost, "/v2.0/subnets", `{"subnet":{"network_id":"`+n+`","cidr":"10.0.0.0/29","gateway_ip":null}}`)
	if sn["subnet"].(map[string]any)["gateway_ip"] != nil {
		t.Fatalf("subnet = %v, want no gateway", sn)
	}
	for range 3 {
		do(t, s, http.MethodPost, "/v2.0/ports", `{"port":{"network_id":"`+n+`"}}`)
	}
	code, body := do(t, s, http.MethodGet, "/v2.0/ports?fixed_ips=ip_address%3D10.0.0.2&fixed_ips=subnet_id%3D"+id(sn, "subnet"), "")
	got := body["ports"].([]any)
	if code != http.StatusOK || len(got) != 1 || got[0].(map[string]any)["fixed_ips"].([]any)[0].(map[string]any)["ip_address"] != "10.0.0.2" {
		t.Fatalf("ports at 10.0.0.2 = %d %v", code, body)
	}
	_, body = do(t, s, http.MethodGet, "/v2.0/ports?fixed_ips=ip_address_substr%3D0.0.", "")
	if n := len(body["ports"].([]any)); n != 3 {
		t.Errorf("ports matching 0.0. = %d, want 3", n)
	}
}

func TestDeletingANetworkDeletesItsSubnets(t *testing.T) {
	s := network.New()
	_, net := do(t, s, http.MethodPost, "/v2.0/networks", `{"network":{"name":"n"}}`)
	n := id(net, "network")
	_, sn := do(t, s, http.MethodPost, "/v2.0/subnets", `{"subnet":{"network_id":"`+n+`","cidr":"10.0.0.0/24"}}`)
	_, port := do(t, s, http.MethodPost, "/v2.0/ports", `{"port":{"network_id":"`+n+`"}}`)
	if code, _ := do(t, s, http.MethodDelete, "/v2.0/subnets/"+id(sn, "subnet"), ""); code != http.StatusConflict {
		t.Fatalf("delete a subnet in use = %d, want 409", code)
	}
	do(t, s, http.MethodDelete, "/v2.0/ports/"+id(port, "port"), "")
	if code, body := do(t, s, http.MethodDelete, "/v2.0/networks/"+n, ""); code != http.StatusNoContent {
		t.Fatalf("delete network = %d %v", code, body)
	}
	if len(s.Networks())+len(s.Subnets()) != 0 {
		t.Errorf("left: %v %v", s.Networks(), s.Subnets())
	}
}
