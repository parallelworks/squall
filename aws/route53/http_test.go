package route53_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/parallelworks/squall/aws/route53"
)

const createZone = `<CreateHostedZoneRequest xmlns="https://route53.amazonaws.com/doc/2013-04-01/">
<Name>example.internal</Name><CallerReference>ref</CallerReference>
<VPC><VPCRegion>us-east-1</VPCRegion><VPCId>vpc-1</VPCId></VPC></CreateHostedZoneRequest>`

// do sends one request straight to s and returns the status and body.
func do(tb testing.TB, s *route53.Server, method, target, body string) (int, string) {
	tb.Helper()
	req := httptest.NewRequestWithContext(tb.Context(), method, target, strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func zoneID(tb testing.TB, s *route53.Server) string {
	tb.Helper()
	if code, body := do(tb, s, http.MethodPost, "/2013-04-01/hostedzone", createZone); code != http.StatusCreated {
		tb.Fatalf("create = %d %s", code, body)
	}
	return s.HostedZones()[0].ID
}

func TestErrorsUseTheRoute53Shape(t *testing.T) {
	s := route53.New()
	code, body := do(t, s, http.MethodGet, "/2013-04-01/hostedzone/ZMISSING", "")
	if want := `<ErrorResponse xmlns="https://route53.amazonaws.com/doc/2013-04-01/"><Error><Type>Sender</Type><Code>NoSuchHostedZone</Code>` +
		`<Message>No hosted zone found with ID: ZMISSING</Message></Error><RequestId>`; code != http.StatusNotFound || !strings.Contains(body, want) {
		t.Fatalf("get missing = %d %s", code, body)
	}

	id := zoneID(t, s)
	code, body = do(t, s, http.MethodPost, "/2013-04-01/hostedzone/"+id+"/rrset", `<ChangeResourceRecordSetsRequest><ChangeBatch><Changes>
<Change><Action>DELETE</Action><ResourceRecordSet><Name>a.example.internal</Name><Type>A</Type><TTL>60</TTL>
<ResourceRecords><ResourceRecord><Value>10.0.0.1</Value></ResourceRecord></ResourceRecords></ResourceRecordSet></Change>
</Changes></ChangeBatch></ChangeResourceRecordSetsRequest>`)
	if want := `<InvalidChangeBatch xmlns="https://route53.amazonaws.com/doc/2013-04-01/"><Messages><Message>Tried to delete resource record set ` +
		`[name=&#39;a.example.internal.&#39;, type=&#39;A&#39;] but it was not found</Message></Messages><RequestId>`; code != http.StatusBadRequest || !strings.Contains(body, want) {
		t.Fatalf("bad batch = %d %s", code, body)
	}
}

func TestRequestsTheServerCannotRead(t *testing.T) {
	s := route53.New()
	id := zoneID(t, s)
	for _, tc := range []struct {
		name, method, target, body string
		status                     int
		code                       string
	}{
		{"another API version", http.MethodGet, "/2012-12-12/hostedzone", "", http.StatusNotFound, "NotImplemented"},
		{"an unimplemented operation", http.MethodGet, "/2013-04-01/healthcheck", "", http.StatusNotFound, "NotImplemented"},
		{"an unknown parameter", http.MethodGet, "/2013-04-01/hostedzonesbyname?bogus=1", "", http.StatusBadRequest, "InvalidInput"},
		{"malformed XML", http.MethodPost, "/2013-04-01/hostedzone", "<CreateHostedZoneRequest>", http.StatusBadRequest, "InvalidInput"},
		{"a zone ID without a name", http.MethodGet, "/2013-04-01/hostedzonesbyname?hostedzoneid=" + id, "", http.StatusBadRequest, "InvalidInput"},
		{"a bad maxitems", http.MethodGet, "/2013-04-01/hostedzone/" + id + "/rrset?maxitems=0", "", http.StatusBadRequest, "InvalidInput"},
		{"a type without a name", http.MethodGet, "/2013-04-01/hostedzone/" + id + "/rrset?type=A", "", http.StatusBadRequest, "InvalidInput"},
		{"an empty change batch", http.MethodPost, "/2013-04-01/hostedzone/" + id + "/rrset", "<ChangeResourceRecordSetsRequest/>", http.StatusBadRequest, "InvalidInput"},
		{"a weighted record set", http.MethodPost, "/2013-04-01/hostedzone/" + id + "/rrset", `<ChangeResourceRecordSetsRequest><ChangeBatch><Changes>
<Change><Action>CREATE</Action><ResourceRecordSet><Name>a.example.internal</Name><Type>A</Type><SetIdentifier>one</SetIdentifier><Weight>1</Weight>
<TTL>60</TTL><ResourceRecords><ResourceRecord><Value>10.0.0.1</Value></ResourceRecord></ResourceRecords></ResourceRecordSet></Change>
</Changes></ChangeBatch></ChangeResourceRecordSetsRequest>`, http.StatusBadRequest, "InvalidInput"},
		{"an unknown hosted zone type", http.MethodGet, "/2013-04-01/hostedzone?hostedzonetype=PublicHostedZone", "", http.StatusBadRequest, "InvalidInput"},
		{"a reusable delegation set's zones", http.MethodGet, "/2013-04-01/hostedzone?delegationsetid=N1", "", http.StatusBadRequest, "InvalidInput"},
		{"a health check's tags", http.MethodGet, "/2013-04-01/tags/healthcheck/abc", "", http.StatusNotFound, "NoSuchHealthCheck"},
		{"an unknown resource type", http.MethodGet, "/2013-04-01/tags/bucket/abc", "", http.StatusBadRequest, "InvalidInput"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := do(t, s, tc.method, tc.target, tc.body)
			if code != tc.status || !strings.Contains(body, "<Code>"+tc.code+"</Code>") {
				t.Fatalf("%s %s = %d %s, want %d %s", tc.method, tc.target, code, body, tc.status, tc.code)
			}
		})
	}
}

func TestNamesReadBackAsRoute53ListsThem(t *testing.T) {
	s := route53.New()
	id := zoneID(t, s)
	code, body := do(t, s, http.MethodPost, "/2013-04-01/hostedzone/"+id+"/rrset", `<ChangeResourceRecordSetsRequest><ChangeBatch><Changes>
<Change><Action>CREATE</Action><ResourceRecordSet><Name>*.Example.Internal.</Name><Type>A</Type><TTL>60</TTL>
<ResourceRecords><ResourceRecord><Value>10.0.0.1</Value></ResourceRecord></ResourceRecords></ResourceRecordSet></Change>
<Change><Action>CREATE</Action><ResourceRecordSet><Name>\052.sub.example.internal</Name><Type>A</Type><TTL>60</TTL>
<ResourceRecords><ResourceRecord><Value>10.0.0.2</Value></ResourceRecord></ResourceRecords></ResourceRecordSet></Change>
</Changes></ChangeBatch></ChangeResourceRecordSetsRequest>`)
	if code != http.StatusOK {
		t.Fatalf("change = %d %s", code, body)
	}
	var names []string
	for _, rs := range s.RecordSets(id) {
		names = append(names, rs.Name)
	}
	if got, want := strings.Join(names, " "), `example.internal. example.internal. \052.example.internal. \052.sub.example.internal.`; got != want {
		t.Fatalf("names = %s, want %s", got, want)
	}
}

func TestPutHostedZone(t *testing.T) {
	s := route53.New()
	vpc := route53.VPC{Region: "us-east-1", ID: "vpc-1"}
	public, err := s.PutHostedZone(route53.HostedZone{ID: "Z00000000000000000001", Name: "Example.com", Tags: map[string]string{"env": "test"}})
	if err != nil {
		t.Fatal(err)
	}
	if public.Name != "example.com." || public.CallerReference != public.ID || public.Private || len(public.NameServers) != 4 {
		t.Fatalf("PutHostedZone = %+v", public)
	}
	if code, body := do(t, s, http.MethodPost, "/2013-04-01/hostedzone", createZone); code != http.StatusCreated || strings.Contains(body, public.ID) {
		t.Fatalf("create after seeding the first generated ID = %d %s", code, body)
	}
	private, err := s.PutHostedZone(route53.HostedZone{ID: "ZPRIVATE", Name: "example.com", CallerReference: "seeded", Private: true, VPCs: []route53.VPC{vpc}})
	if err != nil || private.NameServers != nil || s.RecordSets(private.ID)[0].Values[0] != "ns-1536.awsdns-00.co.uk." {
		t.Fatalf("PutHostedZone(private) = %+v, %v", private, err)
	}
	if replaced, err := s.PutHostedZone(route53.HostedZone{ID: public.ID, Name: "example.org", NameServers: []string{"NS1.Example.net."}}); err != nil ||
		replaced.NameServers[0] != "ns1.example.net" || s.RecordSets(public.ID)[0].Values[0] != "ns1.example.net." || replaced.Tags != nil {
		t.Fatalf("replace = %+v, %v", replaced, err)
	}
	if n := len(s.HostedZones()); n != 3 {
		t.Fatalf("%d zones, want 3", n)
	}

	for _, tc := range []struct {
		name string
		z    route53.HostedZone
	}{
		{"an invalid name", route53.HostedZone{Name: "bad..name"}},
		{"a lowercase ID", route53.HostedZone{ID: "zabc", Name: "example.com"}},
		{"a private zone without a VPC", route53.HostedZone{Name: "example.com", Private: true}},
		{"a public zone with a VPC", route53.HostedZone{Name: "example.com", VPCs: []route53.VPC{vpc}}},
		{"a private zone with name servers", route53.HostedZone{Name: "example.com", Private: true, VPCs: []route53.VPC{vpc}, NameServers: []string{"ns1.example.net"}}},
		{"a VPC without a region", route53.HostedZone{Name: "example.com", Private: true, VPCs: []route53.VPC{{ID: "vpc-2"}}}},
		{"a VPC twice", route53.HostedZone{Name: "example.net", Private: true, VPCs: []route53.VPC{vpc, vpc}}},
		{"a VPC another zone of the name has", route53.HostedZone{Name: "example.com", Private: true, VPCs: []route53.VPC{vpc}}},
		{"a taken caller reference", route53.HostedZone{Name: "example.net", CallerReference: "seeded"}},
		{"an invalid name server", route53.HostedZone{Name: "example.net", NameServers: []string{"bad..ns"}}},
		{"an aws: tag", route53.HostedZone{Name: "example.net", Tags: map[string]string{"aws:x": "y"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.PutHostedZone(tc.z); err == nil {
				t.Fatalf("PutHostedZone(%+v) succeeded", tc.z)
			}
		})
	}
	if n := len(s.HostedZones()); n != 3 {
		t.Fatalf("%d zones after failed puts, want 3", n)
	}
}
