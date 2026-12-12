package route53_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsroute53 "github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/route53"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

func createPublicZone(t *testing.T, c *awsroute53.Client, name, ref string) *awsroute53.CreateHostedZoneOutput {
	t.Helper()
	out, err := c.CreateHostedZone(t.Context(), &awsroute53.CreateHostedZoneInput{
		Name:             aws.String(name),
		CallerReference:  aws.String(ref),
		HostedZoneConfig: &types.HostedZoneConfig{Comment: aws.String("public zone")},
	})
	if err != nil {
		t.Fatalf("create public %s: %v", name, err)
	}
	return out
}

// listByName lists every zone as "name id" through ListHostedZonesByName, following its
// next DNS name and zone ID, and checks each page holds at most maxItems, or 100 when nil.
func listByName(t *testing.T, c *awsroute53.Client, maxItems *int32) []string {
	t.Helper()
	limit := int(aws.ToInt32(maxItems))
	if maxItems == nil {
		limit = 100
	}
	var got []string
	in := &awsroute53.ListHostedZonesByNameInput{MaxItems: maxItems}
	for {
		page, err := c.ListHostedZonesByName(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.HostedZones) > limit || aws.ToInt32(page.MaxItems) != int32(limit) {
			t.Fatalf("page of %d with MaxItems %d, want at most %d", len(page.HostedZones), aws.ToInt32(page.MaxItems), limit)
		}
		for _, z := range page.HostedZones {
			got = append(got, aws.ToString(z.Name)+" "+strings.TrimPrefix(aws.ToString(z.Id), "/hostedzone/"))
		}
		if !page.IsTruncated {
			if page.NextDNSName != nil || page.NextHostedZoneId != nil {
				t.Fatalf("last page names a next zone: %v %v", aws.ToString(page.NextDNSName), aws.ToString(page.NextHostedZoneId))
			}
			return got
		}
		if len(page.HostedZones) != limit {
			t.Fatalf("truncated page of %d, want %d", len(page.HostedZones), limit)
		}
		in.DNSName, in.HostedZoneId = page.NextDNSName, page.NextHostedZoneId
	}
}

func TestPublicHostedZone(t *testing.T) {
	s := route53.New()
	c := newClient(t, s)
	out := createPublicZone(t, c, "Example.com", "public-1")
	id := aws.ToString(out.HostedZone.Id)
	servers := out.DelegationSet.NameServers
	if aws.ToString(out.HostedZone.Name) != "example.com." || out.HostedZone.Config.PrivateZone ||
		aws.ToString(out.HostedZone.Config.Comment) != "public zone" || aws.ToInt64(out.HostedZone.ResourceRecordSetCount) != 2 ||
		out.VPC != nil || len(servers) != 4 || out.ChangeInfo.Status != types.ChangeStatusInsync {
		t.Fatalf("create = %+v %+v %+v %+v", out.HostedZone, out.DelegationSet, out.VPC, out.ChangeInfo)
	}
	for _, ns := range servers {
		if !strings.HasPrefix(ns, "ns-") || strings.HasSuffix(ns, ".") {
			t.Fatalf("name server %q, want ns-N.awsdns-NN.tld without a trailing dot", ns)
		}
	}

	got, err := c.GetHostedZone(t.Context(), &awsroute53.GetHostedZoneInput{Id: aws.String(id)})
	if err != nil {
		t.Fatal(err)
	}
	if got.HostedZone.Config.PrivateZone || got.DelegationSet == nil || !slices.Equal(got.DelegationSet.NameServers, servers) || len(got.VPCs) != 0 {
		t.Fatalf("get = %+v %+v %+v", got.HostedZone, got.DelegationSet, got.VPCs)
	}
	records := s.RecordSets(id)
	wantNS := make([]string, 0, len(servers))
	for _, ns := range servers {
		wantNS = append(wantNS, ns+".")
	}
	if len(records) != 2 || records[0].Type != "NS" || !slices.Equal(records[0].Values, wantNS) ||
		records[1].Type != "SOA" || !strings.HasPrefix(records[1].Values[0], servers[0]+". awsdns-hostmaster.amazon.com. ") {
		t.Fatalf("record sets = %+v, want NS %v and an SOA naming %s", records, wantNS, servers[0])
	}
	if _, err := changeRecords(t, c, id, change(types.ChangeActionCreate, "www.example.com", types.RRTypeA, 300, "192.0.2.10")); err != nil {
		t.Fatal(err)
	}

	again := createPublicZone(t, c, "example.com", "public-2")
	if slices.ContainsFunc(again.DelegationSet.NameServers, func(ns string) bool { return slices.Contains(servers, ns) }) {
		t.Fatalf("two public zones of one name share name servers: %v and %v", servers, again.DelegationSet.NameServers)
	}
	privA := createZone(t, c, "example.com", "private-a", vpcA)
	createZone(t, c, "example.com", "private-b", vpcB)
	if _, err := c.CreateHostedZone(t.Context(), createInput("example.com", "private-a-again", vpcA)); sdkerr.AWSCode(err) != "ConflictingDomainExists" {
		t.Fatalf("a second private zone of the name in one VPC = %v", err)
	}
	private, err := c.GetHostedZone(t.Context(), &awsroute53.GetHostedZoneInput{Id: aws.String(privA)})
	if err != nil || !private.HostedZone.Config.PrivateZone || private.DelegationSet != nil || len(private.VPCs) != 1 {
		t.Fatalf("get private = %+v, %v", private, err)
	}

	zones, err := c.ListHostedZones(t.Context(), &awsroute53.ListHostedZonesInput{})
	if err != nil || len(zones.HostedZones) != 4 || zones.IsTruncated || aws.ToString(zones.HostedZones[0].Id) != id {
		t.Fatalf("list = %+v, %v", zones, err)
	}
	var public int
	for _, z := range zones.HostedZones {
		if !z.Config.PrivateZone {
			public++
		}
	}
	if public != 2 {
		t.Fatalf("listed %d public zones, want 2", public)
	}
	privates, err := c.ListHostedZones(t.Context(), &awsroute53.ListHostedZonesInput{HostedZoneType: types.HostedZoneTypePrivateHostedZone})
	if err != nil || len(privates.HostedZones) != 2 || !privates.HostedZones[0].Config.PrivateZone || !privates.HostedZones[1].Config.PrivateZone {
		t.Fatalf("list private = %+v, %v", privates, err)
	}
	if byName := listByName(t, c, aws.Int32(1)); len(byName) != 4 {
		t.Fatalf("listed by name %v, want 4 zones", byName)
	}
}

func TestPublicZoneVPCAssociation(t *testing.T) {
	s := route53.New(route53.WithVPCLookup(func(string, string) bool { return false }))
	c := newClient(t, s)
	id := aws.ToString(createPublicZone(t, c, "example.com", "ref").HostedZone.Id)
	vpc := &types.VPC{VPCId: aws.String(vpcA), VPCRegion: region}

	_, err := c.AssociateVPCWithHostedZone(t.Context(), &awsroute53.AssociateVPCWithHostedZoneInput{HostedZoneId: aws.String(id), VPC: vpc})
	if _, ok := errors.AsType[*types.PublicZoneVPCAssociation](err); !ok || sdkerr.AWSStatus(err) != http.StatusBadRequest {
		t.Fatalf("associate a VPC with a public zone = %v", err)
	}
	_, err = c.DisassociateVPCFromHostedZone(t.Context(), &awsroute53.DisassociateVPCFromHostedZoneInput{HostedZoneId: aws.String(id), VPC: vpc})
	if _, ok := errors.AsType[*types.VPCAssociationNotFound](err); !ok || sdkerr.AWSStatus(err) != http.StatusNotFound {
		t.Fatalf("disassociate a VPC from a public zone = %v", err)
	}
	if z, _ := s.LookupHostedZone(id); z.Private || len(z.VPCs) != 0 {
		t.Fatalf("zone = %+v", z)
	}
}

func TestPublicZoneTags(t *testing.T) {
	s := route53.New()
	c := newClient(t, s)
	id := strings.TrimPrefix(aws.ToString(createPublicZone(t, c, "example.com", "ref").HostedZone.Id), "/hostedzone/")
	if _, err := c.ChangeTagsForResource(t.Context(), &awsroute53.ChangeTagsForResourceInput{
		ResourceType: types.TagResourceTypeHostedzone, ResourceId: aws.String(id),
		AddTags: []types.Tag{{Key: aws.String("env"), Value: aws.String("test")}, {Key: aws.String("team"), Value: aws.String("dns")}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ChangeTagsForResource(t.Context(), &awsroute53.ChangeTagsForResourceInput{
		ResourceType: types.TagResourceTypeHostedzone, ResourceId: aws.String(id), RemoveTagKeys: []string{"team"},
	}); err != nil {
		t.Fatal(err)
	}
	out, err := c.ListTagsForResource(t.Context(), &awsroute53.ListTagsForResourceInput{ResourceType: types.TagResourceTypeHostedzone, ResourceId: aws.String(id)})
	if err != nil {
		t.Fatal(err)
	}
	if tags := out.ResourceTagSet.Tags; len(tags) != 1 || aws.ToString(tags[0].Key) != "env" || aws.ToString(tags[0].Value) != "test" {
		t.Fatalf("tags = %+v", tags)
	}
}

func TestListHostedZonesOrdersByNameThenID(t *testing.T) {
	s := route53.New()
	for _, z := range []route53.HostedZone{
		{ID: "ZNET", Name: "example.net"},
		{ID: "ZSUB", Name: "a.example.com"},
		{ID: "ZB", Name: "example.com"},
		{ID: "ZC", Name: "example.com", Private: true, VPCs: []route53.VPC{{Region: region, ID: vpcB}}},
		{ID: "ZA", Name: "example.com", Private: true, VPCs: []route53.VPC{{Region: region, ID: vpcA}}},
	} {
		if _, err := s.PutHostedZone(z); err != nil {
			t.Fatalf("PutHostedZone(%s): %v", z.ID, err)
		}
	}
	c := newClient(t, s)
	want := []string{"example.com. ZA", "example.com. ZB", "example.com. ZC", "a.example.com. ZSUB", "example.net. ZNET"}
	for _, n := range []int32{1, 2, 4} {
		if got := listByName(t, c, aws.Int32(n)); !slices.Equal(got, want) {
			t.Fatalf("listed %d at a time %v, want %v", n, got, want)
		}
	}
	page, err := c.ListHostedZonesByName(t.Context(), &awsroute53.ListHostedZonesByNameInput{MaxItems: aws.Int32(2)})
	if err != nil || aws.ToString(page.NextDNSName) != "example.com." || aws.ToString(page.NextHostedZoneId) != "ZC" {
		t.Fatalf("first page of 2 = %+v, %v", page, err)
	}
	page, err = c.ListHostedZonesByName(t.Context(), &awsroute53.ListHostedZonesByNameInput{DNSName: aws.String("example.com"), HostedZoneId: aws.String("ZB"), MaxItems: aws.Int32(1)})
	if err != nil || aws.ToString(page.HostedZones[0].Id) != "/hostedzone/ZB" || aws.ToString(page.DNSName) != "example.com" || aws.ToString(page.HostedZoneId) != "ZB" {
		t.Fatalf("page from example.com ZB = %+v, %v", page, err)
	}
}

func TestListHostedZonesDefaultPage(t *testing.T) {
	s := route53.New()
	for i := range 250 {
		z := route53.HostedZone{Name: fmt.Sprintf("zone-%03d.example.com", i)}
		if i%2 == 1 {
			z.Private, z.VPCs = true, []route53.VPC{{Region: region, ID: vpcA}}
		}
		if _, err := s.PutHostedZone(z); err != nil {
			t.Fatal(err)
		}
	}
	c := newClient(t, s)
	var want []string
	for _, z := range s.HostedZones() {
		want = append(want, z.Name+" "+z.ID)
	}
	if got := listByName(t, c, nil); !slices.Equal(got, want) {
		t.Fatalf("listed by name %d zones, want %d in the order HostedZones gives", len(got), len(want))
	}
	page, err := c.ListHostedZonesByName(t.Context(), &awsroute53.ListHostedZonesByNameInput{MaxItems: aws.Int32(500)})
	if err != nil || len(page.HostedZones) != 100 || !page.IsTruncated || aws.ToString(page.NextDNSName) != "zone-100.example.com." {
		t.Fatalf("a page of 500 = %d zones, %v", len(page.HostedZones), err)
	}

	var sizes []int
	ids := map[string]bool{}
	p := awsroute53.NewListHostedZonesPaginator(c, &awsroute53.ListHostedZonesInput{})
	for p.HasMorePages() {
		page, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, len(page.HostedZones))
		for _, z := range page.HostedZones {
			ids[aws.ToString(z.Id)] = true
		}
	}
	if !slices.Equal(sizes, []int{100, 100, 50}) || len(ids) != 250 {
		t.Fatalf("ListHostedZones pages %v with %d zones, want 100, 100 and 50 with 250", sizes, len(ids))
	}
	privates, err := c.ListHostedZones(t.Context(), &awsroute53.ListHostedZonesInput{HostedZoneType: types.HostedZoneTypePrivateHostedZone})
	if err != nil || len(privates.HostedZones) != 100 || !privates.IsTruncated {
		t.Fatalf("list private = %d zones, %v", len(privates.HostedZones), err)
	}
}

func TestPolicyCreatesAPublicZoneWithItsOwnAction(t *testing.T) {
	policy := access.Allow("route53:CreateHostedZone")
	c := newClient(t, route53.New(route53.WithPolicy(policy)))
	createPublicZone(t, c, "example.com", "ref")
	if denials, unused := policy.Denials(), policy.Unused(); len(denials) != 0 || len(unused) != 0 {
		t.Fatalf("Denials() = %+v, Unused() = %v", denials, unused)
	}
}
