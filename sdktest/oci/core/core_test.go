package core_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/core"
	"github.com/oracle/oci-go-sdk/v65/identity"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
	ocicore "github.com/parallelworks/squall/oci/core"
	ociidentity "github.com/parallelworks/squall/oci/identity"
	"github.com/parallelworks/squall/sdktest/internal/ocienv"
)

type clients struct {
	e       *ocienv.Env
	compute core.ComputeClient
	network core.VirtualNetworkClient
	ids     identity.IdentityClient
}

func setup(t *testing.T, o ocienv.Options) clients {
	t.Helper()
	e := ocienv.Start(t, o)
	c := clients{e: e, compute: e.Compute(t), network: e.Network(t), ids: e.IdentityClient(t)}
	c.compute.SetRegion(ocienv.Region)
	c.network.SetRegion(ocienv.Region)
	return c
}

func serviceError(t *testing.T, err error, status int, code string) common.ServiceError {
	t.Helper()
	se, ok := common.IsServiceError(err)
	if !ok || se.GetHTTPStatusCode() != status || se.GetCode() != code {
		t.Fatalf("err = %v, want %d %s", err, status, code)
	}
	return se
}

func poll(t *testing.T, what string, done func() bool) {
	t.Helper()
	for range 20 {
		if done() {
			return
		}
	}
	t.Fatalf("%s never happened", what)
}

var tags = map[string]string{"team": "s-1", "project": "n-1"}

// built is a network with internet and NAT access: a VCN whose default DHCP
// options use the subnet domain, gateways, route tables, security lists and
// a public and a private subnet in each availability domain.
type built struct {
	vcn               core.Vcn
	igw, nat          string
	publicRT, private string
	publicSL, privSL  string
	subnets           []core.Subnet
}

func buildNetwork(t *testing.T, c clients, name, cidr string, defined map[string]map[string]any) built {
	t.Helper()
	ctx := t.Context()
	var b built
	vcn, err := c.network.CreateVcn(ctx, core.CreateVcnRequest{
		CompartmentId: new(ocienv.Compartment), CidrBlocks: []string{cidr}, DisplayName: new(name), DnsLabel: new(name),
		FreeformTags: tags, DefinedTags: defined,
	})
	if err != nil {
		t.Fatalf("create vcn: %v", err)
	}
	b.vcn = vcn.Vcn
	if _, err := c.network.UpdateDhcpOptions(ctx, core.UpdateDhcpOptionsRequest{
		DhcpId:         vcn.DefaultDhcpOptionsId,
		DomainNameType: core.UpdateDhcpDetailsDomainNameTypeSubnetDomain,
		Options:        []core.DhcpOption{core.DhcpDnsOption{ServerType: core.DhcpDnsOptionServerTypeVcnlocalplusinternet}},
	}); err != nil {
		t.Fatalf("update dhcp options: %v", err)
	}
	igw, err := c.network.CreateInternetGateway(ctx, core.CreateInternetGatewayRequest{
		CompartmentId: new(ocienv.Compartment), VcnId: vcn.Id, DisplayName: new(name + "-igw"), IsEnabled: new(true), FreeformTags: tags,
	})
	if err != nil {
		t.Fatalf("create internet gateway: %v", err)
	}
	nat, err := c.network.CreateNatGateway(ctx, core.CreateNatGatewayRequest{
		CompartmentId: new(ocienv.Compartment), VcnId: vcn.Id, DisplayName: new(name + "-natgw"), BlockTraffic: new(false), FreeformTags: tags,
	})
	if err != nil || nat.NatIp == nil {
		t.Fatalf("create NAT gateway: %+v, %v", nat, err)
	}
	b.igw, b.nat = *igw.Id, *nat.Id
	route := func(suffix, target string) string {
		rt, err := c.network.CreateRouteTable(ctx, core.CreateRouteTableRequest{
			CompartmentId: new(ocienv.Compartment), VcnId: vcn.Id, DisplayName: new(name + suffix), FreeformTags: tags,
			RouteRules: []core.RouteRule{{NetworkEntityId: new(target), Destination: new("0.0.0.0/0"), DestinationType: core.RouteRuleDestinationTypeCidrBlock}},
		})
		if err != nil {
			t.Fatalf("create route table %s: %v", suffix, err)
		}
		return *rt.Id
	}
	b.publicRT, b.private = route("-public-rt", b.igw), route("-private-rt", b.nat)
	list := func(suffix string, ingress []core.IngressSecurityRule) string {
		sl, err := c.network.CreateSecurityList(ctx, core.CreateSecurityListRequest{
			CompartmentId: new(ocienv.Compartment), VcnId: vcn.Id, DisplayName: new(name + suffix), FreeformTags: tags,
			IngressSecurityRules: ingress,
			EgressSecurityRules:  []core.EgressSecurityRule{{Destination: new("0.0.0.0/0"), Protocol: new("all")}},
		})
		if err != nil {
			t.Fatalf("create security list %s: %v", suffix, err)
		}
		return *sl.Id
	}
	ssh := core.IngressSecurityRule{Source: new("0.0.0.0/0"), Protocol: new("6"), TcpOptions: &core.TcpOptions{DestinationPortRange: &core.PortRange{Min: new(22), Max: new(22)}}}
	internal := core.IngressSecurityRule{Source: new(cidr), Protocol: new("all")}
	b.publicSL, b.privSL = list("-public-sl", []core.IngressSecurityRule{ssh, internal}), list("-private-sl", []core.IngressSecurityRule{internal})

	ads, err := c.ids.ListAvailabilityDomains(ctx, identity.ListAvailabilityDomainsRequest{CompartmentId: new(ocienv.Compartment)})
	if err != nil {
		t.Fatalf("list availability domains: %v", err)
	}
	for i, ad := range ads.Items {
		for _, sn := range []struct {
			kind, cidr, rt, sl string
			private            bool
		}{
			{"pub", fmt.Sprintf("10.0.%d.0/24", i), b.publicRT, b.publicSL, false},
			{"prv", fmt.Sprintf("10.0.%d.0/20", (len(ads.Items)+i)*16), b.private, b.privSL, true},
		} {
			resp, err := c.network.CreateSubnet(ctx, core.CreateSubnetRequest{
				CompartmentId: new(ocienv.Compartment), VcnId: vcn.Id, CidrBlock: new(sn.cidr), AvailabilityDomain: ad.Name,
				DisplayName: new(fmt.Sprintf("%s-%s-subnet-%s", name, sn.kind, *ad.Name)), SecurityListIds: []string{sn.sl},
				RouteTableId: new(sn.rt), ProhibitPublicIpOnVnic: new(sn.private), DnsLabel: new(fmt.Sprintf("%s%d", sn.kind, i)),
				FreeformTags: tags, DefinedTags: defined,
			})
			if err != nil {
				t.Fatalf("create subnet %s: %v", sn.cidr, err)
			}
			b.subnets = append(b.subnets, resp.Subnet)
		}
	}
	return b
}

func TestANetworkIsBuiltAndTornDownInOrder(t *testing.T) {
	c := setup(t, ocienv.Options{
		Identity: []ociidentity.Option{ociidentity.WithTagNamespace(ociidentity.TagNamespace{Name: "billing", Tags: []string{"cost-center"}})},
		Core:     []ocicore.Option{ocicore.WithSettleAfter(1)},
	})
	ctx := t.Context()
	b := buildNetwork(t, c, "net1", "10.0.0.0/16", map[string]map[string]any{"billing": {"cost-center": "d-1"}})
	if b.vcn.LifecycleState != core.VcnLifecycleStateProvisioning || b.vcn.DefaultDhcpOptionsId == nil || *b.vcn.VcnDomainName != "net1.oraclevcn.com" {
		t.Fatalf("vcn = %+v", b.vcn)
	}
	if sn := b.subnets[0]; *sn.SubnetDomainName != "pub0.net1.oraclevcn.com" || *sn.VirtualRouterIp != "10.0.0.1" || *sn.AvailabilityDomain != ocienv.AD(1) {
		t.Errorf("subnet = %+v", sn)
	}
	dhcp, err := c.network.GetDhcpOptions(ctx, core.GetDhcpOptionsRequest{DhcpId: b.vcn.DefaultDhcpOptionsId})
	if err != nil || dhcp.DomainNameType != core.DhcpOptionsDomainNameTypeSubnetDomain || len(dhcp.Options) != 1 {
		t.Errorf("dhcp options = %+v, %v", dhcp.DhcpOptions, err)
	}

	vcns, err := c.network.ListVcns(ctx, core.ListVcnsRequest{CompartmentId: new(ocienv.Compartment), Limit: new(1)})
	if err != nil || len(vcns.Items) != 1 || vcns.Items[0].FreeformTags["project"] != "n-1" || vcns.Items[0].DefinedTags["billing"]["cost-center"] != "d-1" {
		t.Fatalf("list vcns = %+v, %v", vcns.Items, err)
	}
	_, err = c.network.DeleteVcn(ctx, core.DeleteVcnRequest{VcnId: b.vcn.Id})
	serviceError(t, err, http.StatusConflict, "Conflict")

	subnets, err := c.network.ListSubnets(ctx, core.ListSubnetsRequest{CompartmentId: new(ocienv.Compartment), VcnId: b.vcn.Id})
	if err != nil || len(subnets.Items) != 6 {
		t.Fatalf("list subnets = %d, %v", len(subnets.Items), err)
	}
	for _, sn := range subnets.Items {
		if _, err := c.network.DeleteSubnet(ctx, core.DeleteSubnetRequest{SubnetId: sn.Id}); err != nil {
			t.Fatalf("delete subnet: %v", err)
		}
		poll(t, "subnet termination", func() bool {
			got, err := c.network.GetSubnet(ctx, core.GetSubnetRequest{SubnetId: sn.Id})
			if se, ok := common.IsServiceError(err); ok && se.GetHTTPStatusCode() == http.StatusNotFound {
				return true
			}
			if err != nil {
				t.Fatalf("get subnet: %v", err)
			}
			return got.LifecycleState == core.SubnetLifecycleStateTerminated
		})
	}
	sls, err := c.network.ListSecurityLists(ctx, core.ListSecurityListsRequest{CompartmentId: new(ocienv.Compartment), VcnId: b.vcn.Id})
	if err != nil || len(sls.Items) != 3 {
		t.Fatalf("security lists = %d, %v", len(sls.Items), err)
	}
	for _, sl := range sls.Items {
		_, err := c.network.DeleteSecurityList(ctx, core.DeleteSecurityListRequest{SecurityListId: sl.Id})
		switch {
		case *sl.Id == *b.vcn.DefaultSecurityListId:
			serviceError(t, err, http.StatusConflict, "Conflict")
		case err != nil:
			t.Fatalf("delete security list %s: %v", *sl.DisplayName, err)
		}
	}
	_, err = c.network.DeleteInternetGateway(ctx, core.DeleteInternetGatewayRequest{IgId: &b.igw})
	serviceError(t, err, http.StatusConflict, "Conflict")
	rts, err := c.network.ListRouteTables(ctx, core.ListRouteTablesRequest{CompartmentId: new(ocienv.Compartment), VcnId: b.vcn.Id})
	if err != nil || len(rts.Items) != 3 {
		t.Fatalf("route tables = %d, %v", len(rts.Items), err)
	}
	for _, rt := range rts.Items {
		if strings.HasSuffix(*rt.DisplayName, "-rt") {
			if _, err := c.network.DeleteRouteTable(ctx, core.DeleteRouteTableRequest{RtId: rt.Id}); err != nil {
				t.Fatalf("delete route table: %v", err)
			}
		}
	}
	c.e.Core.Settle()
	nats, err := c.network.ListNatGateways(ctx, core.ListNatGatewaysRequest{CompartmentId: new(ocienv.Compartment), VcnId: b.vcn.Id})
	if err != nil || len(nats.Items) != 1 {
		t.Fatalf("NAT gateways = %d, %v", len(nats.Items), err)
	}
	if _, err := c.network.DeleteNatGateway(ctx, core.DeleteNatGatewayRequest{NatGatewayId: nats.Items[0].Id}); err != nil {
		t.Fatalf("delete NAT gateway: %v", err)
	}
	igws, err := c.network.ListInternetGateways(ctx, core.ListInternetGatewaysRequest{CompartmentId: new(ocienv.Compartment), VcnId: b.vcn.Id})
	if err != nil || len(igws.Items) != 1 {
		t.Fatalf("internet gateways = %d, %v", len(igws.Items), err)
	}
	if _, err := c.network.DeleteInternetGateway(ctx, core.DeleteInternetGatewayRequest{IgId: igws.Items[0].Id}); err != nil {
		t.Fatalf("delete internet gateway: %v", err)
	}
	c.e.Core.Settle()
	if _, err := c.network.DeleteVcn(ctx, core.DeleteVcnRequest{VcnId: b.vcn.Id}); err != nil {
		t.Fatalf("delete vcn: %v", err)
	}
	got, err := c.network.GetVcn(ctx, core.GetVcnRequest{VcnId: b.vcn.Id})
	if err != nil || got.LifecycleState != core.VcnLifecycleStateTerminating {
		t.Fatalf("vcn after delete = %+v, %v", got.Vcn, err)
	}
	c.e.Core.Settle()
	_, err = c.network.DeleteVcn(ctx, core.DeleteVcnRequest{VcnId: b.vcn.Id})
	serviceError(t, err, http.StatusNotFound, "NotAuthorizedOrNotFound")
}

func TestADeletedSubnetIsTerminatedUntilSettled(t *testing.T) {
	c := setup(t, ocienv.Options{Core: []ocicore.Option{ocicore.WithTerminatedNetworksVisible(-1)}})
	ctx := t.Context()
	b := buildNetwork(t, c, "net1", "10.0.0.0/16", nil)
	id := b.subnets[0].Id
	if _, err := c.network.DeleteSubnet(ctx, core.DeleteSubnetRequest{SubnetId: id}); err != nil {
		t.Fatalf("delete subnet: %v", err)
	}
	got, err := c.network.GetSubnet(ctx, core.GetSubnetRequest{SubnetId: id})
	if err != nil || got.LifecycleState != core.SubnetLifecycleStateTerminated {
		t.Fatalf("subnet after the delete = %+v, %v", got.Subnet, err)
	}
	list, err := c.network.ListSubnets(ctx, core.ListSubnetsRequest{
		CompartmentId: new(ocienv.Compartment), VcnId: b.vcn.Id, LifecycleState: core.SubnetLifecycleStateTerminated,
	})
	if err != nil || len(list.Items) != 1 || *list.Items[0].Id != *id {
		t.Fatalf("TERMINATED subnets = %+v, %v", list.Items, err)
	}
	_, err = c.network.DeleteSubnet(ctx, core.DeleteSubnetRequest{SubnetId: id})
	serviceError(t, err, http.StatusNotFound, "NotAuthorizedOrNotFound")
	c.e.Core.Settle()
	_, err = c.network.GetSubnet(ctx, core.GetSubnetRequest{SubnetId: id})
	serviceError(t, err, http.StatusNotFound, "NotAuthorizedOrNotFound")
}

func TestADefinedTagNamespaceThatDoesNotExistIsRefused(t *testing.T) {
	c := setup(t, ocienv.Options{})
	_, err := c.network.CreateVcn(t.Context(), core.CreateVcnRequest{
		CompartmentId: new(ocienv.Compartment), CidrBlocks: []string{"10.0.0.0/16"},
		DefinedTags: map[string]map[string]any{"billing": {"cost-center": "d-1"}},
	})
	se := serviceError(t, err, http.StatusBadRequest, "RelatedResourceNotAuthorizedOrNotFound")
	if !strings.Contains(strings.ToLower(se.GetMessage()), "tag namespace") {
		t.Errorf("message = %q, want one naming the tag namespace", se.GetMessage())
	}
	if n := len(c.e.Core.Vcns()); n != 0 {
		t.Errorf("%d VCNs made", n)
	}
}

func launch(t *testing.T, c clients, subnet, hostname string) (core.LaunchInstanceResponse, error) {
	t.Helper()
	ads, err := c.ids.ListAvailabilityDomains(t.Context(), identity.ListAvailabilityDomainsRequest{CompartmentId: new(ocienv.Compartment)})
	if err != nil {
		t.Fatalf("list availability domains: %v", err)
	}
	ad := ""
	for _, a := range ads.Items {
		if strings.HasSuffix(strings.ToUpper(*a.Name), "-AD-1") {
			ad = *a.Name
		}
	}
	return c.compute.LaunchInstance(t.Context(), core.LaunchInstanceRequest{
		CompartmentId: new(ocienv.Compartment), AvailabilityDomain: &ad, Shape: new("VM.Standard.E4.Flex"), DisplayName: &hostname,
		CreateVnicDetails: &core.CreateVnicDetails{SubnetId: &subnet, HostnameLabel: &hostname},
		SourceDetails:     core.InstanceSourceViaImageDetails{ImageId: new(ocienv.ImageID), BootVolumeSizeInGBs: new(int64(100))},
		Metadata:          map[string]string{"user_data": base64.StdEncoding.EncodeToString([]byte("#!/bin/sh\n"))},
		FreeformTags:      tags, ShapeConfig: &core.LaunchInstanceShapeConfigDetails{Ocpus: new(float32(2)), MemoryInGBs: new(float32(16))},
		IsPvEncryptionInTransitEnabled: new(true),
	})
}

func ips(t *testing.T, c clients, instance string) (private, public string, err error) {
	t.Helper()
	atts, err := c.compute.ListVnicAttachments(t.Context(), core.ListVnicAttachmentsRequest{CompartmentId: new(ocienv.Compartment), InstanceId: &instance})
	if err != nil {
		return "", "", err
	}
	for _, a := range atts.Items {
		if a.LifecycleState != core.VnicAttachmentLifecycleStateAttached || a.VnicId == nil {
			continue
		}
		v, err := c.network.GetVnic(t.Context(), core.GetVnicRequest{VnicId: a.VnicId})
		if err != nil {
			return "", "", err
		}
		return *v.PrivateIp, deref(v.PublicIp), nil
	}
	return "", "", nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func state(t *testing.T, c clients, id string) core.InstanceLifecycleStateEnum {
	t.Helper()
	got, err := c.compute.GetInstance(t.Context(), core.GetInstanceRequest{InstanceId: &id})
	if err != nil {
		t.Fatalf("get instance: %v", err)
	}
	return got.LifecycleState
}

func TestAnInstanceRunsStopsStartsAndTerminates(t *testing.T) {
	c := setup(t, ocienv.Options{Core: []ocicore.Option{ocicore.WithSettleAfter(2)}})
	b := buildNetwork(t, c, "net1", "10.0.0.0/16", nil)
	c.e.Core.Settle()
	resp, err := launch(t, c, *b.subnets[0].Id, "node-1")
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if resp.LifecycleState != core.InstanceLifecycleStateProvisioning || resp.Etag == nil || resp.TimeCreated == nil {
		t.Fatalf("launch = %+v", resp.Instance)
	}
	id := *resp.Id
	if priv, _, err := ips(t, c, id); err != nil || priv != "" {
		t.Fatalf("addresses while provisioning = %q, %v", priv, err)
	}
	poll(t, "RUNNING", func() bool { return state(t, c, id) == core.InstanceLifecycleStateRunning })
	priv, pub, err := ips(t, c, id)
	if err != nil || priv != "10.0.0.2" || !strings.HasPrefix(pub, "150.136.") {
		t.Fatalf("addresses = %q %q, %v", priv, pub, err)
	}
	got, err := c.compute.GetInstance(t.Context(), core.GetInstanceRequest{InstanceId: &id})
	if err != nil || *got.ShapeConfig.Ocpus != 2 || *got.Region != ocienv.Region || !*got.LaunchOptions.IsPvEncryptionInTransitEnabled {
		t.Fatalf("instance = %+v, %v", got.Instance, err)
	}
	src, ok := got.SourceDetails.(core.InstanceSourceViaImageDetails)
	if !ok || *src.ImageId != ocienv.ImageID || *src.BootVolumeSizeInGBs != 100 {
		t.Errorf("source = %#v", got.SourceDetails)
	}

	if _, err := c.compute.InstanceAction(t.Context(), core.InstanceActionRequest{InstanceId: &id, Action: core.InstanceActionActionSoftstop}); err != nil {
		t.Fatalf("softstop: %v", err)
	}
	poll(t, "STOPPED", func() bool { return state(t, c, id) == core.InstanceLifecycleStateStopped })
	_, err = c.compute.InstanceAction(t.Context(), core.InstanceActionRequest{InstanceId: &id, Action: core.InstanceActionActionSoftreset})
	serviceError(t, err, http.StatusConflict, "IncorrectState")
	if _, err := c.compute.InstanceAction(t.Context(), core.InstanceActionRequest{InstanceId: &id, Action: core.InstanceActionActionStart}); err != nil {
		t.Fatalf("start: %v", err)
	}
	poll(t, "RUNNING", func() bool { return state(t, c, id) == core.InstanceLifecycleStateRunning })

	if _, err := c.compute.TerminateInstance(t.Context(), core.TerminateInstanceRequest{InstanceId: &id, PreserveBootVolume: new(false)}); err != nil {
		t.Fatalf("terminate: %v", err)
	}
	_, err = c.network.DeleteSubnet(t.Context(), core.DeleteSubnetRequest{SubnetId: b.subnets[0].Id})
	serviceError(t, err, http.StatusConflict, "Conflict")
	poll(t, "TERMINATED", func() bool { return state(t, c, id) == core.InstanceLifecycleStateTerminated })
	if _, err := c.network.DeleteSubnet(t.Context(), core.DeleteSubnetRequest{SubnetId: b.subnets[0].Id}); err != nil {
		t.Errorf("delete the subnet after termination: %v", err)
	}
}

func TestListInstancesPagesAndFilters(t *testing.T) {
	c := setup(t, ocienv.Options{Core: []ocicore.Option{ocicore.WithClock(tick())}})
	b := buildNetwork(t, c, "net1", "10.0.0.0/16", nil)
	for i := range 5 {
		if _, err := launch(t, c, *b.subnets[0].Id, fmt.Sprintf("node-%d", i%2)+strings.Repeat("x", i)); err != nil {
			t.Fatalf("launch: %v", err)
		}
	}
	var names []string
	req := core.ListInstancesRequest{CompartmentId: new(ocienv.Compartment), Limit: new(2), SortBy: core.ListInstancesSortByDisplayname, SortOrder: core.ListInstancesSortOrderAsc}
	for {
		resp, err := c.compute.ListInstances(t.Context(), req)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		for _, inst := range resp.Items {
			names = append(names, *inst.DisplayName)
		}
		if resp.OpcNextPage == nil {
			break
		}
		req.Page = resp.OpcNextPage
	}
	if !slices.IsSorted(names) || len(names) != 5 {
		t.Errorf("names = %v", names)
	}
	resp, err := c.compute.ListInstances(t.Context(), core.ListInstancesRequest{CompartmentId: new(ocienv.Compartment), DisplayName: new("node-1x")})
	if err != nil || len(resp.Items) != 1 || resp.OpcNextPage != nil {
		t.Errorf("node-1x = %+v, %v", resp.Items, err)
	}
	_, err = c.compute.ListInstances(t.Context(), core.ListInstancesRequest{CompartmentId: new("ocid1.compartment.oc1..nope")})
	serviceError(t, err, http.StatusNotFound, "NotAuthorizedOrNotFound")
}

func tick() func() time.Time {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return func() time.Time {
		now = now.Add(time.Second)
		return now
	}
}

func TestARetriedLaunchGetsTheInstanceItsTokenMade(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "core.instances.launch", Nth: 1, Fault: fault.LoseResponse()})
	c := setup(t, ocienv.Options{Core: []ocicore.Option{ocicore.WithFaults(faults)}})
	b := buildNetwork(t, c, "net1", "10.0.0.0/16", nil)
	retry := common.NewRetryPolicy(3, func(r common.OCIOperationResponse) bool { return r.Error != nil },
		func(common.OCIOperationResponse) time.Duration { return time.Millisecond })
	c.compute.SetCustomClientConfiguration(common.CustomClientConfiguration{RetryPolicy: &retry})
	resp, err := launch(t, c, *b.subnets[0].Id, "node-1")
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if got := c.e.Core.Instances(); len(got) != 1 || got[0].ID != *resp.Id {
		t.Errorf("instances = %+v, launched %s", got, *resp.Id)
	}
}

func TestAFailedLaunchEndsTerminated(t *testing.T) {
	faults := fault.New().Add(fault.Rule{Method: "core.instances.launch", Fault: fault.FailOperation(http.StatusInternalServerError)})
	c := setup(t, ocienv.Options{Core: []ocicore.Option{ocicore.WithFaults(faults), ocicore.WithSettleAfter(1)}})
	b := buildNetwork(t, c, "net1", "10.0.0.0/16", nil)
	c.e.Core.Settle()
	resp, err := launch(t, c, *b.subnets[0].Id, "node-1")
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	poll(t, "TERMINATED", func() bool { return state(t, c, *resp.Id) == core.InstanceLifecycleStateTerminated })
}

func TestSecurityListRulesSync(t *testing.T) {
	c := setup(t, ocienv.Options{})
	b := buildNetwork(t, c, "net1", "10.0.0.0/16", nil)
	ctx := t.Context()
	got, err := c.network.GetSecurityList(ctx, core.GetSecurityListRequest{SecurityListId: &b.publicSL})
	if err != nil {
		t.Fatal(err)
	}
	custom := core.IngressSecurityRule{
		Source: new("192.0.2.0/24"), Protocol: new("17"), Description: new("custom"),
		UdpOptions: &core.UdpOptions{DestinationPortRange: &core.PortRange{Min: new(5000), Max: new(5010)}},
	}
	updated, err := c.network.UpdateSecurityList(ctx, core.UpdateSecurityListRequest{
		SecurityListId: &b.publicSL, IfMatch: got.Etag,
		IngressSecurityRules: append(got.IngressSecurityRules, custom), EgressSecurityRules: got.EgressSecurityRules,
	})
	if err != nil || len(updated.IngressSecurityRules) != 3 || *updated.IngressSecurityRules[2].UdpOptions.DestinationPortRange.Max != 5010 {
		t.Fatalf("update = %+v, %v", updated.SecurityList, err)
	}
	_, err = c.network.UpdateSecurityList(ctx, core.UpdateSecurityListRequest{SecurityListId: &b.publicSL, IfMatch: got.Etag, DisplayName: new("x")})
	serviceError(t, err, http.StatusPreconditionFailed, "NoEtagMatch")
	_, err = c.network.UpdateSecurityList(ctx, core.UpdateSecurityListRequest{
		SecurityListId:       &b.publicSL,
		IngressSecurityRules: []core.IngressSecurityRule{{Source: new("10.0.0.0/16"), Protocol: new("tcp")}},
	})
	serviceError(t, err, http.StatusBadRequest, "InvalidParameter")
}

func TestPolicyNeedsOCIPermissions(t *testing.T) {
	p := access.Allow("VCN_*", "SUBNET_*", "INTERNET_GATEWAY_*", "NAT_GATEWAY_*", "ROUTE_TABLE_*", "SECURITY_LIST_*", "DHCP_*")
	c := setup(t, ocienv.Options{Core: []ocicore.Option{ocicore.WithPolicy(p)}})
	b := buildNetwork(t, c, "net1", "10.0.0.0/16", nil)
	_, err := launch(t, c, *b.subnets[0].Id, "node-1")
	serviceError(t, err, http.StatusNotFound, "NotAuthorizedOrNotFound")
	d := p.Denials()
	if len(d) != 1 || d[0].Method != "core.instances.launch" || !slices.Equal(d[0].Missing, []string{"INSTANCE_CREATE", "IMAGE_READ", "VNIC_CREATE", "VNIC_ATTACH"}) {
		t.Errorf("denials = %+v", d)
	}
}

func TestClientsFollowSetRegion(t *testing.T) {
	c := setup(t, ocienv.Options{})
	c.network.SetRegion("eu-frankfurt-1")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err := c.network.ListVcns(ctx, core.ListVcnsRequest{CompartmentId: new(ocienv.Compartment)})
	if err == nil || !strings.Contains(err.Error(), "iaas.eu-frankfurt-1.oraclecloud.com") {
		t.Errorf("another region = %v", err)
	}
}
