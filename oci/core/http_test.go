package core_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/oci/core"
)

const (
	compartment = "ocid1.compartment.oc1..example"
	image       = "ocid1.image.oc1.iad.example"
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

func (r response) list() []any { l, _ := r.body.([]any); return l }

func send(tb testing.TB, s *core.Server, method, path string, body any, header ...string) response {
	tb.Helper()
	return do(tb, s, request(tb, method, path, body, header...))
}

func request(tb testing.TB, method, path string, body any, header ...string) *http.Request {
	tb.Helper()
	var b string
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			tb.Fatal(err)
		}
		b = string(raw)
	}
	r := httptest.NewRequest(method, "/20160918/"+path, strings.NewReader(b))
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	return r
}

func do(tb testing.TB, s *core.Server, r *http.Request) response {
	tb.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	out := response{code: rec.Code, header: rec.Header()}
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.body); err != nil {
			tb.Fatalf("%s %s: %v in %q", r.Method, r.URL.Path, err, rec.Body)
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

func newServer(opts ...core.Option) *core.Server {
	return core.New(append([]core.Option{core.WithImage(core.Image{ID: image, DisplayName: "Oracle-Linux-9"})}, opts...)...)
}

// network makes a VCN with an internet gateway, a route table to it, a
// security list and a subnet, and returns their OCIDs.
func network(tb testing.TB, s *core.Server, cidr, subnetCIDR string, prohibit bool) (vcn, igw, rt, sl, subnet string) {
	tb.Helper()
	vcn = must(tb, send(tb, s, http.MethodPost, "vcns", obj{"compartmentId": compartment, "cidrBlocks": []string{cidr}, "displayName": "net", "dnsLabel": "net"}), http.StatusOK).id()
	igw = must(tb, send(tb, s, http.MethodPost, "internetGateways", obj{"compartmentId": compartment, "vcnId": vcn, "isEnabled": true}), http.StatusOK).id()
	rt = must(tb, send(tb, s, http.MethodPost, "routeTables", obj{
		"compartmentId": compartment, "vcnId": vcn, "displayName": "net-public-rt",
		"routeRules": []obj{{"networkEntityId": igw, "destination": "0.0.0.0/0", "destinationType": "CIDR_BLOCK"}},
	}), http.StatusOK).id()
	sl = must(tb, send(tb, s, http.MethodPost, "securityLists", obj{
		"compartmentId": compartment, "vcnId": vcn, "displayName": "net-sl",
		"ingressSecurityRules": []obj{{"source": "0.0.0.0/0", "protocol": "6", "tcpOptions": obj{"destinationPortRange": obj{"min": 22, "max": 22}}}},
		"egressSecurityRules":  []obj{{"destination": "0.0.0.0/0", "protocol": "all"}},
	}), http.StatusOK).id()
	subnet = must(tb, send(tb, s, http.MethodPost, "subnets", obj{
		"compartmentId": compartment, "vcnId": vcn, "cidrBlock": subnetCIDR,
		"routeTableId": rt, "securityListIds": []string{sl}, "dnsLabel": "sub", "prohibitPublicIpOnVnic": prohibit,
	}), http.StatusOK).id()
	return vcn, igw, rt, sl, subnet
}

func launchBody(subnet, name string) obj {
	return obj{
		"compartmentId": compartment, "availabilityDomain": ad, "shape": "VM.Standard.E4.Flex", "displayName": name,
		"createVnicDetails": obj{"subnetId": subnet, "hostnameLabel": name},
		"sourceDetails":     obj{"sourceType": "image", "imageId": image, "bootVolumeSizeInGBs": 60},
		"shapeConfig":       obj{"ocpus": 2}, "metadata": obj{"user_data": "IyEvYmluL3NoCg=="},
		"freeformTags": obj{"team": "s1"},
	}
}

func TestANetworkComesApartInOrder(t *testing.T) {
	s := newServer()
	vcn, igw, rt, sl, subnet := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	v := must(t, send(t, s, http.MethodGet, "vcns/"+vcn, nil), http.StatusOK).obj()
	if v["lifecycleState"] != "AVAILABLE" || v["vcnDomainName"] != "net.oraclevcn.com" {
		t.Fatalf("vcn = %v", v)
	}
	for kind, id := range map[string]any{"routeTables": v["defaultRouteTableId"], "securityLists": v["defaultSecurityListId"], "dhcps": v["defaultDhcpOptionsId"]} {
		must(t, send(t, s, http.MethodGet, fmt.Sprintf("%s/%s", kind, id), nil), http.StatusOK)
	}
	sn := must(t, send(t, s, http.MethodGet, "subnets/"+subnet, nil), http.StatusOK).obj()
	if sn["subnetDomainName"] != "sub.net.oraclevcn.com" || sn["virtualRouterIp"] != "10.0.0.1" {
		t.Errorf("subnet = %v", sn)
	}

	for _, tc := range []struct{ name, path, says string }{
		{"a VCN with a subnet", "vcns/" + vcn, subnet},
		{"a gateway a route targets", "internetGateways/" + igw, rt},
		{"a route table a subnet uses", "routeTables/" + rt, subnet},
		{"a security list a subnet uses", "securityLists/" + sl, subnet},
		{"a default security list", "securityLists/" + v["defaultSecurityListId"].(string), vcn},
	} {
		r := send(t, s, http.MethodDelete, tc.path, nil)
		if r.code != http.StatusConflict || r.obj()["code"] != "Conflict" || !strings.Contains(r.obj()["message"].(string), tc.says) {
			t.Errorf("delete %s = %d %v, want 409 naming %s", tc.name, r.code, r.body, tc.says)
		}
	}
	for _, path := range []string{"subnets/" + subnet, "securityLists/" + sl, "routeTables/" + rt, "internetGateways/" + igw, "vcns/" + vcn} {
		must(t, send(t, s, http.MethodDelete, path, nil), http.StatusNoContent)
		must(t, send(t, s, http.MethodGet, path, nil), http.StatusNotFound)
	}
	if n := len(s.RouteTables()) + len(s.SecurityLists()) + len(s.DhcpOptions()); n != 0 {
		t.Errorf("%d default resources left", n)
	}
}

func TestADeletedSubnetIsTerminatedForSomeReads(t *testing.T) {
	s := newServer(core.WithTerminatedNetworksVisible(2))
	vcn, _, _, _, subnet := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	must(t, send(t, s, http.MethodDelete, "subnets/"+subnet, nil), http.StatusNoContent)
	if st := must(t, send(t, s, http.MethodGet, "subnets/"+subnet, nil), http.StatusOK).obj()["lifecycleState"]; st != "TERMINATED" {
		t.Fatalf("after the delete = %v, want TERMINATED", st)
	}
	again := must(t, send(t, s, http.MethodPost, "subnets", obj{"compartmentId": compartment, "vcnId": vcn, "cidrBlock": "10.0.0.0/24", "dnsLabel": "sub"}), http.StatusOK).id()
	terminated := "subnets?compartmentId=" + compartment + "&vcnId=" + vcn + "&lifecycleState=TERMINATED"
	if l := must(t, send(t, s, http.MethodGet, terminated, nil), http.StatusOK).list(); len(l) != 1 || l[0].(obj)["id"] != subnet {
		t.Fatalf("TERMINATED subnets = %v, want %s", l, subnet)
	}
	must(t, send(t, s, http.MethodGet, "subnets/"+subnet, nil), http.StatusNotFound)
	if l := must(t, send(t, s, http.MethodGet, "subnets?compartmentId="+compartment, nil), http.StatusOK).list(); len(l) != 1 || l[0].(obj)["id"] != again {
		t.Errorf("subnets once it is gone = %v, want only %s", l, again)
	}
}

func TestATerminatedVcnOrSubnetRefusesChanges(t *testing.T) {
	s := newServer(core.WithTerminatedNetworksVisible(-1))
	vcn, igw, rt, sl, subnet := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	must(t, send(t, s, http.MethodDelete, "subnets/"+subnet, nil), http.StatusNoContent)
	if r := send(t, s, http.MethodDelete, "subnets/"+subnet, nil); r.code != http.StatusNotFound || r.obj()["code"] != "NotAuthorizedOrNotFound" {
		t.Errorf("delete a TERMINATED subnet = %d %v, want 404", r.code, r.body)
	}
	if r := send(t, s, http.MethodPost, "instances", launchBody(subnet, "node-1")); r.code != http.StatusConflict || r.obj()["code"] != "IncorrectState" {
		t.Errorf("a launch into a TERMINATED subnet = %d %v, want 409 IncorrectState", r.code, r.body)
	}
	for _, path := range []string{"routeTables/" + rt, "securityLists/" + sl, "internetGateways/" + igw, "vcns/" + vcn} {
		must(t, send(t, s, http.MethodDelete, path, nil), http.StatusNoContent)
	}
	v := must(t, send(t, s, http.MethodGet, "vcns/"+vcn, nil), http.StatusOK).obj()
	if v["lifecycleState"] != "TERMINATED" {
		t.Fatalf("vcn after the delete = %v", v)
	}
	if l := must(t, send(t, s, http.MethodGet, "vcns?compartmentId="+compartment+"&lifecycleState=TERMINATED", nil), http.StatusOK).list(); len(l) != 1 {
		t.Errorf("TERMINATED VCNs = %v", l)
	}
	if l := must(t, send(t, s, http.MethodGet, "vcns?compartmentId="+compartment+"&lifecycleState=AVAILABLE", nil), http.StatusOK).list(); len(l) != 0 {
		t.Errorf("AVAILABLE VCNs = %v", l)
	}
	r := send(t, s, http.MethodPost, "subnets", obj{"compartmentId": compartment, "vcnId": vcn, "cidrBlock": "10.0.1.0/24"})
	if r.code != http.StatusConflict || r.obj()["code"] != "IncorrectState" || !strings.Contains(r.obj()["message"].(string), "TERMINATED") {
		t.Errorf("a subnet in a TERMINATED VCN = %d %v, want 409 IncorrectState", r.code, r.body)
	}
	must(t, send(t, s, http.MethodDelete, "vcns/"+vcn, nil), http.StatusNotFound)
	for kind, id := range map[string]any{"routeTables": v["defaultRouteTableId"], "securityLists": v["defaultSecurityListId"], "dhcps": v["defaultDhcpOptionsId"]} {
		must(t, send(t, s, http.MethodGet, fmt.Sprintf("%s/%s", kind, id), nil), http.StatusNotFound)
	}
	s.Settle()
	must(t, send(t, s, http.MethodGet, "vcns/"+vcn, nil), http.StatusNotFound)
	must(t, send(t, s, http.MethodGet, "subnets/"+subnet, nil), http.StatusNotFound)
	if len(s.Vcns())+len(s.Subnets()) != 0 {
		t.Errorf("after settling: %v, %v", s.Vcns(), s.Subnets())
	}
}

func TestSettleStepsADeleteThroughTerminated(t *testing.T) {
	s := newServer(core.WithSettleAfter(-1), core.WithTerminatedNetworksVisible(-1))
	_, _, _, _, subnet := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	s.Settle()
	must(t, send(t, s, http.MethodDelete, "subnets/"+subnet, nil), http.StatusNoContent)
	for _, want := range []string{"TERMINATING", "TERMINATED"} {
		if st := must(t, send(t, s, http.MethodGet, "subnets/"+subnet, nil), http.StatusOK).obj()["lifecycleState"]; st != want {
			t.Fatalf("state = %v, want %s", st, want)
		}
		s.Settle()
	}
	must(t, send(t, s, http.MethodGet, "subnets/"+subnet, nil), http.StatusNotFound)
}

func TestSubnetsMustFitTheirVcn(t *testing.T) {
	s := newServer()
	vcn, _, _, _, _ := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	for _, tc := range []struct {
		name string
		body obj
		says string
	}{
		{"outside the VCN", obj{"cidrBlock": "10.1.0.0/24"}, "not within the CIDR blocks"},
		{"overlapping another", obj{"cidrBlock": "10.0.0.128/25"}, "overlaps"},
		{"not a network address", obj{"cidrBlock": "10.0.1.1/24"}, "10.0.1.0/24"},
		{"a DNS label taken", obj{"cidrBlock": "10.0.2.0/24", "dnsLabel": "sub"}, "already in use"},
		{"IPv6", obj{"cidrBlock": "10.0.2.0/24", "ipv6CidrBlock": "fd00::/64"}, "not supported"},
		{"an unknown field", obj{"cidrBlock": "10.0.2.0/24", "bogus": 1}, "bogus"},
		{"an availability domain that does not exist", obj{"cidrBlock": "10.0.2.0/24", "availabilityDomain": "Sqll:US-ASHBURN-AD-9"}, "does not exist"},
	} {
		tc.body["compartmentId"], tc.body["vcnId"] = compartment, vcn
		r := send(t, s, http.MethodPost, "subnets", tc.body)
		if r.code != http.StatusBadRequest || r.obj()["code"] != "InvalidParameter" || !strings.Contains(r.obj()["message"].(string), tc.says) {
			t.Errorf("%s = %d %v, want 400 saying %q", tc.name, r.code, r.body, tc.says)
		}
	}
}

func TestALaunchedInstanceGetsAVnicInItsSubnet(t *testing.T) {
	s := newServer(core.WithSettleAfter(2))
	_, _, _, _, public := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	if r := send(t, s, http.MethodPost, "instances", launchBody(public, "node-1")); r.code != http.StatusConflict || r.obj()["code"] != "IncorrectState" {
		t.Fatalf("a launch into a PROVISIONING subnet = %d %v, want 409 IncorrectState", r.code, r.body)
	}
	if _, err := s.AllocatePrivateIP(core.PrivateIPRequest{SubnetID: public, CompartmentID: compartment}); err == nil || !strings.Contains(err.Error(), "PROVISIONING") {
		t.Fatalf("an address in a PROVISIONING subnet = %v, want refused", err)
	}
	s.Settle()
	launched := must(t, send(t, s, http.MethodPost, "instances", launchBody(public, "node-1")), http.StatusOK)
	id := launched.id()
	if launched.obj()["lifecycleState"] != "PROVISIONING" || launched.header.Get("etag") == "" {
		t.Fatalf("launch = %v %v", launched.body, launched.header)
	}
	for range 2 {
		atts := must(t, send(t, s, http.MethodGet, "vnicAttachments?compartmentId="+compartment+"&instanceId="+id, nil), http.StatusOK).list()
		if len(atts) != 1 || atts[0].(obj)["lifecycleState"] != "ATTACHING" || atts[0].(obj)["vnicId"] != nil {
			t.Fatalf("attachments while provisioning = %v", atts)
		}
	}
	inst := must(t, send(t, s, http.MethodGet, "instances/"+id, nil), http.StatusOK).obj()
	if inst["lifecycleState"] != "RUNNING" || inst["shapeConfig"].(obj)["memoryInGBs"] != 32.0 || inst["region"] != "us-ashburn-1" {
		t.Fatalf("instance = %v", inst)
	}
	att := must(t, send(t, s, http.MethodGet, "vnicAttachments?compartmentId="+compartment+"&instanceId="+id, nil), http.StatusOK).list()[0].(obj)
	vnic := must(t, send(t, s, http.MethodGet, fmt.Sprint("vnics/", att["vnicId"]), nil), http.StatusOK).obj()
	if vnic["privateIp"] != "10.0.0.2" || !strings.HasPrefix(vnic["publicIp"].(string), "150.136.") || vnic["hostnameLabel"] != "node-1" {
		t.Errorf("vnic = %v", vnic)
	}
	r := send(t, s, http.MethodPost, "instances", launchBody(public, "node-1"))
	if r.code != http.StatusConflict || !strings.Contains(r.obj()["message"].(string), "hostname label node-1") {
		t.Errorf("a second node-1 = %d %v, want 409", r.code, r.body)
	}
	both := launchBody(public, "node-2")
	both["hostnameLabel"] = "node-3"
	if r := send(t, s, http.MethodPost, "instances", both); r.code != http.StatusBadRequest || r.obj()["code"] != "InvalidParameter" {
		t.Errorf("two hostname labels = %d %v, want 400", r.code, r.body)
	}
	both["hostnameLabel"] = "node-2"
	must(t, send(t, s, http.MethodPost, "instances", both), http.StatusOK)
	r = send(t, s, http.MethodDelete, "subnets/"+public, nil)
	if r.code != http.StatusConflict || !strings.Contains(r.obj()["message"].(string), att["vnicId"].(string)) {
		t.Errorf("delete a subnet with a VNIC = %d %v, want 409", r.code, r.body)
	}
}

func TestAPrivateSubnetGivesNoPublicIP(t *testing.T) {
	s := newServer()
	_, _, _, _, private := network(t, s, "10.0.0.0/16", "10.0.0.0/24", true)
	body := launchBody(private, "node-1")
	body["createVnicDetails"].(obj)["assignPublicIp"] = true
	if r := send(t, s, http.MethodPost, "instances", body); r.code != http.StatusBadRequest {
		t.Errorf("a public IP in a private subnet = %d %v, want 400", r.code, r.body)
	}
	must(t, send(t, s, http.MethodPost, "instances", launchBody(private, "node-1")), http.StatusOK)
	if v := s.Vnics()[0]; v.PublicIP != "" || v.PrivateIP != "10.0.0.2" {
		t.Errorf("vnic = %+v", v)
	}
}

func TestASubnetRunsOutOfAddresses(t *testing.T) {
	s := newServer()
	vcn := must(t, send(t, s, http.MethodPost, "vcns", obj{"compartmentId": compartment, "cidrBlock": "10.0.0.0/16"}), http.StatusOK).id()
	subnet := must(t, send(t, s, http.MethodPost, "subnets", obj{"compartmentId": compartment, "vcnId": vcn, "cidrBlock": "10.0.1.8/29"}), http.StatusOK).id()
	var addrs []string
	for i := range 5 {
		must(t, send(t, s, http.MethodPost, "instances", launchBody(subnet, fmt.Sprint("n", i))), http.StatusOK)
		addrs = append(addrs, s.Vnics()[len(s.Vnics())-1].PrivateIP)
	}
	slices.Sort(addrs)
	if got := strings.Join(addrs, ","); got != "10.0.1.10,10.0.1.11,10.0.1.12,10.0.1.13,10.0.1.14" {
		t.Errorf("addresses = %s", got)
	}
	if r := send(t, s, http.MethodPost, "instances", launchBody(subnet, "n5")); r.code != http.StatusConflict {
		t.Errorf("a sixth launch = %d %v, want 409", r.code, r.body)
	}
}

func TestInstanceActionsAndTermination(t *testing.T) {
	s := newServer(core.WithSettleAfter(-1))
	_, _, _, _, subnet := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	s.Settle()
	id := must(t, send(t, s, http.MethodPost, "instances", launchBody(subnet, "node-1")), http.StatusOK).id()
	r := send(t, s, http.MethodPost, "instances/"+id+"?action=SOFTSTOP", nil)
	if r.code != http.StatusConflict || r.obj()["code"] != "IncorrectState" {
		t.Fatalf("stop while provisioning = %d %v, want 409 IncorrectState", r.code, r.body)
	}
	s.Settle()
	must(t, send(t, s, http.MethodPost, "instances/"+id+"?action=SOFTRESET", nil), http.StatusOK)
	for _, action := range []string{"STOP", "SOFTSTOP", "RESET"} {
		if r := send(t, s, http.MethodPost, "instances/"+id+"?action="+action, nil); r.code != http.StatusConflict || r.obj()["code"] != "IncorrectState" {
			t.Errorf("%s during a reset = %d %v, want 409 IncorrectState", action, r.code, r.body)
		}
	}
	s.Settle()
	if st := s.Instances()[0].LifecycleState; st != "RUNNING" {
		t.Fatalf("after the reset = %s", st)
	}
	if st := must(t, send(t, s, http.MethodPost, "instances/"+id+"?action=SOFTSTOP", nil), http.StatusOK).obj()["lifecycleState"]; st != "STOPPING" {
		t.Fatalf("stop = %v", st)
	}
	must(t, send(t, s, http.MethodPost, "instances/"+id+"?action=STOP", nil), http.StatusOK)
	s.Settle()
	if st := s.Instances()[0].LifecycleState; st != "STOPPED" {
		t.Fatalf("after settling = %s", st)
	}
	if r := send(t, s, http.MethodPost, "instances/"+id+"?action=BOGUS", nil); r.code != http.StatusBadRequest {
		t.Errorf("a bogus action = %d", r.code)
	}
	must(t, send(t, s, http.MethodDelete, "instances/"+id+"?preserveBootVolume=false", nil), http.StatusNoContent)
	must(t, send(t, s, http.MethodDelete, "instances/"+id, nil), http.StatusNoContent)
	if st := must(t, send(t, s, http.MethodGet, "instances/"+id, nil), http.StatusOK).obj()["lifecycleState"]; st != "TERMINATING" {
		t.Fatalf("after terminate = %v", st)
	}
	s.Settle()
	must(t, send(t, s, http.MethodDelete, "instances/"+id, nil), http.StatusNotFound)
	list := must(t, send(t, s, http.MethodGet, "instances?compartmentId="+compartment+"&lifecycleState=TERMINATED", nil), http.StatusOK).list()
	if len(list) != 1 || len(s.Vnics()) != 0 || len(s.PrivateIPs()) != 0 || len(s.PublicIPs()) != 0 {
		t.Errorf("after termination: %v, %d VNICs, %d private and %d public IPs", list, len(s.Vnics()), len(s.PrivateIPs()), len(s.PublicIPs()))
	}
	must(t, send(t, s, http.MethodDelete, "subnets/"+subnet, nil), http.StatusNoContent)
}

func TestRetryTokensReplayTheFirstAnswer(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "core.instances.launch", Nth: 1, Fault: fault.FailAfter(http.StatusInternalServerError)})
	s := newServer(core.WithFaults(faults))
	_, _, _, _, subnet := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	if r := send(t, s, http.MethodPost, "instances", launchBody(subnet, "node-1"), "opc-retry-token", "t1"); r.code != http.StatusInternalServerError {
		t.Fatalf("first launch = %d %v", r.code, r.body)
	}
	if n := len(s.Instances()); n != 1 {
		t.Fatalf("after a launch that failed after it took effect: %d instances", n)
	}
	again := must(t, send(t, s, http.MethodPost, "instances", launchBody(subnet, "node-1"), "opc-retry-token", "t1"), http.StatusOK)
	if again.id() != s.Instances()[0].ID || len(s.Instances()) != 1 {
		t.Errorf("retry = %v, instances %v", again.body, s.Instances())
	}
	r := send(t, s, http.MethodPost, "instances", launchBody(subnet, "node-2"), "opc-retry-token", "t1")
	if r.code != http.StatusConflict || r.obj()["code"] != "InvalidatedRetryToken" {
		t.Errorf("another request with the token = %d %v", r.code, r.body)
	}
}

func TestIfMatchGuardsUpdates(t *testing.T) {
	s := newServer()
	_, _, _, sl, _ := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	etag := must(t, send(t, s, http.MethodGet, "securityLists/"+sl, nil), http.StatusOK).header.Get("etag")
	rules := obj{"ingressSecurityRules": []obj{{"source": "10.0.0.0/16", "protocol": "all"}}}
	r := must(t, send(t, s, http.MethodPut, "securityLists/"+sl, rules, "If-Match", etag), http.StatusOK)
	if r.header.Get("etag") == etag || len(r.obj()["ingressSecurityRules"].([]any)) != 1 || len(r.obj()["egressSecurityRules"].([]any)) != 1 {
		t.Fatalf("update = %v %v", r.body, r.header)
	}
	if r := send(t, s, http.MethodPut, "securityLists/"+sl, rules, "If-Match", etag); r.code != http.StatusPreconditionFailed || r.obj()["code"] != "NoEtagMatch" {
		t.Errorf("a stale etag = %d %v, want 412", r.code, r.body)
	}
}

func TestAFailedVcnCreateTakesWhatWasMadeInIt(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "core.vcns.create", Nth: 1, Fault: fault.FailOperation(http.StatusInternalServerError)})
	s := newServer(core.WithFaults(faults), core.WithSettleAfter(-1))
	vcn, _, _, _, _ := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	if n := len(s.Subnets()) + len(s.InternetGateways()) + len(s.RouteTables()) + len(s.SecurityLists()) + len(s.DhcpOptions()); n != 7 {
		t.Fatalf("made in the VCN while it provisions: %d resources, want 7", n)
	}
	s.Settle()
	must(t, send(t, s, http.MethodGet, "vcns/"+vcn, nil), http.StatusNotFound)
	if n := len(s.Subnets()) + len(s.InternetGateways()) + len(s.RouteTables()) + len(s.SecurityLists()) + len(s.DhcpOptions()); n != 0 {
		t.Errorf("after the create failed: %d resources left", n)
	}
}

func TestTerminatedInstancesAgeOut(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := newServer(core.WithClock(func() time.Time { return now }))
	_, _, _, _, subnet := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	id := must(t, send(t, s, http.MethodPost, "instances", launchBody(subnet, "node-1")), http.StatusOK).id()
	must(t, send(t, s, http.MethodDelete, "instances/"+id, nil), http.StatusNoContent)
	must(t, send(t, s, http.MethodGet, "instances/"+id, nil), http.StatusOK)
	now = now.Add(59 * time.Minute)
	if got := s.Instances(); len(got) != 1 || got[0].LifecycleState != "TERMINATED" {
		t.Fatalf("within the hour = %+v", got)
	}
	now = now.Add(2 * time.Minute)
	if got, atts := s.Instances(), s.VnicAttachments(); len(got) != 0 || len(atts) != 0 {
		t.Errorf("after the hour = %+v, %+v", got, atts)
	}
}

func TestAFailedLaunchEndsTerminated(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "core.instances.launch", Fault: fault.FailOperation(http.StatusInternalServerError)})
	s := newServer(core.WithFaults(faults))
	_, _, _, _, subnet := network(t, s, "10.0.0.0/16", "10.0.0.0/24", false)
	id := must(t, send(t, s, http.MethodPost, "instances", launchBody(subnet, "node-1")), http.StatusOK).id()
	if st := must(t, send(t, s, http.MethodGet, "instances/"+id, nil), http.StatusOK).obj()["lifecycleState"]; st != "TERMINATED" {
		t.Errorf("state = %v, want TERMINATED", st)
	}
}

func TestPolicyRefusesWith404(t *testing.T) {
	p := access.Allow("VCN_READ")
	s := newServer(core.WithPolicy(p))
	r := send(t, s, http.MethodPost, "vcns", obj{"compartmentId": compartment, "cidrBlock": "10.0.0.0/16"})
	if r.code != http.StatusNotFound || r.obj()["code"] != "NotAuthorizedOrNotFound" {
		t.Fatalf("create = %d %v", r.code, r.body)
	}
	if d := p.Denials(); len(d) != 1 || d[0].Missing[0] != "VCN_CREATE" {
		t.Errorf("denials = %v", d)
	}
	must(t, send(t, s, http.MethodGet, "vcns?compartmentId="+compartment, nil), http.StatusOK)
}

func TestListsPageAndFilter(t *testing.T) {
	s := newServer()
	for i := range 5 {
		must(t, send(t, s, http.MethodPost, "vcns", obj{"compartmentId": compartment, "cidrBlock": "10.0.0.0/16", "displayName": fmt.Sprint("v", i%2)}), http.StatusOK)
	}
	must(t, send(t, s, http.MethodPost, "vcns", obj{"compartmentId": "ocid1.compartment.oc1..other", "cidrBlock": "10.0.0.0/16", "displayName": "v0"}), http.StatusOK)
	seen := map[string]bool{}
	page := ""
	for {
		r := must(t, send(t, s, http.MethodGet, "vcns?limit=2&displayName=v0&compartmentId="+compartment+page, nil), http.StatusOK)
		for _, v := range r.list() {
			seen[v.(obj)["id"].(string)] = true
		}
		if r.header.Get("opc-next-page") == "" {
			break
		}
		page = "&page=" + r.header.Get("opc-next-page")
	}
	if len(seen) != 3 {
		t.Errorf("v0 in the compartment = %d, want 3", len(seen))
	}
	for _, q := range []string{"", "compartmentId=" + compartment + "&sortBy=NAME", "compartmentId=" + compartment + "&bogus=1", "compartmentId=" + compartment + "&lifecycleState=GONE"} {
		if r := send(t, s, http.MethodGet, "vcns?"+q, nil); r.code != http.StatusBadRequest {
			t.Errorf("list ?%s = %d, want 400", q, r.code)
		}
	}
}

func TestUnimplementedAnswers404(t *testing.T) {
	s := newServer()
	for _, path := range []string{"images", "shapes", "drgs"} {
		if r := send(t, s, http.MethodGet, path+"?compartmentId="+compartment, nil); r.code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, r.code)
		}
	}
}
