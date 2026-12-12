package filestorage_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/oci/core"
	"github.com/parallelworks/squall/oci/filestorage"
)

const (
	compartment = "ocid1.compartment.oc1..example"
	ad          = "Sqll:US-ASHBURN-AD-1"
)

type obj = map[string]any

type response struct {
	code   int
	header http.Header
	body   any
}

func (r response) obj() obj { o, _ := r.body.(obj); return o }

func (r response) id() string { s, _ := r.obj()["id"].(string); return s }

func (r response) str(key string) string { s, _ := r.obj()[key].(string); return s }

func (r response) list() []any { l, _ := r.body.([]any); return l }

func send(tb testing.TB, h http.Handler, method, path string, body any, header ...string) response {
	tb.Helper()
	var b string
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			tb.Fatal(err)
		}
		b = string(raw)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(b))
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	out := response{code: rec.Code, header: rec.Header()}
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.body); err != nil {
			tb.Fatalf("%s %s: %v in %q", method, path, err, rec.Body)
		}
	}
	return out
}

func must(tb testing.TB, r response, want int) response {
	tb.Helper()
	if r.code != want {
		tb.Fatalf("got %d %v, want %d", r.code, r.body, want)
	}
	return r
}

// subnet makes a VCN with a subnet on n, and returns the subnet's OCID.
func subnet(tb testing.TB, n *core.Server) string {
	tb.Helper()
	vcn := must(tb, send(tb, n, http.MethodPost, "/20160918/vcns", obj{"compartmentId": compartment, "cidrBlock": "10.0.0.0/16"}), http.StatusOK).id()
	return must(tb, send(tb, n, http.MethodPost, "/20160918/subnets", obj{"compartmentId": compartment, "vcnId": vcn, "cidrBlock": "10.0.1.0/24"}), http.StatusOK).id()
}

func fileSystem(tb testing.TB, s *filestorage.Server, name string) string {
	tb.Helper()
	return must(tb, send(tb, s, http.MethodPost, "/20171215/fileSystems", obj{
		"compartmentId": compartment, "availabilityDomain": ad, "displayName": name, "freeformTags": obj{"team": name},
	}), http.StatusOK).id()
}

func mountTarget(tb testing.TB, s *filestorage.Server, sn string) response {
	tb.Helper()
	return must(tb, send(tb, s, http.MethodPost, "/20171215/mountTargets", obj{
		"compartmentId": compartment, "availabilityDomain": ad, "subnetId": sn, "displayName": "nfs-mt",
		"freeformTags": obj{"shared": "true"},
	}), http.StatusOK)
}

func export(tb testing.TB, s *filestorage.Server, set, fs, path string) response {
	tb.Helper()
	return send(tb, s, http.MethodPost, "/20171215/exports", obj{
		"exportSetId": set, "fileSystemId": fs, "path": path,
		"exportOptions": []obj{{"source": "10.0.0.0/16", "access": "READ_WRITE", "identitySquash": "NONE"}},
	})
}

func TestAMountTargetHoldsAPrivateIPInItsSubnet(t *testing.T) {
	n := core.New()
	s := filestorage.New(filestorage.WithNetwork(n))
	sn := subnet(t, n)
	mt := mountTarget(t, s, sn)
	ips := mt.obj()["privateIpIds"].([]any)
	if mt.str("lifecycleState") != "CREATING" || mt.str("exportSetId") == "" || len(ips) != 1 {
		t.Fatalf("mount target = %v", mt.body)
	}
	ip := must(t, send(t, n, http.MethodGet, "/20160918/privateIps/"+ips[0].(string), nil), http.StatusOK)
	if ip.str("ipAddress") != "10.0.1.2" || ip.str("subnetId") != sn {
		t.Fatalf("private IP = %v", ip.body)
	}
	r := send(t, n, http.MethodDelete, "/20160918/subnets/"+sn, nil)
	if r.code != http.StatusConflict || !strings.Contains(r.str("message"), ips[0].(string)) {
		t.Errorf("delete the subnet = %d %v, want 409", r.code, r.body)
	}
	must(t, send(t, s, http.MethodDelete, "/20171215/mountTargets/"+mt.id(), nil), http.StatusNoContent)
	if st := must(t, send(t, s, http.MethodGet, "/20171215/mountTargets/"+mt.id(), nil), http.StatusOK).str("lifecycleState"); st != "DELETED" {
		t.Fatalf("after delete = %s", st)
	}
	must(t, send(t, n, http.MethodDelete, "/20160918/subnets/"+sn, nil), http.StatusNoContent)
	if r := send(t, s, http.MethodPost, "/20171215/mountTargets", obj{"compartmentId": compartment, "availabilityDomain": ad, "subnetId": sn}); r.code != http.StatusBadRequest || r.str("code") != "RelatedResourceNotAuthorizedOrNotFound" {
		t.Errorf("a mount target in a deleted subnet = %d %v", r.code, r.body)
	}
}

func TestExportsKeepFileSystemsAndMountTargets(t *testing.T) {
	n := core.New()
	s := filestorage.New(filestorage.WithNetwork(n), filestorage.WithSettleAfter(-1))
	fs := fileSystem(t, s, "fs-1")
	mt := mountTarget(t, s, subnet(t, n))
	set := mt.str("exportSetId")
	if r := export(t, s, set, fs, "/fs-1"); r.code != http.StatusConflict || r.str("code") != "IncorrectState" {
		t.Fatalf("export while creating = %d %v", r.code, r.body)
	}
	fs2 := fileSystem(t, s, "fs-2")
	s.Settle()
	ex := must(t, export(t, s, set, fs, "/fs-1"), http.StatusOK)
	if r := export(t, s, set, fs2, "/fs-1"); r.code != http.StatusConflict || r.str("code") != "Conflict" {
		t.Errorf("a second export of /fs-1 = %d %v", r.code, r.body)
	}
	for _, path := range []string{"/20171215/fileSystems/" + fs, "/20171215/mountTargets/" + mt.id()} {
		if r := send(t, s, http.MethodDelete, path, nil); r.code != http.StatusConflict || !strings.Contains(r.str("message"), ex.id()) {
			t.Errorf("delete %s = %d %v, want 409", path, r.code, r.body)
		}
	}
	must(t, send(t, s, http.MethodDelete, "/20171215/exports/"+ex.id(), nil), http.StatusNoContent)
	if r := send(t, s, http.MethodDelete, "/20171215/fileSystems/"+fs, nil); r.code != http.StatusConflict {
		t.Errorf("delete while the export is DELETING = %d", r.code)
	}
	s.Settle()
	list := must(t, send(t, s, http.MethodGet, "/20171215/exports?compartmentId="+compartment+"&fileSystemId="+fs, nil), http.StatusOK).list()
	if len(list) != 1 || list[0].(obj)["lifecycleState"] != "DELETED" {
		t.Fatalf("exports = %v", list)
	}
	must(t, send(t, s, http.MethodDelete, "/20171215/fileSystems/"+fs, nil), http.StatusNoContent)
	must(t, send(t, s, http.MethodDelete, "/20171215/mountTargets/"+mt.id(), nil), http.StatusNoContent)
	s.Settle()
	must(t, send(t, s, http.MethodDelete, "/20171215/fileSystems/"+fs, nil), http.StatusNotFound)
}

func TestListsFilterAndPage(t *testing.T) {
	s := filestorage.New()
	for _, name := range []string{"c", "a", "b"} {
		fileSystem(t, s, name)
	}
	var names []string
	page := ""
	for {
		r := must(t, send(t, s, http.MethodGet, "/20171215/fileSystems?limit=2&sortBy=DISPLAYNAME&compartmentId="+compartment+"&availabilityDomain="+ad+page, nil), http.StatusOK)
		for _, f := range r.list() {
			names = append(names, f.(obj)["displayName"].(string))
		}
		if r.header.Get("opc-next-page") == "" {
			break
		}
		page = "&page=" + r.header.Get("opc-next-page")
	}
	if strings.Join(names, ",") != "a,b,c" {
		t.Errorf("names = %v", names)
	}
	for _, q := range []string{
		"fileSystems?compartmentId=" + compartment,
		"fileSystems?availabilityDomain=" + ad,
		"exports",
		"mountTargets?compartmentId=" + compartment + "&availabilityDomain=" + ad + "&bogus=1",
		"fileSystems?compartmentId=" + compartment + "&availabilityDomain=" + ad + "&sortBy=PATH",
	} {
		if r := send(t, s, http.MethodGet, "/20171215/"+q, nil); r.code != http.StatusBadRequest {
			t.Errorf("GET %s = %d %v, want 400", q, r.code, r.body)
		}
	}
	if r := send(t, s, http.MethodGet, "/20171215/fileSystems?compartmentId="+compartment+"&availabilityDomain=Sqll:US-ASHBURN-AD-2", nil); len(r.list()) != 0 {
		t.Errorf("another AD = %v", r.body)
	}
}

func TestUpdateMountTargetTags(t *testing.T) {
	s := filestorage.New()
	mt := mountTarget(t, s, "ocid1.subnet.oc1.iad.any")
	etag := must(t, send(t, s, http.MethodGet, "/20171215/mountTargets/"+mt.id(), nil), http.StatusOK).header.Get("etag")
	updated := must(t, send(t, s, http.MethodPut, "/20171215/mountTargets/"+mt.id(), obj{"freeformTags": obj{"shared": "true", "department": "o"}}, "If-Match", etag), http.StatusOK)
	if updated.obj()["freeformTags"].(obj)["department"] != "o" {
		t.Fatalf("update = %v", updated.body)
	}
	if r := send(t, s, http.MethodPut, "/20171215/mountTargets/"+mt.id(), obj{"freeformTags": obj{}}, "If-Match", etag); r.code != http.StatusPreconditionFailed {
		t.Errorf("a stale etag = %d", r.code)
	}
	if r := send(t, s, http.MethodPut, "/20171215/mountTargets/"+mt.id(), obj{"kerberos": obj{"kerberosRealm": "x"}}); r.code != http.StatusBadRequest {
		t.Errorf("kerberos = %d", r.code)
	}
}

func TestAFailedCreateEndsFailedAndGivesBackItsAddress(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "filestorage.mountTargets.create", Nth: 1, Fault: fault.FailOperation(http.StatusInternalServerError)})
	n := core.New()
	s := filestorage.New(filestorage.WithNetwork(n), filestorage.WithFaults(faults))
	sn := subnet(t, n)
	mt := mountTarget(t, s, sn)
	if st := must(t, send(t, s, http.MethodGet, "/20171215/mountTargets/"+mt.id(), nil), http.StatusOK).str("lifecycleState"); st != "FAILED" {
		t.Fatalf("state = %s, want FAILED", st)
	}
	if len(n.PrivateIPs()) != 0 {
		t.Errorf("private IPs = %v", n.PrivateIPs())
	}
	if ip := mountTarget(t, s, sn).obj()["privateIpIds"].([]any)[0].(string); ip == mt.obj()["privateIpIds"].([]any)[0].(string) {
		t.Errorf("the second mount target reuses the OCID %s", ip)
	}
}

func TestDeletedResourcesAgeOut(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := filestorage.New(filestorage.WithClock(func() time.Time { return now }))
	fs := fileSystem(t, s, "fs")
	set := mountTarget(t, s, "ocid1.subnet.oc1.iad.any").str("exportSetId")
	ex := must(t, export(t, s, set, fs, "/fs"), http.StatusOK).id()
	must(t, send(t, s, http.MethodDelete, "/20171215/exports/"+ex, nil), http.StatusNoContent)
	must(t, send(t, s, http.MethodDelete, "/20171215/fileSystems/"+fs, nil), http.StatusNoContent)
	must(t, send(t, s, http.MethodGet, "/20171215/fileSystems/"+fs, nil), http.StatusOK)
	now = now.Add(59 * time.Minute)
	if got := s.FileSystems(); len(got) != 1 || got[0].LifecycleState != "DELETED" || len(s.Exports()) != 1 {
		t.Fatalf("within the hour = %+v, %+v", got, s.Exports())
	}
	now = now.Add(2 * time.Minute)
	if len(s.FileSystems()) != 0 || len(s.Exports()) != 0 || len(s.MountTargets()) != 1 {
		t.Errorf("after the hour = %+v, %+v, %+v", s.FileSystems(), s.Exports(), s.MountTargets())
	}
}

func TestPolicyRefusesWith404(t *testing.T) {
	p := access.Allow("FILE_SYSTEM_*", "MOUNT_TARGET_CREATE")
	s := filestorage.New(filestorage.WithPolicy(p))
	fileSystem(t, s, "fs")
	r := send(t, s, http.MethodPost, "/20171215/mountTargets", obj{"compartmentId": compartment, "availabilityDomain": ad, "subnetId": "ocid1.subnet.oc1.iad.x"})
	if r.code != http.StatusNotFound || r.str("code") != "NotAuthorizedOrNotFound" {
		t.Fatalf("create = %d %v", r.code, r.body)
	}
	if d := p.Denials(); len(d) != 1 || strings.Join(d[0].Missing, ",") != "VNIC_CREATE,SUBNET_ATTACH" {
		t.Errorf("denials = %+v", d)
	}
}
