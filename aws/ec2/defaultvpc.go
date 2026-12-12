package ec2

import (
	"maps"
	"net/netip"
	"slices"
)

const (
	defaultVPCCIDR    = "172.31.0.0/16"
	defaultSubnetBits = 20
	maxDefaultSubnets = 1 << (defaultSubnetBits - 16)
	routeAnywhere     = "0.0.0.0/0"
)

// WithDefaultVPC gives regions a default VPC, as an AWS account has in each
// region: 172.31.0.0/16 with DNS hostnames on, a /20 default subnet in each
// availability zone (172.31.0.0/20 in the first, 172.31.16.0/20 in the
// second and so on, up to 16) that maps public IP addresses on launch, an
// attached internet gateway, a main route table that routes 0.0.0.0/0 to it,
// a default security group and the region's default DHCP options. Named
// regions have it from the start, so the accessors list it before any call;
// with no regions named, every region has one from the server's first call
// there. Without the option no region has a default VPC.
func WithDefaultVPC(regions ...string) Option {
	return func(s *Server) {
		if len(regions) == 0 {
			s.allDefaultVPCs = true
			return
		}
		if s.defaultVPCRegions == nil {
			s.defaultVPCRegions = map[string]bool{}
		}
		for _, r := range regions {
			s.defaultVPCRegions[r] = true
		}
	}
}

func (s *Server) hasDefaultVPC(region string) bool {
	return s.allDefaultVPCs || s.defaultVPCRegions[region]
}

// createDefaultVPCs creates the default VPCs of the regions WithDefaultVPC names.
func (s *Server) createDefaultVPCs() {
	for _, region := range slices.Sorted(maps.Keys(s.defaultVPCRegions)) {
		s.region(region)
	}
}

// newDefaultVPC stores a default VPC in region with id, or a fresh ID, and
// what EC2 creates with it. The caller holds s.mu.
func (s *Server) newDefaultVPC(rs *regionState, region, id string) *VPC {
	if id == "" {
		id = unusedID(s, "vpc", rs.vpcs)
	}
	v := &VPC{
		Region: region, VPCID: id, CIDRBlock: defaultVPCCIDR, CIDRAssociationID: s.newID("vpc-cidr-assoc"),
		DHCPOptionsID: s.defaultDHCPOptions(rs, region), InstanceTenancy: tenancyDefault,
		EnableDNSSupport: true, EnableDNSHostnames: true, IsDefault: true,
	}
	rs.vpcs[id] = v
	rt := s.newMainRouteTable(rs, v)
	s.newDefaultSecurityGroup(rs, v)
	igw := &InternetGateway{Region: region, InternetGatewayID: unusedID(s, "igw", rs.internetGateways), VPCID: id}
	rs.internetGateways[igw.InternetGatewayID] = igw
	rt.Routes = append(rt.Routes, Route{DestinationCIDRBlock: routeAnywhere, GatewayID: igw.InternetGatewayID, Origin: originRoute})
	for i, z := range s.availabilityZones(region) {
		if i == maxDefaultSubnets {
			break
		}
		cidr := netip.PrefixFrom(netip.AddrFrom4([4]byte{172, 31, byte(i << (24 - defaultSubnetBits)), 0}), defaultSubnetBits)
		sub := &Subnet{
			Region: region, SubnetID: unusedID(s, "subnet", rs.subnets), VPCID: id, CIDRBlock: cidr.String(),
			AvailabilityZone: z.name, AvailabilityZoneID: z.id, DefaultForAZ: true, MapPublicIPOnLaunch: true,
		}
		rs.subnets[sub.SubnetID] = sub
	}
	return v
}

// defaultVPC returns the region's default VPC, or nil. The caller holds s.mu.
func (rs *regionState) defaultVPC() *VPC {
	for _, v := range rs.vpcs {
		if v.IsDefault {
			return v
		}
	}
	return nil
}

// defaultSubnet returns the default subnet RunInstances launches into when a
// launch names no subnet: the one in zone, or in the first of zones that has
// one. The caller holds s.mu.
func (rs *regionState) defaultSubnet(zones []availabilityZone, zone string) (*Subnet, *apiError) {
	v := rs.defaultVPC()
	if v == nil {
		return nil, clientError("VPCIdNotSpecified", "No default VPC for this user. GroupName is only supported for EC2-Classic and default VPC.")
	}
	byZone := map[string]*Subnet{}
	for _, sub := range rs.subnets {
		if sub.DefaultForAZ && sub.VPCID == v.VPCID {
			byZone[sub.AvailabilityZone] = sub
		}
	}
	if zone != "" {
		if sub, ok := byZone[zone]; ok {
			return sub, nil
		}
		return nil, clientError("MissingInput", "No default subnet for availability zone: '%s'.", zone)
	}
	for _, z := range zones {
		if sub, ok := byZone[z.name]; ok {
			return sub, nil
		}
	}
	return nil, clientError("MissingInput", "No subnets found for the default VPC '%s'. Please specify a subnet.", v.VPCID)
}

type createDefaultVPCResponse struct {
	meta
	VPC vpcXML `xml:"vpc"`
}

func (s *Server) createDefaultVPC(c *call) (response, *apiError) {
	if err := c.p.done(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.region(c.region)
	if rs.defaultVPC() != nil {
		return nil, clientError("DefaultVpcAlreadyExists", "A Default VPC already exists for this account in this region.")
	}
	return &createDefaultVPCResponse{VPC: s.newDefaultVPC(rs, c.region, c.id).xml(statePending)}, nil
}
