package core_test

import (
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/oci"
	"github.com/parallelworks/squall/oci/core"
	"github.com/parallelworks/squall/oci/identity"
)

const noEtagMatch = "The ETag specified in the request does not match the ETag for the resource."

func volumeBody(name string) obj {
	return obj{"compartmentId": compartment, "availabilityDomain": ad, "displayName": name, "sizeInGBs": 50}
}

func lifecycle(tb testing.TB, s *core.Server, path string) any {
	tb.Helper()
	return must(tb, send(tb, s, http.MethodGet, path, nil), http.StatusOK).obj()["lifecycleState"]
}

func steps(tb testing.TB, s *core.Server, path string, states ...string) {
	tb.Helper()
	for _, want := range states {
		if got := lifecycle(tb, s, path); got != want {
			tb.Fatalf("%s is %v, want %s", path, got, want)
		}
	}
}

func TestAVolumeIsProvisionedUpdatedAndDeleted(t *testing.T) {
	s := newServer(core.WithSettleAfter(1))
	created := must(t, send(t, s, http.MethodPost, "volumes", volumeBody("data")), http.StatusOK)
	id, v := created.id(), created.obj()
	if !strings.HasPrefix(id, "ocid1.volume.oc1.iad.") || v["lifecycleState"] != "PROVISIONING" || v["sizeInGBs"] != 50.0 ||
		v["sizeInMBs"] != 51200.0 || v["vpusPerGB"] != 10.0 || v["availabilityDomain"] != ad || created.header.Get("etag") == "" {
		t.Fatalf("create = %v %v", v, created.header)
	}
	steps(t, s, "volumes/"+id, "PROVISIONING", "AVAILABLE")

	etag := must(t, send(t, s, http.MethodGet, "volumes/"+id, nil), http.StatusOK).header.Get("etag")
	update := obj{"displayName": "data-1", "freeformTags": obj{"team": "s1"}, "definedTags": obj{}}
	updated := must(t, send(t, s, http.MethodPut, "volumes/"+id, update, "If-Match", etag), http.StatusOK)
	if u := updated.obj(); updated.header.Get("etag") == etag || u["displayName"] != "data-1" || u["freeformTags"].(obj)["team"] != "s1" || u["sizeInGBs"] != 50.0 {
		t.Fatalf("update = %v %v", u, updated.header)
	}
	r := send(t, s, http.MethodPut, "volumes/"+id, update, "If-Match", etag)
	if r.code != http.StatusPreconditionFailed || r.obj()["code"] != "NoEtagMatch" || r.obj()["message"] != noEtagMatch {
		t.Errorf("a stale etag = %d %v, want 412 NoEtagMatch", r.code, r.body)
	}
	if r := send(t, s, http.MethodPut, "volumes/"+id, obj{"sizeInGBs": 100}); r.code != http.StatusBadRequest || !strings.Contains(r.obj()["message"].(string), "sizeInGBs") {
		t.Errorf("a resize = %d %v, want 400", r.code, r.body)
	}
	must(t, send(t, s, http.MethodDelete, "volumes/"+id, nil, "If-Match", etag), http.StatusPreconditionFailed)
	must(t, send(t, s, http.MethodDelete, "volumes/"+id, nil), http.StatusNoContent)
	if r := send(t, s, http.MethodPut, "volumes/"+id, update); r.code != http.StatusConflict || r.obj()["code"] != "IncorrectState" {
		t.Errorf("an update while terminating = %d %v, want 409 IncorrectState", r.code, r.body)
	}
	steps(t, s, "volumes/"+id, "TERMINATING", "TERMINATED")
	if l := must(t, send(t, s, http.MethodGet, "volumes?compartmentId="+compartment+"&lifecycleState=TERMINATED", nil), http.StatusOK).list(); len(l) != 1 {
		t.Errorf("TERMINATED volumes = %v", l)
	}
	must(t, send(t, s, http.MethodPut, "volumes/"+id, update), http.StatusNotFound)
	must(t, send(t, s, http.MethodDelete, "volumes/"+id, nil), http.StatusNotFound)
}

func TestVolumeRequestsAreChecked(t *testing.T) {
	s := newServer()
	for _, tc := range []struct {
		name string
		body obj
		code string
	}{
		{"too small", obj{"sizeInGBs": 49}, "InvalidParameter"},
		{"too large", obj{"sizeInGBs": 32769}, "InvalidParameter"},
		{"MBs not whole GBs", obj{"sizeInGBs": nil, "sizeInMBs": 51201}, "InvalidParameter"},
		{"two sizes that differ", obj{"sizeInMBs": 52224}, "InvalidParameter"},
		{"VPUs not in tens", obj{"vpusPerGB": 15}, "InvalidParameter"},
		{"a clone", obj{"sourceDetails": obj{"type": "volume", "id": "ocid1.volume.oc1.iad.x"}}, "InvalidParameter"},
		{"a customer-managed key", obj{"kmsKeyId": "ocid1.key.oc1.iad.x"}, "InvalidParameter"},
		{"no availability domain", obj{"availabilityDomain": nil}, "MissingParameter"},
		{"an availability domain that does not exist", obj{"availabilityDomain": "Sqll:US-ASHBURN-AD-9"}, "InvalidParameter"},
	} {
		body := volumeBody("v")
		for k, v := range tc.body {
			if v == nil {
				delete(body, k)
			} else {
				body[k] = v
			}
		}
		if r := send(t, s, http.MethodPost, "volumes", body); r.code != http.StatusBadRequest || r.obj()["code"] != tc.code {
			t.Errorf("%s = %d %v, want 400 %s", tc.name, r.code, r.body, tc.code)
		}
	}
	body := volumeBody("v")
	delete(body, "sizeInGBs")
	if v := must(t, send(t, s, http.MethodPost, "volumes", body), http.StatusOK).obj(); v["sizeInGBs"] != 1024.0 {
		t.Errorf("the default size = %v GB, want 1024", v["sizeInGBs"])
	}
	for _, q := range []string{"volumes?volumeGroupId=x&compartmentId=" + compartment, "volumes", "bootVolumes?lifecycleState=AVAILABLE&compartmentId=" + compartment} {
		if r := send(t, s, http.MethodGet, q, nil); r.code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", q, r.code)
		}
	}
	if n := len(s.Volumes()); n != 1 {
		t.Errorf("%d volumes made", n)
	}
}

func TestBackupsAreRequestedThenCreated(t *testing.T) {
	s := newServer(core.WithSettleAfter(1))
	vol := must(t, send(t, s, http.MethodPost, "volumes", volumeBody("data")), http.StatusOK).id()
	if r := send(t, s, http.MethodPost, "volumeBackups", obj{"volumeId": vol}); r.code != http.StatusConflict || r.obj()["code"] != "IncorrectState" {
		t.Fatalf("a backup of a PROVISIONING volume = %d %v, want 409 IncorrectState", r.code, r.body)
	}
	s.Settle()
	created := must(t, send(t, s, http.MethodPost, "volumeBackups", obj{"volumeId": vol, "displayName": "nightly", "type": "FULL", "freeformTags": obj{"team": "s1"}}), http.StatusOK)
	id, b := created.id(), created.obj()
	if !strings.HasPrefix(id, "ocid1.volumebackup.") || b["lifecycleState"] != "REQUEST_RECEIVED" || b["type"] != "FULL" || b["volumeId"] != vol ||
		b["sourceType"] != "MANUAL" || b["sizeInGBs"] != 50.0 || b["compartmentId"] != compartment || b["timeRequestReceived"] == nil {
		t.Fatalf("create = %v", b)
	}
	steps(t, s, "volumeBackups/"+id, "CREATING", "AVAILABLE")
	incremental := must(t, send(t, s, http.MethodPost, "volumeBackups", obj{"volumeId": vol}), http.StatusOK).obj()
	if incremental["type"] != "INCREMENTAL" {
		t.Errorf("the default type = %v, want INCREMENTAL", incremental["type"])
	}
	if l := must(t, send(t, s, http.MethodGet, "volumeBackups?compartmentId="+compartment+"&volumeId="+vol, nil), http.StatusOK).list(); len(l) != 2 {
		t.Errorf("backups of the volume = %v", l)
	}
	for _, tc := range []struct {
		body   obj
		status int
		code   string
	}{
		{obj{}, http.StatusBadRequest, "MissingParameter"},
		{obj{"volumeId": vol, "type": "DIFFERENTIAL"}, http.StatusBadRequest, "InvalidParameter"},
		{obj{"volumeId": vol, "kmsKeyId": "ocid1.key.oc1.iad.x"}, http.StatusBadRequest, "InvalidParameter"},
		{obj{"volumeId": "ocid1.volume.oc1.iad.nope"}, http.StatusNotFound, "NotAuthorizedOrNotFound"},
	} {
		if r := send(t, s, http.MethodPost, "volumeBackups", tc.body); r.code != tc.status || r.obj()["code"] != tc.code {
			t.Errorf("backup %v = %d %v, want %d %s", tc.body, r.code, r.body, tc.status, tc.code)
		}
	}
	must(t, send(t, s, http.MethodGet, "volumeBackups?compartmentId="+compartment+"&sourceVolumeBackupId="+id, nil), http.StatusBadRequest)

	must(t, send(t, s, http.MethodDelete, "volumes/"+vol, nil), http.StatusNoContent)
	s.Settle()
	etag := must(t, send(t, s, http.MethodGet, "volumeBackups/"+id, nil), http.StatusOK).header.Get("etag")
	updated := must(t, send(t, s, http.MethodPut, "volumeBackups/"+id, obj{"freeformTags": obj{"team": "s2"}}, "If-Match", etag), http.StatusOK).obj()
	if updated["lifecycleState"] != "AVAILABLE" || updated["freeformTags"].(obj)["team"] != "s2" || updated["displayName"] != "nightly" {
		t.Errorf("a backup of a deleted volume, updated = %v", updated)
	}
	if r := send(t, s, http.MethodPut, "volumeBackups/"+id, obj{"displayName": "x"}, "If-Match", etag); r.code != http.StatusPreconditionFailed || r.obj()["code"] != "NoEtagMatch" {
		t.Errorf("a stale etag = %d %v, want 412", r.code, r.body)
	}
	must(t, send(t, s, http.MethodDelete, "volumeBackups/"+id, nil), http.StatusNoContent)
	steps(t, s, "volumeBackups/"+id, "TERMINATING", "TERMINATED")
}

func bootVolume(tb testing.TB, s *core.Server, name string) core.BootVolume {
	tb.Helper()
	for _, b := range s.BootVolumes() {
		if b.DisplayName == name+" (Boot Volume)" {
			return b
		}
	}
	tb.Fatalf("no boot volume for %s in %+v", name, s.BootVolumes())
	return core.BootVolume{}
}

func TestALaunchMakesABootVolumeThatTerminationDeletes(t *testing.T) {
	s := newServer(core.WithSettleAfter(-1))
	_, _, _, _, subnet := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	s.Settle()
	inst := must(t, send(t, s, http.MethodPost, "instances", launchBody(subnet, "node-1")), http.StatusOK).id()
	bvs := must(t, send(t, s, http.MethodGet, "bootVolumes?compartmentId="+compartment+"&availabilityDomain="+ad, nil), http.StatusOK).list()
	if len(bvs) != 1 {
		t.Fatalf("boot volumes = %v", bvs)
	}
	bv := bvs[0].(obj)
	id := bv["id"].(string)
	if !strings.HasPrefix(id, "ocid1.bootvolume.oc1.iad.") || bv["displayName"] != "node-1 (Boot Volume)" || bv["lifecycleState"] != "PROVISIONING" ||
		bv["sizeInGBs"] != 60.0 || bv["sizeInMBs"] != 61440.0 || bv["imageId"] != image || bv["availabilityDomain"] != ad || len(bv["freeformTags"].(obj)) != 0 {
		t.Fatalf("boot volume = %v", bv)
	}
	s.Settle()
	got := must(t, send(t, s, http.MethodGet, "bootVolumes/"+id, nil), http.StatusOK)
	if got.obj()["lifecycleState"] != "AVAILABLE" {
		t.Fatalf("boot volume once settled = %v", got.body)
	}
	tagged := must(t, send(t, s, http.MethodPut, "bootVolumes/"+id, obj{"freeformTags": obj{"team": "s1"}}, "If-Match", got.header.Get("etag")), http.StatusOK)
	if tagged.obj()["freeformTags"].(obj)["team"] != "s1" {
		t.Errorf("update = %v", tagged.body)
	}
	must(t, send(t, s, http.MethodPut, "bootVolumes/"+id, obj{"displayName": "x"}, "If-Match", got.header.Get("etag")), http.StatusPreconditionFailed)
	if r := send(t, s, http.MethodDelete, "bootVolumes/"+id, nil); r.code != http.StatusConflict || !strings.Contains(r.obj()["message"].(string), inst) {
		t.Errorf("delete an attached boot volume = %d %v, want 409 naming %s", r.code, r.body, inst)
	}
	backup := must(t, send(t, s, http.MethodPost, "bootVolumeBackups", obj{"bootVolumeId": id, "displayName": "golden"}), http.StatusOK).obj()
	if backup["lifecycleState"] != "REQUEST_RECEIVED" || backup["bootVolumeId"] != id || backup["imageId"] != image || backup["sizeInGBs"] != 60.0 || backup["type"] != "INCREMENTAL" {
		t.Errorf("boot volume backup = %v", backup)
	}
	s.Settle()
	if l := must(t, send(t, s, http.MethodGet, "bootVolumeBackups?compartmentId="+compartment+"&bootVolumeId="+id+"&lifecycleState=AVAILABLE", nil), http.StatusOK).list(); len(l) != 1 {
		t.Errorf("AVAILABLE backups of the boot volume = %v", l)
	}

	must(t, send(t, s, http.MethodDelete, "instances/"+inst, nil), http.StatusNoContent)
	if st := lifecycle(t, s, "bootVolumes/"+id); st != "TERMINATING" {
		t.Fatalf("boot volume while its instance terminates = %v", st)
	}
	s.Settle()
	if st := lifecycle(t, s, "bootVolumes/"+id); st != "TERMINATED" {
		t.Errorf("boot volume of a terminated instance = %v", st)
	}
	if st := lifecycle(t, s, "bootVolumeBackups/"+backup["id"].(string)); st != "AVAILABLE" {
		t.Errorf("backup of a deleted boot volume = %v", st)
	}
}

func TestATerminationCanPreserveTheBootVolume(t *testing.T) {
	s := newServer(core.WithSettleAfter(1))
	_, _, _, _, subnet := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	s.Settle()
	body := launchBody(subnet, "node-1")
	delete(body["sourceDetails"].(obj), "bootVolumeSizeInGBs")
	inst := must(t, send(t, s, http.MethodPost, "instances", body), http.StatusOK).id()
	bv := bootVolume(t, s, "node-1")
	if bv.SizeInMBs != 47694 || bv.SizeInGBs != 47 || bv.VpusPerGB != 10 {
		t.Errorf("a boot volume of the image's size = %+v", bv)
	}
	s.Settle()
	must(t, send(t, s, http.MethodDelete, "instances/"+inst+"?preserveBootVolume=true", nil), http.StatusNoContent)
	steps(t, s, "bootVolumes/"+bv.ID, "AVAILABLE", "AVAILABLE")
	if st := lifecycle(t, s, "instances/"+inst); st != "TERMINATED" {
		t.Fatalf("instance = %v", st)
	}
	must(t, send(t, s, http.MethodDelete, "bootVolumes/"+bv.ID, nil), http.StatusNoContent)
	steps(t, s, "bootVolumes/"+bv.ID, "TERMINATING", "TERMINATED")

	other := must(t, send(t, s, http.MethodPost, "instances", launchBody(subnet, "node-2")), http.StatusOK).id()
	s.Settle()
	must(t, send(t, s, http.MethodDelete, "instances/"+other, nil), http.StatusNoContent)
	steps(t, s, "bootVolumes/"+bootVolume(t, s, "node-2").ID, "TERMINATING", "TERMINATED")
}

func TestBlockStorageFaults(t *testing.T) {
	faults := fault.New().
		Add(fault.Rule{Method: "core.volumes.create", Nth: 1, Fault: fault.FailOperation(http.StatusInternalServerError)}).
		Add(fault.Rule{Method: "core.volumes.delete", Nth: 1, Fault: fault.FailOperation(http.StatusInternalServerError)}).
		Add(fault.Rule{Method: "core.instances.launch", Nth: 1, Fault: fault.FailOperation(http.StatusInternalServerError)})
	s := newServer(core.WithFaults(faults))
	faulty := must(t, send(t, s, http.MethodPost, "volumes", volumeBody("a")), http.StatusOK).id()
	if st := lifecycle(t, s, "volumes/"+faulty); st != "FAULTY" {
		t.Errorf("a failed create = %v, want FAULTY", st)
	}
	kept := must(t, send(t, s, http.MethodPost, "volumes", volumeBody("b")), http.StatusOK).id()
	must(t, send(t, s, http.MethodDelete, "volumes/"+kept, nil), http.StatusNoContent)
	if st := lifecycle(t, s, "volumes/"+kept); st != "AVAILABLE" {
		t.Errorf("after a failed delete = %v, want AVAILABLE", st)
	}
	_, _, _, _, subnet := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	must(t, send(t, s, http.MethodPost, "instances", launchBody(subnet, "node-1")), http.StatusOK)
	if bv := bootVolume(t, s, "node-1"); bv.LifecycleState != "TERMINATED" {
		t.Errorf("the boot volume of a failed launch = %s, want TERMINATED", bv.LifecycleState)
	}
}

func TestTerminatedVolumesAgeOut(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := newServer(core.WithClock(func() time.Time { return now }))
	id := must(t, send(t, s, http.MethodPost, "volumes", volumeBody("data")), http.StatusOK).id()
	must(t, send(t, s, http.MethodDelete, "volumes/"+id, nil), http.StatusNoContent)
	if st := lifecycle(t, s, "volumes/"+id); st != "TERMINATED" {
		t.Fatalf("after the delete = %v", st)
	}
	now = now.Add(59 * time.Minute)
	must(t, send(t, s, http.MethodGet, "volumes/"+id, nil), http.StatusOK)
	now = now.Add(2 * time.Minute)
	must(t, send(t, s, http.MethodGet, "volumes/"+id, nil), http.StatusNotFound)
}

func TestBlockStorageAnswers404(t *testing.T) {
	s := newServer()
	for _, kind := range []string{"volumes", "bootVolumes", "volumeBackups", "bootVolumeBackups"} {
		path := kind + "/ocid1.volume.oc1.iad.nope"
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			var body any
			if method == http.MethodPut {
				body = obj{"displayName": "x"}
			}
			if r := send(t, s, method, path, body); r.code != http.StatusNotFound || r.obj()["code"] != "NotAuthorizedOrNotFound" {
				t.Errorf("%s %s = %d %v, want 404 NotAuthorizedOrNotFound", method, path, r.code, r.body)
			}
		}
	}
	p := access.Allow("VOLUME_CREATE", "VOLUME_BACKUP_INSPECT")
	s = newServer(core.WithPolicy(p))
	id := must(t, send(t, s, http.MethodPost, "volumes", volumeBody("data")), http.StatusOK).id()
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "volumes/" + id, nil},
		{http.MethodPut, "volumes/" + id, obj{"displayName": "x"}},
		{http.MethodPost, "volumeBackups", obj{"volumeId": id}},
	} {
		if r := send(t, s, call.method, call.path, call.body); r.code != http.StatusNotFound || r.obj()["code"] != "NotAuthorizedOrNotFound" {
			t.Errorf("%s %s without permission = %d %v, want 404", call.method, call.path, r.code, r.body)
		}
	}
	var missing []string
	for _, d := range p.Denials() {
		missing = append(missing, d.Missing...)
	}
	if got := strings.Join(missing, " "); got != "VOLUME_INSPECT VOLUME_UPDATE VOLUME_BACKUP_CREATE VOLUME_WRITE" {
		t.Errorf("missing = %s", got)
	}
}

func TestBlockStorageChecksDefinedTags(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const user = "ocid1.user.oc1..example"
	ids := identity.New(
		identity.WithCompartment(identity.Compartment{ID: compartment, Name: "projects"}),
		identity.WithTagNamespace(identity.TagNamespace{Name: "billing", Tags: []string{"cost-center"}}),
	)
	keyID := oci.KeyID(ids.Tenancy(), user, ids.AddAPIKey(user, &key.PublicKey))
	s := newServer(core.WithIdentity(ids))
	signed := func(method, path string, body any) response {
		t.Helper()
		r := request(t, method, path, body)
		if err := oci.Sign(r, keyID, key); err != nil {
			t.Fatal(err)
		}
		return do(t, s, r)
	}
	vol := must(t, signed(http.MethodPost, "volumes", volumeBody("data")), http.StatusOK).id()
	known := obj{"definedTags": obj{"billing": obj{"cost-center": "d-1"}}}
	if v := must(t, signed(http.MethodPut, "volumes/"+vol, known), http.StatusOK).obj(); v["definedTags"].(obj)["billing"].(obj)["cost-center"] != "d-1" {
		t.Errorf("update = %v", v)
	}
	unknown := obj{"definedTags": obj{"finance": obj{"cost-center": "d-1"}}}
	for _, call := range []struct {
		method, path string
		body         obj
	}{
		{http.MethodPut, "volumes/" + vol, unknown},
		{http.MethodPost, "volumeBackups", obj{"volumeId": vol, "definedTags": unknown["definedTags"]}},
		{http.MethodPost, "volumes", obj{"compartmentId": compartment, "availabilityDomain": ad, "definedTags": unknown["definedTags"]}},
	} {
		r := signed(call.method, call.path, call.body)
		if r.code != http.StatusBadRequest || r.obj()["code"] != "RelatedResourceNotAuthorizedOrNotFound" || !strings.Contains(r.obj()["message"].(string), "'finance.cost-center'") {
			t.Errorf("%s %s with a tag namespace that does not exist = %d %v", call.method, call.path, r.code, r.body)
		}
	}
	if v := s.Volumes(); len(v) != 1 || len(s.VolumeBackups()) != 0 || v[0].DefinedTags["billing"]["cost-center"] != "d-1" {
		t.Errorf("volumes = %+v, backups %+v", v, s.VolumeBackups())
	}
}
