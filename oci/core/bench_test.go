package core_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/parallelworks/squall/oci/core"
)

func BenchmarkLaunchGetListAndTerminate(b *testing.B) {
	s := newServer(core.WithShape(core.Shape{Name: "VM.Standard2.1", Ocpus: 1, MemoryInGBs: 15}))
	_, _, _, _, subnet := network(b, s, "10.0.0.0/16", "10.0.0.0/20", false)
	for i := range 1000 {
		must(b, send(b, s, http.MethodPost, "instances", launchBody(subnet, fmt.Sprintf("node-%d", i))), http.StatusOK)
	}
	for b.Loop() {
		id := must(b, send(b, s, http.MethodPost, "instances", launchBody(subnet, "node")), http.StatusOK).id()
		must(b, send(b, s, http.MethodGet, "instances/"+id, nil), http.StatusOK)
		must(b, send(b, s, http.MethodGet, "instances?limit=100&displayName=node-5&compartmentId="+compartment, nil), http.StatusOK)
		must(b, send(b, s, http.MethodGet, "vnicAttachments?compartmentId="+compartment+"&instanceId="+id, nil), http.StatusOK)
		must(b, send(b, s, http.MethodDelete, "instances/"+id, nil), http.StatusNoContent)
	}
}

func BenchmarkBuildAndTearDownANetwork(b *testing.B) {
	s := newServer()
	for b.Loop() {
		vcn, igw, rt, sl, subnet := network(b, s, "10.0.0.0/16", "10.0.0.0/24", false)
		for _, path := range []string{"subnets/" + subnet, "securityLists/" + sl, "routeTables/" + rt, "internetGateways/" + igw, "vcns/" + vcn} {
			must(b, send(b, s, http.MethodDelete, path, nil), http.StatusNoContent)
		}
	}
}
