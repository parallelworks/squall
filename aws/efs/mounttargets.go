package efs

import (
	"encoding/binary"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

const (
	maxSecurityGroups = 5
	// reservedAtStart is how many addresses at the start of a subnet EC2 keeps for itself; it keeps the last as well.
	reservedAtStart = 4
)

// Subnet is a VPC subnet mount targets can be created in.
type Subnet struct {
	SubnetID string
	VPCID    string
	// CIDRBlock is the subnet's IPv4 range, which mount targets take
	// addresses from.
	CIDRBlock          string
	AvailabilityZone   string
	AvailabilityZoneID string
}

// MountTarget is a file system's mount target in a subnet.
type MountTarget struct {
	// Region is where the mount target is. The server sets it.
	Region        string
	MountTargetID string
	FileSystemID  string
	SubnetID      string
	// VPCID, AvailabilityZoneName and AvailabilityZoneID are the subnet's.
	// The server sets them.
	VPCID                string
	AvailabilityZoneName string
	AvailabilityZoneID   string
	IPAddress            string
	NetworkInterfaceID   string
	SecurityGroups       []string
	// LifeCycleState is creating, available, deleting or error.
	LifeCycleState string
	// StatusMessage says why a mount target is in the error state.
	StatusMessage string

	// wait counts the describes still to see the mount target in transition.
	wait int
	// failure, when set, makes a mount target that is creating settle in the
	// error state with it as its status message.
	failure string
}

func (mt *MountTarget) clone() MountTarget {
	c := *mt
	c.SecurityGroups = slices.Clone(mt.SecurityGroups)
	return c
}

type createMountTargetInput struct {
	FileSystemID   *string  `json:"FileSystemId"`
	SubnetID       *string  `json:"SubnetId"`
	IPAddress      *string  `json:"IpAddress"`
	IPv6Address    *string  `json:"Ipv6Address"`
	IPAddressType  *string  `json:"IpAddressType"`
	SecurityGroups []string `json:"SecurityGroups"`
}

type mountTargetJSON struct {
	OwnerID              string `json:"OwnerId"`
	MountTargetID        string `json:"MountTargetId"`
	FileSystemID         string `json:"FileSystemId"`
	SubnetID             string `json:"SubnetId"`
	LifeCycleState       string `json:"LifeCycleState"`
	StatusMessage        string `json:"StatusMessage,omitzero"`
	IPAddress            string `json:"IpAddress"`
	NetworkInterfaceID   string `json:"NetworkInterfaceId"`
	AvailabilityZoneID   string `json:"AvailabilityZoneId,omitzero"`
	AvailabilityZoneName string `json:"AvailabilityZoneName"`
	VPCID                string `json:"VpcId"`
}

type describeMountTargetsOutput struct {
	Marker       string            `json:"Marker,omitzero"`
	MountTargets []mountTargetJSON `json:"MountTargets"`
	NextMarker   string            `json:"NextMarker,omitzero"`
}

func (s *Server) renderMountTarget(mt *MountTarget) mountTargetJSON {
	return mountTargetJSON{
		OwnerID: s.account, MountTargetID: mt.MountTargetID, FileSystemID: mt.FileSystemID, SubnetID: mt.SubnetID,
		LifeCycleState: mt.LifeCycleState, StatusMessage: mt.StatusMessage, IPAddress: mt.IPAddress, NetworkInterfaceID: mt.NetworkInterfaceID,
		AvailabilityZoneID: mt.AvailabilityZoneID, AvailabilityZoneName: mt.AvailabilityZoneName, VPCID: mt.VPCID,
	}
}

func (s *Server) createMountTargetTarget(c *call) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	c.newID = unusedID(s, "fsmt", s.lookupRegion(c.region).mountTargets)
	return c.region + "/" + c.newID
}

func (s *Server) describeMountTargetsTarget(c *call) string {
	switch {
	case c.query.Has("MountTargetId"):
		return c.region + "/" + c.query.Get("MountTargetId")
	case c.query.Has("FileSystemId"):
		return s.fileSystemTarget(&call{region: c.region, id: c.query.Get("FileSystemId")})
	case c.query.Has("AccessPointId"):
		return c.region + "/" + c.query.Get("AccessPointId")
	}
	return c.region + "/mount-targets"
}

func (s *Server) createMountTarget(c *call) (int, any, *apiError) {
	in := c.in.(*createMountTargetInput)
	switch {
	case in.FileSystemID == nil || *in.FileSystemID == "":
		return 0, nil, badRequest("FileSystemId is required")
	case in.SubnetID == nil || *in.SubnetID == "":
		return 0, nil, badRequest("SubnetId is required")
	case in.IPv6Address != nil:
		return 0, nil, badRequest("squall: IPv6 mount targets are not supported")
	case in.IPAddressType != nil && *in.IPAddressType != "IPV4_ONLY":
		if *in.IPAddressType == "IPV6_ONLY" || *in.IPAddressType == "DUAL_STACK" {
			return 0, nil, badRequest("squall: IPv6 mount targets are not supported")
		}
		return 0, nil, badRequest("invalid IpAddressType %q", *in.IPAddressType)
	case len(in.SecurityGroups) > maxSecurityGroups:
		return 0, nil, securityGroupLimit()
	}
	found := s.lookupSubnet(c.region, *in.SubnetID)
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	fs, err := s.lookupFileSystem(rs, c.region, *in.FileSystemID)
	if err != nil {
		return 0, nil, err
	}
	if fs.LifeCycleState != stateAvailable {
		return 0, nil, incorrectFileSystemState(fs)
	}
	mt := &MountTarget{
		Region: c.region, MountTargetID: c.newID, FileSystemID: fs.FileSystemID, SubnetID: *in.SubnetID,
		SecurityGroups: slices.Clone(in.SecurityGroups), LifeCycleState: stateCreating, wait: max(s.settleAfter, 0), failure: c.failure,
	}
	if in.IPAddress != nil {
		mt.IPAddress = *in.IPAddress
	}
	if _, taken := rs.mountTargets[mt.MountTargetID]; mt.MountTargetID == "" || taken {
		mt.MountTargetID = unusedID(s, "fsmt", rs.mountTargets)
	}
	if err := s.place(rs, mt, found); err != nil {
		return 0, nil, err
	}
	rs.mountTargets[mt.MountTargetID] = mt
	return http.StatusOK, s.renderMountTarget(mt), nil
}

func securityGroupLimit() *apiError {
	return clientError(http.StatusBadRequest, "SecurityGroupLimitExceeded", "A mount target takes at most %d security groups", maxSecurityGroups)
}

// checkSubnet checks that sub is one mount targets can be created in, and
// masks its CIDR block.
func checkSubnet(sub *Subnet) error {
	if sub.SubnetID == "" || sub.VPCID == "" || sub.AvailabilityZone == "" {
		return fmt.Errorf("a subnet needs an ID, a VPC ID and an availability zone: %+v", *sub)
	}
	block, err := netip.ParsePrefix(sub.CIDRBlock)
	if err != nil || !block.Addr().Is4() {
		return fmt.Errorf("subnet %s needs an IPv4 CIDR block, not %q", sub.SubnetID, sub.CIDRBlock)
	}
	sub.CIDRBlock = block.Masked().String()
	return nil
}

// foundSubnet is what WithSubnetLookup returned for a subnet.
type foundSubnet struct {
	sub Subnet
	ok  bool
	// err is why the subnet it returned is not one mount targets can use.
	err error
}

// lookupSubnet asks WithSubnetLookup for the subnet with id in region. The
// caller does not hold s.mu, so the lookup may call other stand-ins.
func (s *Server) lookupSubnet(region, id string) foundSubnet {
	if s.subnets == nil {
		return foundSubnet{}
	}
	sub, ok := s.subnets(region, id)
	if !ok {
		return foundSubnet{}
	}
	sub.SubnetID = id
	return foundSubnet{sub: sub, ok: true, err: checkSubnet(&sub)}
}

// subnet returns the subnet with id: the one PutSubnet added, or else the
// one the lookup found. The caller holds s.mu.
func (rs *regionState) subnet(id string, found foundSubnet) (Subnet, *apiError) {
	if sub, ok := rs.subnets[id]; ok {
		return sub, nil
	}
	if !found.ok {
		return Subnet{}, subnetNotFound(id)
	}
	if found.err != nil {
		return Subnet{}, badRequest("squall: the subnet lookup returned a subnet mount targets cannot use: %v", found.err)
	}
	return found.sub, nil
}

// place puts mt in its subnet, taking the subnet's VPC and zone and an
// address in it, as long as its file system has no mount target in the zone
// or in another VPC. The caller holds s.mu.
func (s *Server) place(rs *regionState, mt *MountTarget, found foundSubnet) *apiError {
	sub, err := rs.subnet(mt.SubnetID, found)
	if err != nil {
		return err
	}
	block := netip.MustParsePrefix(sub.CIDRBlock)
	taken := map[netip.Addr]bool{}
	for _, other := range rs.mountTargets {
		if other.FileSystemID == mt.FileSystemID && other.MountTargetID != mt.MountTargetID {
			if other.VPCID != sub.VPCID {
				return mountTargetConflict("File system '%s' has mount targets in %s; all its mount targets must be in one VPC", mt.FileSystemID, other.VPCID)
			}
			if other.AvailabilityZoneName == sub.AvailabilityZone {
				return mountTargetConflict("mount target already exists in this AZ")
			}
		}
		if other.SubnetID == sub.SubnetID {
			if ip, err := netip.ParseAddr(other.IPAddress); err == nil {
				taken[ip] = true
			}
		}
	}
	if mt.IPAddress != "" {
		ip, err := netip.ParseAddr(mt.IPAddress)
		if err != nil || !usable(block, ip) {
			return badRequest("IpAddress %s is not an address of subnet %s (%s) that mount targets can use", mt.IPAddress, sub.SubnetID, block)
		}
		if taken[ip] {
			return clientError(http.StatusConflict, "IpAddressInUse", "IP address %s is already in use in subnet %s", ip, sub.SubnetID)
		}
		mt.IPAddress = ip.String()
	} else {
		ip, ok := free(block, taken)
		if !ok {
			return clientError(http.StatusConflict, "NoFreeAddressesInSubnet", "Subnet %s has no free IP addresses", sub.SubnetID)
		}
		mt.IPAddress = ip.String()
	}
	mt.VPCID, mt.AvailabilityZoneName, mt.AvailabilityZoneID = sub.VPCID, sub.AvailabilityZone, sub.AvailabilityZoneID
	if mt.NetworkInterfaceID == "" {
		mt.NetworkInterfaceID = unusedID[struct{}](s, "eni", nil)
	}
	return nil
}

// offset returns ip's position in block, which holds it.
func offset(block netip.Prefix, ip netip.Addr) uint64 {
	a, b := block.Addr().As4(), ip.As4()
	return uint64(binary.BigEndian.Uint32(b[:]) - binary.BigEndian.Uint32(a[:]))
}

// usable reports whether ip is one of block's addresses EC2 does not keep for itself.
func usable(block netip.Prefix, ip netip.Addr) bool {
	if !ip.Is4() || !block.Contains(ip) {
		return false
	}
	n := offset(block, ip)
	return n >= reservedAtStart && n < 1<<(32-block.Bits())-1
}

// free returns the lowest usable address of block not taken.
func free(block netip.Prefix, taken map[netip.Addr]bool) (netip.Addr, bool) {
	ip := block.Addr()
	for range reservedAtStart {
		ip = ip.Next()
	}
	for ; usable(block, ip); ip = ip.Next() {
		if !taken[ip] {
			return ip, true
		}
	}
	return netip.Addr{}, false
}

func (s *Server) describeMountTargets(c *call) (int, any, *apiError) {
	limit, err := pageSize(c.query, "MaxItems")
	if err != nil {
		return 0, nil, err
	}
	named := 0
	for _, name := range []string{"FileSystemId", "MountTargetId", "AccessPointId"} {
		if c.query.Has(name) {
			named++
		}
	}
	if named != 1 {
		return 0, nil, badRequest("DescribeMountTargets takes exactly one of FileSystemId, MountTargetId and AccessPointId")
	}
	start, err := pageStart(c.query, "Marker")
	if err != nil {
		return 0, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	var matched []*MountTarget
	switch {
	case c.query.Has("AccessPointId"):
		return 0, nil, accessPointNotFound(c.query.Get("AccessPointId"))
	case c.query.Has("MountTargetId"):
		id := c.query.Get("MountTargetId")
		mt, ok := rs.mountTargets[id]
		if !ok || !s.advanceMountTarget(rs, mt) {
			return 0, nil, mountTargetNotFound(id)
		}
		matched = append(matched, mt)
	default:
		fs, err := s.lookupFileSystem(rs, c.region, c.query.Get("FileSystemId"))
		if err != nil {
			return 0, nil, err
		}
		for _, mt := range rs.mountTargets {
			if mt.FileSystemID == fs.FileSystemID && s.advanceMountTarget(rs, mt) {
				matched = append(matched, mt)
			}
		}
		slices.SortFunc(matched, func(a, b *MountTarget) int { return strings.Compare(a.MountTargetID, b.MountTargetID) })
	}
	got, next := page(matched, func(mt *MountTarget) string { return mt.MountTargetID }, start, limit)
	out := describeMountTargetsOutput{Marker: c.query.Get("Marker"), MountTargets: []mountTargetJSON{}, NextMarker: next}
	for _, mt := range got {
		out.MountTargets = append(out.MountTargets, s.renderMountTarget(mt))
	}
	return http.StatusOK, out, nil
}

func (s *Server) deleteMountTarget(c *call) (int, any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	mt, ok := s.lookupRegion(c.region).mountTargets[c.id]
	if !ok {
		return 0, nil, mountTargetNotFound(c.id)
	}
	if mt.LifeCycleState != stateDeleting {
		mt.LifeCycleState, mt.wait = stateDeleting, max(s.settleAfter, 0)
	}
	return http.StatusNoContent, nil, nil
}

// advanceMountTarget counts a describe of mt, settling it once enough have
// seen it in transition, and reports whether it still exists. The caller
// holds s.mu.
func (s *Server) advanceMountTarget(rs *regionState, mt *MountTarget) bool {
	if !transitional(mt.LifeCycleState) || s.settleAfter < 0 {
		return true
	}
	if mt.wait > 0 {
		mt.wait--
		return true
	}
	return rs.settleMountTarget(mt)
}

// settleMountTarget completes mt's creation or deletion and reports whether
// it still exists. The caller holds s.mu.
func (rs *regionState) settleMountTarget(mt *MountTarget) bool {
	mt.wait = 0
	switch mt.LifeCycleState {
	case stateCreating:
		mt.LifeCycleState = stateAvailable
		if mt.failure != "" {
			mt.LifeCycleState, mt.StatusMessage = stateError, mt.failure
		}
	case stateDeleting:
		delete(rs.mountTargets, mt.MountTargetID)
		return false
	}
	return true
}

// PutSubnet adds sub to region, or replaces the subnet with its ID, for
// mount targets to be created in.
func (s *Server) PutSubnet(region string, sub Subnet) error {
	if err := checkSubnet(&sub); err != nil {
		return fmt.Errorf("efs: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.region(region).subnets[sub.SubnetID] = sub
	return nil
}

// PutMountTarget adds mt to region as though a create had made it, in the
// state it names, available by default; one that is creating or deleting
// settles as a created or deleted one does. Its file system must exist and
// not be deleting, in any other state, and its subnet must be one the server
// knows. It takes a fresh ID and network interface ID when mt has none, and
// an address as CreateMountTarget does when it names none, and returns it as
// stored. It fails, as CreateMountTarget does, for a taken address, a second
// mount target in the zone or one in another VPC.
func (s *Server) PutMountTarget(region string, mt MountTarget) (MountTarget, error) {
	mt.Region, mt.wait, mt.failure = region, 0, ""
	mt.SecurityGroups = slices.Clone(mt.SecurityGroups)
	if mt.LifeCycleState == "" {
		mt.LifeCycleState = stateAvailable
	}
	if !slices.Contains([]string{stateCreating, stateAvailable, stateDeleting, stateError}, mt.LifeCycleState) {
		return MountTarget{}, fmt.Errorf("efs: invalid lifecycle state %q", mt.LifeCycleState)
	}
	if transitional(mt.LifeCycleState) {
		mt.wait = max(s.settleAfter, 0)
	}
	if len(mt.SecurityGroups) > maxSecurityGroups {
		return MountTarget{}, fmt.Errorf("efs: %s", securityGroupLimit().Message)
	}
	found := s.lookupSubnet(region, mt.SubnetID)
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(region)
	fs, ok := rs.fileSystems[mt.FileSystemID]
	if !ok {
		return MountTarget{}, fmt.Errorf("efs: file system %s does not exist in %s", mt.FileSystemID, region)
	}
	if fs.LifeCycleState == stateDeleting {
		return MountTarget{}, fmt.Errorf("efs: file system %s is deleting", mt.FileSystemID)
	}
	if mt.MountTargetID == "" {
		mt.MountTargetID = unusedID(s, "fsmt", rs.mountTargets)
	}
	if _, ok := rs.mountTargets[mt.MountTargetID]; ok {
		return MountTarget{}, fmt.Errorf("efs: mount target %s already exists in %s", mt.MountTargetID, region)
	}
	stored := &mt
	if err := s.place(rs, stored, found); err != nil {
		return MountTarget{}, fmt.Errorf("efs: %s: %s", err.Code, err.Message)
	}
	rs.mountTargets[stored.MountTargetID] = stored
	return stored.clone(), nil
}

// MountTargets returns every mount target, ordered by region and ID.
func (s *Server) MountTargets() []MountTarget {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []MountTarget
	for _, region := range slices.Sorted(maps.Keys(s.regions)) {
		rs := s.regions[region]
		for _, id := range slices.Sorted(maps.Keys(rs.mountTargets)) {
			out = append(out, rs.mountTargets[id].clone())
		}
	}
	return out
}

// LookupMountTarget returns the mount target with id in region.
func (s *Server) LookupMountTarget(region, id string) (MountTarget, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	mt, ok := s.lookupRegion(region).mountTargets[id]
	if !ok {
		return MountTarget{}, false
	}
	return mt.clone(), true
}
