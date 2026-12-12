package ec2_test

import (
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsec2 "github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/parallelworks/squall/aws/ec2"
)

const (
	fourCards = "e4.metal"
	twoCards  = "e2.metal"
	plainTwo  = "n2.large"
)

// putNetworkTypes seeds a type with four EFA network cards of two
// interfaces each, one with two EFA cards that takes a single EFA
// interface, and one with two cards of one interface each and no EFA.
func putNetworkTypes(t *testing.T, s *ec2.Server) {
	t.Helper()
	for _, it := range []ec2.InstanceType{
		{
			InstanceType: fourCards, VCPUs: 8, MemoryMiB: 32768, NetworkPerformance: "400 Gigabit", EFASupported: true,
			NetworkCards: slices.Repeat([]ec2.NetworkCard{{MaximumNetworkInterfaces: 2, NetworkPerformance: "100 Gigabit"}}, 4),
		},
		{
			InstanceType: twoCards, VCPUs: 8, MemoryMiB: 32768, EFASupported: true, MaximumEFAInterfaces: 1,
			NetworkCards: slices.Repeat([]ec2.NetworkCard{{MaximumNetworkInterfaces: 2}}, 2),
		},
		{
			InstanceType: plainTwo, VCPUs: 2, MemoryMiB: 8192, NetworkPerformance: "Up to 10 Gigabit",
			NetworkCards: slices.Repeat([]ec2.NetworkCard{{MaximumNetworkInterfaces: 1}}, 2),
		},
	} {
		if err := s.PutInstanceType(it); err != nil {
			t.Fatal(err)
		}
	}
}

func nic(card, device int32, subnet, interfaceType string) types.InstanceNetworkInterfaceSpecification {
	spec := types.InstanceNetworkInterfaceSpecification{
		NetworkCardIndex: aws.Int32(card), DeviceIndex: aws.Int32(device), SubnetId: aws.String(subnet),
	}
	if interfaceType != "" {
		spec.InterfaceType = aws.String(interfaceType)
	}
	return spec
}

func launchWith(image string, instanceType string, nics ...types.InstanceNetworkInterfaceSpecification) *awsec2.RunInstancesInput {
	return &awsec2.RunInstancesInput{
		ImageId: aws.String(image), InstanceType: types.InstanceType(instanceType), MinCount: aws.Int32(1), MaxCount: aws.Int32(1),
		NetworkInterfaces: nics,
	}
}

func TestInstanceTypeNetworkInfo(t *testing.T) {
	s := ec2.New()
	putNetworkTypes(t, s)
	c := newClient(t, s)

	out, err := c.DescribeInstanceTypes(t.Context(), &awsec2.DescribeInstanceTypesInput{
		InstanceTypes: []types.InstanceType{fourCards, plainTwo, types.InstanceTypeT3Micro},
	})
	if err != nil || len(out.InstanceTypes) != 3 {
		t.Fatalf("describe instance types = %+v, %v", out, err)
	}
	info := map[types.InstanceType]*types.NetworkInfo{}
	for _, it := range out.InstanceTypes {
		info[it.InstanceType] = it.NetworkInfo
	}

	efa := info[fourCards]
	if efa == nil || !aws.ToBool(efa.EfaSupported) || efa.EfaInfo == nil || aws.ToInt32(efa.EfaInfo.MaximumEfaInterfaces) != 4 ||
		aws.ToInt32(efa.MaximumNetworkCards) != 4 || aws.ToInt32(efa.MaximumNetworkInterfaces) != 8 ||
		aws.ToInt32(efa.DefaultNetworkCardIndex) != 0 || aws.ToString(efa.NetworkPerformance) != "400 Gigabit" || len(efa.NetworkCards) != 4 {
		t.Fatalf("%s network info = %+v", fourCards, efa)
	}
	for i, card := range efa.NetworkCards {
		if aws.ToInt32(card.NetworkCardIndex) != int32(i) || aws.ToInt32(card.MaximumNetworkInterfaces) != 2 || aws.ToString(card.NetworkPerformance) != "100 Gigabit" {
			t.Errorf("%s network card %d = %+v", fourCards, i, card)
		}
	}
	plain := info[plainTwo]
	if plain == nil || aws.ToBool(plain.EfaSupported) || plain.EfaInfo != nil || aws.ToInt32(plain.MaximumNetworkCards) != 2 ||
		aws.ToInt32(plain.MaximumNetworkInterfaces) != 2 || aws.ToString(plain.NetworkCards[1].NetworkPerformance) != "Up to 10 Gigabit" {
		t.Errorf("%s network info = %+v", plainTwo, plain)
	}
	builtin := info[types.InstanceTypeT3Micro]
	if builtin == nil || aws.ToBool(builtin.EfaSupported) || aws.ToInt32(builtin.MaximumNetworkCards) != 1 ||
		aws.ToInt32(builtin.MaximumNetworkInterfaces) != 2 || aws.ToString(builtin.NetworkPerformance) != "Up to 5 Gigabit" {
		t.Errorf("t3.micro network info = %+v", builtin)
	}

	for _, tc := range []struct {
		filters []types.Filter
		want    []types.InstanceType
	}{
		{[]types.Filter{filter("network-info.efa-supported", "true")}, []types.InstanceType{twoCards, fourCards}},
		{[]types.Filter{filter("network-info.maximum-network-cards", "2")}, []types.InstanceType{twoCards, plainTwo}},
		{[]types.Filter{filter("network-info.efa-info.maximum-efa-interfaces", "1")}, []types.InstanceType{twoCards}},
	} {
		got, err := c.DescribeInstanceTypes(t.Context(), &awsec2.DescribeInstanceTypesInput{Filters: tc.filters})
		var names []types.InstanceType
		for _, it := range got.InstanceTypes {
			names = append(names, it.InstanceType)
		}
		if err != nil || !slices.Equal(names, tc.want) {
			t.Errorf("types matching %v = %v, %v; want %v", tc.filters, names, err, tc.want)
		}
	}

	for name, it := range map[string]ec2.InstanceType{
		"EFA interfaces without EFA":     {InstanceType: "x1.bad", VCPUs: 2, MaximumEFAInterfaces: 1},
		"a card that takes none":         {InstanceType: "x2.bad", VCPUs: 2, NetworkCards: []ec2.NetworkCard{{}}},
		"a negative EFA interface count": {InstanceType: "x3.bad", VCPUs: 2, EFASupported: true, MaximumEFAInterfaces: -1},
	} {
		if err := s.PutInstanceType(it); err == nil {
			t.Errorf("PutInstanceType with %s succeeded", name)
		}
	}
}

func TestEFALaunchAcrossNetworkCards(t *testing.T) {
	s := ec2.New()
	putNetworkTypes(t, s)
	c := newClient(t, s)
	vpc := createVPC(t, c, "10.0.0.0/16")
	sub := createSubnet(t, c, vpc, "10.0.0.0/24", region+"b")
	image := putImage(t, s, ec2.Image{})

	in := launchWith(image, fourCards,
		nic(0, 0, sub, "efa"), nic(1, 0, sub, "efa-only"), nic(2, 0, sub, "efa-only"), nic(3, 0, sub, "efa-only"), nic(0, 1, sub, ""))
	inst := run(t, c, in)[0]
	id := aws.ToString(inst.InstanceId)
	described := describeInstance(t, c, id)
	if len(described.NetworkInterfaces) != 5 || aws.ToString(described.PrivateIpAddress) == "" || aws.ToString(described.Placement.AvailabilityZone) != region+"b" {
		t.Fatalf("instance = %d interfaces, ip %q, zone %s", len(described.NetworkInterfaces), aws.ToString(described.PrivateIpAddress), aws.ToString(described.Placement.AvailabilityZone))
	}
	type place struct{ card, device int32 }
	kinds := map[place]string{}
	var secondary string
	for _, ni := range described.NetworkInterfaces {
		p := place{aws.ToInt32(ni.Attachment.NetworkCardIndex), aws.ToInt32(ni.Attachment.DeviceIndex)}
		kinds[p] = aws.ToString(ni.InterfaceType)
		efaOnly := aws.ToString(ni.InterfaceType) == "efa-only"
		if efaOnly != (aws.ToString(ni.PrivateIpAddress) == "") || aws.ToString(ni.SubnetId) != sub || aws.ToString(ni.VpcId) != vpc ||
			ni.Attachment.Status != types.AttachmentStatusAttached || !aws.ToBool(ni.Attachment.DeleteOnTermination) {
			t.Errorf("interface at %+v = %+v", p, ni)
		}
		if p == (place{2, 0}) {
			secondary = aws.ToString(ni.NetworkInterfaceId)
		}
	}
	want := map[place]string{{0, 0}: "efa", {1, 0}: "efa-only", {2, 0}: "efa-only", {3, 0}: "efa-only", {0, 1}: "interface"}
	if len(kinds) != len(want) {
		t.Fatalf("interfaces by card and device = %v, want %v", kinds, want)
	}
	for p, k := range want {
		if kinds[p] != k {
			t.Errorf("interface on card %d at device %d = %q, want %q", p.card, p.device, kinds[p], k)
		}
	}

	enis, err := describeInterfaces(t, c, &awsec2.DescribeNetworkInterfacesInput{Filters: []types.Filter{filter("attachment.instance-id", id)}})
	if err != nil || len(enis) != 5 {
		t.Fatalf("interfaces attached to the instance = %d, %v", len(enis), err)
	}
	found, err := describeInstances(t, c, &awsec2.DescribeInstancesInput{Filters: []types.Filter{filter("network-interface.network-interface-id", secondary)}})
	if err != nil || len(found) != 1 {
		t.Errorf("instance by a secondary interface = %v, %v", found, err)
	}
	if subnets := describeSubnets(t, c, filter("subnet-id", sub)); aws.ToInt32(subnets[0].AvailableIpAddressCount) != 251-2 {
		t.Errorf("free addresses = %d, want 249: efa-only interfaces take none", aws.ToInt32(subnets[0].AvailableIpAddressCount))
	}
	if got, _ := s.LookupInstance(region, id); len(got.NetworkInterfaceIDs) != 5 || got.NetworkInterfaceIDs[0] != got.NetworkInterfaceID {
		t.Errorf("LookupInstance interfaces = %v, primary %s", got.NetworkInterfaceIDs, got.NetworkInterfaceID)
	}

	if _, err := c.TerminateInstances(t.Context(), &awsec2.TerminateInstancesInput{InstanceIds: []string{id}}); err != nil {
		t.Fatal(err)
	}
	s.Settle()
	if left := s.NetworkInterfaces(); len(left) != 0 {
		t.Errorf("interfaces after termination = %+v, want all deleted on termination", left)
	}
	if got, _ := s.LookupInstance(region, id); len(got.NetworkInterfaceIDs) != 0 {
		t.Errorf("a terminated instance still lists interfaces %v", got.NetworkInterfaceIDs)
	}
}

func TestLaunchWithAnInterfaceOnEachCard(t *testing.T) {
	s := ec2.New()
	putNetworkTypes(t, s)
	c := newClient(t, s)
	image := putImage(t, s, ec2.Image{})

	in := launchWith(image, plainTwo, nic(0, 0, subnet, ""), nic(1, 0, subnet, ""))
	in.MinCount, in.MaxCount = aws.Int32(2), aws.Int32(2)
	in.NetworkInterfaces[1].DeleteOnTermination = aws.Bool(false)
	insts := run(t, c, in)
	if len(insts) != 2 {
		t.Fatalf("launched %d instances, want 2", len(insts))
	}
	for _, inst := range insts {
		if len(inst.NetworkInterfaces) != 2 || aws.ToString(inst.PublicIpAddress) != "" {
			t.Errorf("instance %s = %d interfaces, public ip %q", aws.ToString(inst.InstanceId), len(inst.NetworkInterfaces), aws.ToString(inst.PublicIpAddress))
		}
	}
	if got := len(s.NetworkInterfaces()); got != 4 {
		t.Fatalf("%d interfaces, want two for each instance", got)
	}
	if _, err := c.TerminateInstances(t.Context(), &awsec2.TerminateInstancesInput{InstanceIds: ids(insts)}); err != nil {
		t.Fatal(err)
	}
	s.Settle()
	left := s.NetworkInterfaces()
	if len(left) != 2 || left[0].Status != "available" || left[0].NetworkCardIndex != 1 || left[1].Status != "available" {
		t.Errorf("interfaces after termination = %+v, want the two kept on card 1, available", left)
	}
}

func TestMultiCardLaunchErrors(t *testing.T) {
	s := ec2.New()
	putNetworkTypes(t, s)
	c := newClient(t, s)
	vpc := createVPC(t, c, "10.0.0.0/16")
	sub := createSubnet(t, c, vpc, "10.0.0.0/24", region+"a")
	elsewhere := createSubnet(t, c, vpc, "10.0.1.0/24", region+"b")
	image := putImage(t, s, ec2.Image{})

	for _, tc := range []struct {
		name string
		in   *awsec2.RunInstancesInput
		code string
	}{
		{"a card the type does not have", launchWith(image, fourCards, nic(0, 0, sub, "efa"), nic(4, 0, sub, "efa-only")), "InvalidParameterValue"},
		{"more interfaces than a card takes", launchWith(image, fourCards,
			nic(0, 0, sub, "efa"), nic(1, 0, sub, "efa-only"), nic(1, 1, sub, ""), nic(1, 2, sub, "")), "AttachmentLimitExceeded"},
		{"more interfaces than the primary's card takes", launchWith(image, plainTwo, nic(0, 0, sub, ""), nic(0, 1, sub, "")), "AttachmentLimitExceeded"},
		{"EFA on a type without it", launchWith(image, plainTwo, nic(0, 0, sub, "efa")), "InvalidParameterCombination"},
		{"efa-only on a type without EFA", launchWith(image, plainTwo, nic(0, 0, sub, ""), nic(1, 0, sub, "efa-only")), "InvalidParameterCombination"},
		{"more EFA interfaces than the type takes", launchWith(image, twoCards, nic(0, 0, sub, "efa"), nic(1, 0, sub, "efa-only")), "InvalidParameterCombination"},
		{"one device index twice on a card", launchWith(image, fourCards, nic(0, 0, sub, "efa"), nic(1, 0, sub, "efa-only"), nic(1, 0, sub, "efa-only")), "InvalidParameterValue"},
		{"no primary interface", launchWith(image, fourCards, nic(1, 0, sub, "efa-only")), "InvalidParameterValue"},
		{"a secondary interface in another zone", launchWith(image, fourCards, nic(0, 0, sub, "efa"), nic(1, 0, elsewhere, "efa-only")), "InvalidParameterValue"},
		{"an efa-only interface with an address", func() *awsec2.RunInstancesInput {
			in := launchWith(image, fourCards, nic(0, 0, sub, "efa"), nic(1, 0, sub, "efa-only"))
			in.NetworkInterfaces[1].PrivateIpAddress = aws.String("10.0.0.9")
			return in
		}(), "InvalidParameterValue"},
		{"a public address with several interfaces", func() *awsec2.RunInstancesInput {
			in := launchWith(image, fourCards, nic(0, 0, sub, "efa"), nic(1, 0, sub, "efa-only"))
			in.NetworkInterfaces[0].AssociatePublicIpAddress = aws.Bool(true)
			return in
		}(), "InvalidParameterCombination"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.RunInstances(t.Context(), tc.in)
			wantCode(t, "run", err, tc.code)
			if got := s.Instances(); len(got) != 0 {
				t.Fatalf("a failed launch left %+v", got)
			}
			if got := s.NetworkInterfaces(); len(got) != 0 {
				t.Fatalf("a failed launch left interfaces %+v", got)
			}
		})
	}
}
