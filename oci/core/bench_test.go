package core_test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/parallelworks/squall/oci/core"
)

// minutes is a clock that moves on a minute each time it is read, so what a
// benchmark terminates ages out, as OCI drops it, rather than piling up.
func minutes() func() time.Time {
	var n atomic.Int64
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return func() time.Time { return start.Add(time.Duration(n.Add(1)) * time.Minute) }
}

func BenchmarkLaunchGetListAndTerminate(b *testing.B) {
	s := newServer(core.WithClock(minutes()))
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

func BenchmarkCreateTagBackUpAndDeleteAVolume(b *testing.B) {
	s := newServer(core.WithClock(minutes()))
	for i := range 1000 {
		must(b, send(b, s, http.MethodPost, "volumes", volumeBody(fmt.Sprintf("data-%d", i))), http.StatusOK)
	}
	for b.Loop() {
		id := must(b, send(b, s, http.MethodPost, "volumes", volumeBody("data")), http.StatusOK).id()
		etag := must(b, send(b, s, http.MethodGet, "volumes/"+id, nil), http.StatusOK).header.Get("etag")
		must(b, send(b, s, http.MethodPut, "volumes/"+id, obj{"freeformTags": obj{"team": "s1"}}, "If-Match", etag), http.StatusOK)
		backup := must(b, send(b, s, http.MethodPost, "volumeBackups", obj{"volumeId": id}), http.StatusOK).id()
		must(b, send(b, s, http.MethodGet, "volumes?limit=100&displayName=data-5&compartmentId="+compartment, nil), http.StatusOK)
		must(b, send(b, s, http.MethodDelete, "volumeBackups/"+backup, nil), http.StatusNoContent)
		must(b, send(b, s, http.MethodDelete, "volumes/"+id, nil), http.StatusNoContent)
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
