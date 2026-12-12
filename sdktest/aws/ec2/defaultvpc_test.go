package ec2_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsec2 "github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/aws/ec2"
	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/sdktest/internal/sdkerr"
)

func defaultVPC(t *testing.T, c *awsec2.Client) (types.Vpc, bool) {
	t.Helper()
	out, err := c.DescribeVpcs(t.Context(), &awsec2.DescribeVpcsInput{Filters: []types.Filter{filter("is-default", "true")}})
	if err != nil {
		t.Fatalf("describe the default vpc: %v", err)
	}
	if len(out.Vpcs) == 0 {
		return types.Vpc{}, false
	}
	return out.Vpcs[0], true
}

func describeSubnets(t *testing.T, c *awsec2.Client, filters ...types.Filter) []types.Subnet {
	t.Helper()
	out, err := c.DescribeSubnets(t.Context(), &awsec2.DescribeSubnetsInput{Filters: filters})
	if err != nil {
		t.Fatalf("describe subnets: %v", err)
	}
	return out.Subnets
}

func TestDefaultVPC(t *testing.T) {
	s := ec2.New(ec2.WithDefaultVPC(region))
	if vpcs := s.VPCs(); len(vpcs) != 1 || !vpcs[0].IsDefault || vpcs[0].Region != region {
		t.Fatalf("VPCs() before any call = %+v, want the default VPC", vpcs)
	}
	c := newClient(t, s)
	ctx := t.Context()

	v, ok := defaultVPC(t, c)
	if !ok || !aws.ToBool(v.IsDefault) || aws.ToString(v.CidrBlock) != "172.31.0.0/16" || v.State != types.VpcStateAvailable {
		t.Fatalf("default vpc = %+v, %v", v, ok)
	}
	vpc := aws.ToString(v.VpcId)
	if out, err := c.DescribeVpcs(ctx, &awsec2.DescribeVpcsInput{Filters: []types.Filter{filter("is-default", "false")}}); err != nil || len(out.Vpcs) != 0 {
		t.Errorf("nondefault vpcs = %+v, %v", out, err)
	}
	for _, value := range []string{"true", "false"} {
		out, err := c.DescribeVpcs(ctx, &awsec2.DescribeVpcsInput{Filters: []types.Filter{filter("isDefault", value)}})
		if want := map[string]int{"true": 1, "false": 0}[value]; err != nil || len(out.Vpcs) != want {
			t.Errorf("vpcs with isDefault=%s = %+v, %v; want %d", value, out, err, want)
		}
	}
	hostnames, err := c.DescribeVpcAttribute(ctx, &awsec2.DescribeVpcAttributeInput{VpcId: aws.String(vpc), Attribute: types.VpcAttributeNameEnableDnsHostnames})
	if err != nil || !aws.ToBool(hostnames.EnableDnsHostnames.Value) {
		t.Errorf("dns hostnames = %+v, %v; want on", hostnames, err)
	}

	subnets := describeSubnets(t, c, filter("default-for-az", "true"))
	slices.SortFunc(subnets, func(a, b types.Subnet) int {
		return strings.Compare(aws.ToString(a.AvailabilityZone), aws.ToString(b.AvailabilityZone))
	})
	want := map[string]string{region + "a": "172.31.0.0/20", region + "b": "172.31.16.0/20", region + "c": "172.31.32.0/20"}
	if len(subnets) != len(want) {
		t.Fatalf("default subnets = %+v", subnets)
	}
	for _, sub := range subnets {
		if want[aws.ToString(sub.AvailabilityZone)] != aws.ToString(sub.CidrBlock) || aws.ToString(sub.VpcId) != vpc ||
			!aws.ToBool(sub.DefaultForAz) || !aws.ToBool(sub.MapPublicIpOnLaunch) || aws.ToInt32(sub.AvailableIpAddressCount) != 4091 {
			t.Errorf("default subnet = %+v", sub)
		}
	}
	if got := describeSubnets(t, c, filter("defaultForAz", "true"), filter("map-public-ip-on-launch", "true")); len(got) != 3 {
		t.Errorf("default subnets by the defaultForAz alias = %d, want 3", len(got))
	}

	gateways, err := c.DescribeInternetGateways(ctx, &awsec2.DescribeInternetGatewaysInput{Filters: []types.Filter{filter("attachment.vpc-id", vpc)}})
	if err != nil || len(gateways.InternetGateways) != 1 {
		t.Fatalf("default vpc's internet gateways = %+v, %v", gateways, err)
	}
	igw := aws.ToString(gateways.InternetGateways[0].InternetGatewayId)
	tables := describeRouteTables(t, c, filter("vpc-id", vpc), filter("association.main", "true"))
	if len(tables) != 1 {
		t.Fatalf("main route tables = %+v", tables)
	}
	if i := slices.IndexFunc(tables[0].Routes, func(r types.Route) bool {
		return aws.ToString(r.DestinationCidrBlock) == "0.0.0.0/0" && aws.ToString(r.GatewayId) == igw && r.State == types.RouteStateActive
	}); i < 0 {
		t.Errorf("main route table routes = %+v, want 0.0.0.0/0 to %s", tables[0].Routes, igw)
	}
	if groups := describeGroups(t, c, &awsec2.DescribeSecurityGroupsInput{Filters: []types.Filter{filter("vpc-id", vpc)}}); len(groups) != 1 || aws.ToString(groups[0].GroupName) != "default" {
		t.Errorf("default vpc's groups = %+v", groups)
	}
	options, err := c.DescribeDhcpOptions(ctx, &awsec2.DescribeDhcpOptionsInput{DhcpOptionsIds: []string{aws.ToString(v.DhcpOptionsId)}})
	if err != nil || len(options.DhcpOptions) != 1 {
		t.Errorf("default vpc's dhcp options = %+v, %v", options, err)
	}

	other := createVPC(t, c, "10.0.0.0/16")
	if out, err := c.DescribeVpcs(ctx, &awsec2.DescribeVpcsInput{Filters: []types.Filter{filter("is-default", "false")}}); err != nil ||
		len(out.Vpcs) != 1 || aws.ToString(out.Vpcs[0].VpcId) != other || aws.ToBool(out.Vpcs[0].IsDefault) {
		t.Errorf("nondefault vpcs = %+v, %v", out, err)
	}
	sub := createSubnet(t, c, other, "10.0.0.0/24", "")
	if got := describeSubnets(t, c, filter("subnet-id", sub)); len(got) != 1 || aws.ToBool(got[0].DefaultForAz) || aws.ToBool(got[0].MapPublicIpOnLaunch) {
		t.Errorf("a created subnet = %+v, want neither default nor mapping public addresses", got)
	}
}

func TestDefaultVPCInEveryRegion(t *testing.T) {
	s := ec2.New(ec2.WithDefaultVPC(), ec2.WithAvailabilityZones("eu-west-1", "eu-west-1a", "eu-west-1b"))
	if vpcs := s.VPCs(); len(vpcs) != 0 {
		t.Fatalf("VPCs() before any call = %+v, want none until a region is used", vpcs)
	}
	c := clientAt(serve(t, s), "eu-west-1", withRetries(1))
	if _, ok := defaultVPC(t, c); !ok {
		t.Fatal("eu-west-1 has no default vpc")
	}
	if got := describeSubnets(t, c); len(got) != 2 {
		t.Errorf("eu-west-1 has %d default subnets, want one in each of its two zones", len(got))
	}
	if vpcs := s.VPCs(); len(vpcs) != 1 || vpcs[0].Region != "eu-west-1" {
		t.Errorf("VPCs() = %+v", vpcs)
	}
}

func TestNoDefaultVPCWithoutTheOption(t *testing.T) {
	c := newClient(t, ec2.New())
	if v, ok := defaultVPC(t, c); ok {
		t.Fatalf("default vpc = %+v, want none", v)
	}
	_, err := c.CreateDefaultVpc(t.Context(), &awsec2.CreateDefaultVpcInput{})
	if err != nil {
		t.Fatalf("create default vpc: %v", err)
	}
	if _, ok := defaultVPC(t, c); !ok {
		t.Fatal("no default vpc after CreateDefaultVpc")
	}
}

func TestRunInstancesInTheDefaultVPC(t *testing.T) {
	s := ec2.New(ec2.WithDefaultVPC(region))
	c := newClient(t, s)
	v, _ := defaultVPC(t, c)
	vpc := aws.ToString(v.VpcId)
	image := putImage(t, s, ec2.Image{})
	subnetIn := map[string]string{}
	for _, sub := range describeSubnets(t, c) {
		subnetIn[aws.ToString(sub.AvailabilityZone)] = aws.ToString(sub.SubnetId)
	}
	group := describeGroups(t, c, &awsec2.DescribeSecurityGroupsInput{Filters: []types.Filter{filter("vpc-id", vpc)}})[0]

	in := runInput(image)
	in.SubnetId = nil
	inst := run(t, c, in)[0]
	if aws.ToString(inst.SubnetId) != subnetIn[region+"a"] || aws.ToString(inst.VpcId) != vpc ||
		aws.ToString(inst.Placement.AvailabilityZone) != region+"a" || !strings.HasPrefix(aws.ToString(inst.PrivateIpAddress), "172.31.") {
		t.Errorf("instance with no subnet = subnet %s vpc %s zone %s ip %s", aws.ToString(inst.SubnetId), aws.ToString(inst.VpcId),
			aws.ToString(inst.Placement.AvailabilityZone), aws.ToString(inst.PrivateIpAddress))
	}
	if aws.ToString(inst.PublicIpAddress) == "" {
		t.Error("an instance in a default subnet has no public IP address")
	}
	if len(inst.SecurityGroups) != 1 || aws.ToString(inst.SecurityGroups[0].GroupId) != aws.ToString(group.GroupId) {
		t.Errorf("security groups = %+v, want the default vpc's default group", inst.SecurityGroups)
	}

	in = runInput(image)
	in.SubnetId, in.Placement, in.SecurityGroups = nil, &types.Placement{AvailabilityZone: aws.String(region + "b")}, []string{"default"}
	inst = run(t, c, in)[0]
	if aws.ToString(inst.SubnetId) != subnetIn[region+"b"] || len(inst.SecurityGroups) != 1 || aws.ToString(inst.SecurityGroups[0].GroupId) != aws.ToString(group.GroupId) {
		t.Errorf("instance in zone b by group name = subnet %s groups %+v", aws.ToString(inst.SubnetId), inst.SecurityGroups)
	}

	in = runInput(image)
	in.SubnetId = nil
	in.NetworkInterfaces = []types.InstanceNetworkInterfaceSpecification{{DeviceIndex: aws.Int32(0), AssociatePublicIpAddress: aws.Bool(false)}}
	inst = run(t, c, in)[0]
	if aws.ToString(inst.SubnetId) != subnetIn[region+"a"] || aws.ToString(inst.PublicIpAddress) != "" {
		t.Errorf("instance declining a public address = subnet %s public ip %q", aws.ToString(inst.SubnetId), aws.ToString(inst.PublicIpAddress))
	}

	for _, tc := range []struct {
		name   string
		change func(*awsec2.RunInstancesInput)
		code   string
	}{
		{"a group name with a subnet", func(in *awsec2.RunInstancesInput) { in.SecurityGroups = []string{"default"} }, "InvalidParameterCombination"},
		{"an unknown group name", func(in *awsec2.RunInstancesInput) { in.SubnetId, in.SecurityGroups = nil, []string{"missing"} }, "InvalidGroup.NotFound"},
		{"a zone without a default subnet", func(in *awsec2.RunInstancesInput) {
			in.SubnetId, in.Placement = nil, &types.Placement{AvailabilityZone: aws.String(region + "z")}
		}, "MissingInput"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := runInput(image)
			in.SubnetId = aws.String(subnetIn[region+"c"])
			tc.change(in)
			_, err := c.RunInstances(t.Context(), in)
			wantCode(t, "run", err, tc.code)
		})
	}
}

func TestDeleteTheDefaultVPC(t *testing.T) {
	s := ec2.New(ec2.WithDefaultVPC(region))
	c := newClient(t, s)
	ctx := t.Context()
	v, _ := defaultVPC(t, c)
	vpc := aws.ToString(v.VpcId)

	wantCode(t, "delete the default vpc with its subnets", deleteVPC(t, c, vpc), "DependencyViolation")
	for _, sub := range describeSubnets(t, c) {
		if err := deleteSubnet(t, c, aws.ToString(sub.SubnetId)); err != nil {
			t.Fatal(err)
		}
	}
	in := runInput(putImage(t, s, ec2.Image{}))
	in.SubnetId = nil
	_, err := c.RunInstances(ctx, in)
	wantCode(t, "run with no default subnets left", err, "MissingInput")

	igw := s.InternetGateways()[0].InternetGatewayID
	if _, err := c.DetachInternetGateway(ctx, &awsec2.DetachInternetGatewayInput{InternetGatewayId: aws.String(igw), VpcId: aws.String(vpc)}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeleteInternetGateway(ctx, &awsec2.DeleteInternetGatewayInput{InternetGatewayId: aws.String(igw)}); err != nil {
		t.Fatal(err)
	}
	if err := deleteVPC(t, c, vpc); err != nil {
		t.Fatalf("delete the default vpc: %v", err)
	}
	if v, ok := defaultVPC(t, c); ok {
		t.Fatalf("default vpc after deleting it = %+v", v)
	}
	_, err = c.RunInstances(ctx, in)
	wantCode(t, "run with no default vpc", err, "VPCIdNotSpecified")
	_, err = c.CreateSecurityGroup(ctx, &awsec2.CreateSecurityGroupInput{GroupName: aws.String("web"), Description: aws.String("web")})
	wantCode(t, "create a group with no default vpc", err, "VPCIdNotSpecified")

	created, err := c.CreateDefaultVpc(ctx, &awsec2.CreateDefaultVpcInput{})
	if err != nil || !aws.ToBool(created.Vpc.IsDefault) || aws.ToString(created.Vpc.CidrBlock) != "172.31.0.0/16" {
		t.Fatalf("create default vpc = %+v, %v", created, err)
	}
	if got := describeSubnets(t, c, filter("default-for-az", "true")); len(got) != 3 {
		t.Errorf("the new default vpc has %d default subnets, want 3", len(got))
	}
	_, err = c.CreateDefaultVpc(ctx, &awsec2.CreateDefaultVpcInput{})
	wantCode(t, "create a second default vpc", err, "DefaultVpcAlreadyExists")
	if _, err := c.RunInstances(ctx, in); err != nil {
		t.Errorf("run in the new default vpc: %v", err)
	}
}

func TestSecurityGroupsByNameInTheDefaultVPC(t *testing.T) {
	s := ec2.New(ec2.WithDefaultVPC(region))
	c := newClient(t, s)
	ctx := t.Context()
	v, _ := defaultVPC(t, c)
	other := createVPC(t, c, "10.0.0.0/16")
	createGroup(t, c, other, "web")

	created, err := c.CreateSecurityGroup(ctx, &awsec2.CreateSecurityGroupInput{GroupName: aws.String("web"), Description: aws.String("web")})
	if err != nil {
		t.Fatalf("create a group with no vpc: %v", err)
	}
	id := aws.ToString(created.GroupId)
	if g := describeGroup(t, c, id); aws.ToString(g.VpcId) != aws.ToString(v.VpcId) {
		t.Fatalf("group with no vpc is in %s, want the default vpc", aws.ToString(g.VpcId))
	}
	named := describeGroups(t, c, &awsec2.DescribeSecurityGroupsInput{GroupNames: []string{"web"}})
	if len(named) != 1 || aws.ToString(named[0].GroupId) != id {
		t.Errorf("groups named web = %+v, want only the default vpc's", named)
	}
	if _, err := c.AuthorizeSecurityGroupIngress(ctx, &awsec2.AuthorizeSecurityGroupIngressInput{
		GroupName: aws.String("web"), IpPermissions: []types.IpPermission{tcp(443, "0.0.0.0/0", "")},
	}); err != nil {
		t.Fatalf("authorize by group name: %v", err)
	}
	if g := describeGroup(t, c, id); len(g.IpPermissions) != 1 {
		t.Errorf("ingress after authorizing by name = %+v", g.IpPermissions)
	}
	if _, err := c.RevokeSecurityGroupIngress(ctx, &awsec2.RevokeSecurityGroupIngressInput{
		GroupName: aws.String("web"), IpPermissions: []types.IpPermission{tcp(443, "0.0.0.0/0", "")},
	}); err != nil {
		t.Fatalf("revoke by group name: %v", err)
	}
	_, err = c.DeleteSecurityGroup(ctx, &awsec2.DeleteSecurityGroupInput{GroupName: aws.String("missing")})
	wantCode(t, "delete an unknown group by name", err, "InvalidGroup.NotFound")
	_, err = c.DeleteSecurityGroup(ctx, &awsec2.DeleteSecurityGroupInput{GroupName: aws.String("web"), GroupId: aws.String(id)})
	wantCode(t, "delete by both name and ID", err, "InvalidParameterCombination")
	if _, err := c.DeleteSecurityGroup(ctx, &awsec2.DeleteSecurityGroupInput{GroupName: aws.String("web")}); err != nil {
		t.Fatalf("delete by group name: %v", err)
	}
	if got := len(s.SecurityGroups()); got != 3 {
		t.Errorf("%d groups, want both defaults and the other vpc's web group", got)
	}
}

func TestModifySubnetAttribute(t *testing.T) {
	s := ec2.New()
	c := newClient(t, s)
	ctx := t.Context()
	vpc := createVPC(t, c, "10.0.0.0/16")
	createAttachedGateway(t, c, vpc)
	sub := createSubnet(t, c, vpc, "10.0.0.0/24", "")
	image := putImage(t, s, ec2.Image{})

	in := runInput(image)
	in.SubnetId = aws.String(sub)
	if inst := run(t, c, in)[0]; aws.ToString(inst.PublicIpAddress) != "" {
		t.Errorf("instance in a subnet that maps no public addresses has %s", aws.ToString(inst.PublicIpAddress))
	}
	if got := describeSubnets(t, c, filter("map-public-ip-on-launch", "false")); len(got) != 1 {
		t.Errorf("subnets not mapping public addresses = %d, want 1", len(got))
	}
	if _, err := c.ModifySubnetAttribute(ctx, &awsec2.ModifySubnetAttributeInput{
		SubnetId: aws.String(sub), MapPublicIpOnLaunch: &types.AttributeBooleanValue{Value: aws.Bool(true)},
	}); err != nil {
		t.Fatalf("modify subnet attribute: %v", err)
	}
	got := describeSubnets(t, c, filter("map-public-ip-on-launch", "true"))
	if len(got) != 1 || !aws.ToBool(got[0].MapPublicIpOnLaunch) || aws.ToBool(got[0].AssignIpv6AddressOnCreation) {
		t.Fatalf("subnets mapping public addresses = %+v", got)
	}
	if s.Subnets()[0].MapPublicIPOnLaunch != true {
		t.Errorf("Subnets() = %+v", s.Subnets())
	}

	inst := run(t, c, &awsec2.RunInstancesInput{
		ImageId: aws.String(image), MinCount: aws.Int32(1), MaxCount: aws.Int32(1), SubnetId: aws.String(sub),
	})[0]
	if aws.ToString(inst.PublicIpAddress) == "" {
		t.Error("instance in a subnet that maps public addresses has none")
	}
	declined := runInput(image)
	declined.SubnetId = nil
	declined.NetworkInterfaces = []types.InstanceNetworkInterfaceSpecification{{DeviceIndex: aws.Int32(0), SubnetId: aws.String(sub), AssociatePublicIpAddress: aws.Bool(false)}}
	if inst := run(t, c, declined)[0]; aws.ToString(inst.PublicIpAddress) != "" {
		t.Errorf("instance declining a public address has %s", aws.ToString(inst.PublicIpAddress))
	}
	existing := createInterfaceIn(t, c, sub)
	attached := runInput(image)
	attached.SubnetId = nil
	attached.NetworkInterfaces = []types.InstanceNetworkInterfaceSpecification{{DeviceIndex: aws.Int32(0), NetworkInterfaceId: aws.String(existing)}}
	if inst := run(t, c, attached)[0]; aws.ToString(inst.PublicIpAddress) != "" {
		t.Errorf("instance on an existing interface has %s, want no public address", aws.ToString(inst.PublicIpAddress))
	}

	for _, tc := range []struct {
		name string
		in   *awsec2.ModifySubnetAttributeInput
		code string
	}{
		{"no attribute", &awsec2.ModifySubnetAttributeInput{SubnetId: aws.String(sub)}, "MissingParameter"},
		{"two attributes", &awsec2.ModifySubnetAttributeInput{
			SubnetId: aws.String(sub), MapPublicIpOnLaunch: &types.AttributeBooleanValue{Value: aws.Bool(false)},
			AssignIpv6AddressOnCreation: &types.AttributeBooleanValue{Value: aws.Bool(false)},
		}, "InvalidParameterCombination"},
		{"an unknown subnet", &awsec2.ModifySubnetAttributeInput{
			SubnetId: aws.String("subnet-00000000000000dead"), MapPublicIpOnLaunch: &types.AttributeBooleanValue{Value: aws.Bool(false)},
		}, "InvalidSubnetID.NotFound"},
		{"IPv6 addresses in a subnet without IPv6", &awsec2.ModifySubnetAttributeInput{
			SubnetId: aws.String(sub), AssignIpv6AddressOnCreation: &types.AttributeBooleanValue{Value: aws.Bool(true)},
		}, "InvalidParameterValue"},
		{"an attribute it does not model", &awsec2.ModifySubnetAttributeInput{
			SubnetId: aws.String(sub), EnableDns64: &types.AttributeBooleanValue{Value: aws.Bool(true)},
		}, "UnknownParameter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.ModifySubnetAttribute(t.Context(), tc.in)
			wantCode(t, "modify", err, tc.code)
		})
	}
	if _, err := c.ModifySubnetAttribute(ctx, &awsec2.ModifySubnetAttributeInput{
		SubnetId: aws.String(sub), AssignIpv6AddressOnCreation: &types.AttributeBooleanValue{Value: aws.Bool(false)},
	}); err != nil {
		t.Errorf("turn off IPv6 addresses: %v", err)
	}
	if !s.Subnets()[0].MapPublicIPOnLaunch {
		t.Error("a failed or other modify changed MapPublicIpOnLaunch")
	}
}

func createInterfaceIn(t *testing.T, c *awsec2.Client, subnet string) string {
	t.Helper()
	out, err := c.CreateNetworkInterface(t.Context(), &awsec2.CreateNetworkInterfaceInput{SubnetId: aws.String(subnet)})
	if err != nil {
		t.Fatalf("create network interface: %v", err)
	}
	return aws.ToString(out.NetworkInterface.NetworkInterfaceId)
}

func TestModifySubnetAttributeFaultsAndPolicy(t *testing.T) {
	modify := func(c *awsec2.Client, sub string) error {
		_, err := c.ModifySubnetAttribute(t.Context(), &awsec2.ModifySubnetAttributeInput{
			SubnetId: aws.String(sub), MapPublicIpOnLaunch: &types.AttributeBooleanValue{Value: aws.Bool(true)},
		})
		return err
	}
	policy := access.Allow("ec2:CreateVpc", "ec2:CreateSubnet")
	c := newClient(t, ec2.New(ec2.WithPolicy(policy)))
	sub := createSubnet(t, c, createVPC(t, c, "10.0.0.0/16"), "10.0.0.0/24", "")
	if err := modify(c, sub); sdkerr.AWSCode(err) != "UnauthorizedOperation" || !strings.Contains(err.Error(), "ec2:ModifySubnetAttribute") {
		t.Fatalf("modify without the permission = %v", err)
	}

	faults := fault.New()
	s := ec2.New(ec2.WithFaults(faults))
	c = newClient(t, s)
	sub = createSubnet(t, c, createVPC(t, c, "10.0.0.0/16"), "10.0.0.0/24", "")
	faults.Add(fault.Rule{Method: "ec2.ModifySubnetAttribute", Resource: region + "/" + sub, Fault: fault.Reject(http.StatusServiceUnavailable, "")})
	if err := modify(c, sub); sdkerr.AWSStatus(err) != http.StatusServiceUnavailable {
		t.Fatalf("modify the fault rejects = %v", err)
	}
	if s.Subnets()[0].MapPublicIPOnLaunch {
		t.Error("a rejected modify changed the subnet")
	}
}

func TestImageWithoutARootDevice(t *testing.T) {
	s := ec2.New()
	c := newClient(t, s)
	bare := putImage(t, s, ec2.Image{Name: "bare", NoRootDeviceName: true})
	plain := putImage(t, s, ec2.Image{Name: "plain"})

	out, err := c.DescribeImages(t.Context(), &awsec2.DescribeImagesInput{ImageIds: []string{bare, plain}})
	if err != nil || len(out.Images) != 2 {
		t.Fatalf("describe images = %+v, %v", out, err)
	}
	for _, img := range out.Images {
		switch aws.ToString(img.ImageId) {
		case bare:
			if img.RootDeviceName != nil || len(img.BlockDeviceMappings) != 0 {
				t.Errorf("image without a root device = root %v mappings %+v", aws.ToString(img.RootDeviceName), img.BlockDeviceMappings)
			}
		case plain:
			if aws.ToString(img.RootDeviceName) != "/dev/xvda" {
				t.Errorf("image put without a root device name = %v, want /dev/xvda", aws.ToString(img.RootDeviceName))
			}
		}
	}
	inst := run(t, c, runInput(bare))[0]
	if inst.RootDeviceName != nil || len(inst.BlockDeviceMappings) != 0 {
		t.Errorf("instance of an image without a root device = root %v mappings %+v", aws.ToString(inst.RootDeviceName), inst.BlockDeviceMappings)
	}
	if _, err := s.PutImage(region, ec2.Image{NoRootDeviceName: true, RootDeviceName: "/dev/sda1"}); err == nil {
		t.Error("PutImage took a root device name and NoRootDeviceName")
	}
}
