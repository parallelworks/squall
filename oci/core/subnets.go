package core

import (
	"encoding/binary"
	"net/netip"
	"slices"
	"strings"

	"github.com/parallelworks/squall/internal/oci"
)

// Subnet is a subnet of a VCN.
type Subnet struct {
	Resource
	VcnID                   string   `json:"vcnId"`
	CidrBlock               string   `json:"cidrBlock"`
	AvailabilityDomain      string   `json:"availabilityDomain,omitempty"`
	DNSLabel                string   `json:"dnsLabel,omitempty"`
	SubnetDomainName        string   `json:"subnetDomainName,omitempty"`
	RouteTableID            string   `json:"routeTableId"`
	SecurityListIDs         []string `json:"securityListIds"`
	DhcpOptionsID           string   `json:"dhcpOptionsId"`
	ProhibitPublicIPOnVnic  bool     `json:"prohibitPublicIpOnVnic"`
	ProhibitInternetIngress bool     `json:"prohibitInternetIngress"`
	VirtualRouterIP         string   `json:"virtualRouterIp"`
	VirtualRouterMac        string   `json:"virtualRouterMac"`
}

func (sn *Subnet) clone() Subnet {
	out := *sn
	out.Resource = sn.Resource.clone()
	out.SecurityListIDs = slices.Clone(sn.SecurityListIDs)
	return out
}

func (s *Server) createSubnet(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		vcnChild
		CidrBlock               *string   `json:"cidrBlock"`
		AvailabilityDomain      *string   `json:"availabilityDomain"`
		DNSLabel                *string   `json:"dnsLabel"`
		DhcpOptionsID           *string   `json:"dhcpOptionsId"`
		RouteTableID            *string   `json:"routeTableId"`
		SecurityListIDs         *[]string `json:"securityListIds"`
		ProhibitPublicIPOnVnic  *bool     `json:"prohibitPublicIpOnVnic"`
		ProhibitInternetIngress *bool     `json:"prohibitInternetIngress"`
		Ipv4CidrBlocks          []string  `json:"ipv4CidrBlocks"`
		Ipv6CidrBlock           *string   `json:"ipv6CidrBlock"`
		Ipv6CidrBlocks          []string  `json:"ipv6CidrBlocks"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	if req.Ipv4CidrBlocks != nil || req.Ipv6CidrBlock != nil || req.Ipv6CidrBlocks != nil {
		return oci.Reply{}, oci.InvalidParameter("squall: ipv4CidrBlocks and IPv6 are not supported; use cidrBlock.")
	}
	if req.CidrBlock == nil {
		return oci.Reply{}, oci.MissingParameter("cidrBlock")
	}
	cidr, err := parseCIDR("cidrBlock", *req.CidrBlock)
	if err != nil {
		return oci.Reply{}, err
	}
	prohibit := deref(req.ProhibitPublicIPOnVnic) || deref(req.ProhibitInternetIngress)
	if req.ProhibitPublicIPOnVnic != nil && req.ProhibitInternetIngress != nil && *req.ProhibitPublicIPOnVnic != *req.ProhibitInternetIngress {
		return oci.Reply{}, oci.InvalidParameter("prohibitPublicIpOnVnic and prohibitInternetIngress must match.")
	}
	ad := ""
	if req.AvailabilityDomain != nil {
		var ok bool
		if ad, ok = s.availabilityDomain(*req.AvailabilityDomain); !ok {
			return oci.Reply{}, oci.InvalidParameter("The availability domain %q does not exist.", *req.AvailabilityDomain)
		}
	}
	label := deref(req.DNSLabel)
	if req.DNSLabel != nil && !validLabel(label, 15) {
		return oci.Reply{}, oci.InvalidParameter("dnsLabel %q must start with a letter and hold at most 15 letters and digits.", label)
	}
	if req.SecurityListIDs != nil && len(*req.SecurityListIDs) > 5 {
		return oci.Reply{}, oci.LimitExceeded("A subnet can have at most 5 security lists.")
	}
	v, err := s.checkChild(c, req.vcnChild)
	if err != nil {
		return oci.Reply{}, err
	}
	defer s.mu.Unlock()
	if !slices.ContainsFunc(v.val.prefixes(), func(p netip.Prefix) bool { return p.Bits() <= cidr.Bits() && p.Contains(cidr.Addr()) }) {
		return oci.Reply{}, oci.InvalidParameter("The requested CIDR %s is invalid: it is not within the CIDR blocks of the Vcn %s.", cidr, v.val.ID)
	}
	for _, id := range sortedKeys(s.subnets) {
		other := s.subnets[id].val
		if other.VcnID != v.val.ID || other.LifecycleState == "TERMINATED" {
			continue
		}
		if netip.MustParsePrefix(other.CidrBlock).Overlaps(cidr) {
			return oci.Reply{}, oci.InvalidParameter("The requested CIDR %s is invalid: subnet %s with CIDR %s overlaps with this CIDR.", cidr, id, other.CidrBlock)
		}
		if label != "" && strings.EqualFold(other.DNSLabel, label) {
			return oci.Reply{}, oci.InvalidParameter("The DNS label %s is already in use in the Vcn %s.", label, v.val.ID)
		}
	}
	if label != "" && v.val.DNSLabel == "" {
		return oci.Reply{}, oci.InvalidParameter("The subnet cannot have a DNS label because the Vcn %s has none.", v.val.ID)
	}
	sn := Subnet{
		VcnID: v.val.ID, CidrBlock: cidr.String(), AvailabilityDomain: ad, DNSLabel: label,
		RouteTableID: v.val.DefaultRouteTableID, SecurityListIDs: []string{v.val.DefaultSecurityListID}, DhcpOptionsID: v.val.DefaultDhcpOptionsID,
		ProhibitPublicIPOnVnic: prohibit, ProhibitInternetIngress: prohibit, VirtualRouterIP: cidr.Addr().Next().String(),
	}
	if label != "" {
		sn.SubnetDomainName = strings.ToLower(label) + "." + v.val.VcnDomainName
	}
	if req.RouteTableID != nil {
		if t, ok := s.routeTables[*req.RouteTableID]; !ok || t.val.VcnID != v.val.ID {
			return oci.Reply{}, oci.InvalidParameter("The route table %s is not in the Vcn %s.", *req.RouteTableID, v.val.ID)
		}
		sn.RouteTableID = *req.RouteTableID
	}
	if req.DhcpOptionsID != nil {
		if d, ok := s.dhcpOptions[*req.DhcpOptionsID]; !ok || d.val.VcnID != v.val.ID {
			return oci.Reply{}, oci.InvalidParameter("The DHCP options %s are not in the Vcn %s.", *req.DhcpOptionsID, v.val.ID)
		}
		sn.DhcpOptionsID = *req.DhcpOptionsID
	}
	if req.SecurityListIDs != nil {
		sn.SecurityListIDs = nil
		for _, id := range *req.SecurityListIDs {
			if l, ok := s.securityLists[id]; !ok || l.val.VcnID != v.val.ID {
				return oci.Reply{}, oci.InvalidParameter("The security list %s is not in the Vcn %s.", id, v.val.ID)
			}
			if slices.Contains(sn.SecurityListIDs, id) {
				return oci.Reply{}, oci.InvalidParameter("The security list %s is named twice.", id)
			}
			sn.SecurityListIDs = append(sn.SecurityListIDs, id)
		}
	}
	sn.Resource = s.newResource("subnet", *req.CompartmentID, deref(req.DisplayName), "PROVISIONING", req.FreeformTags, req.DefinedTags)
	sn.VirtualRouterMac = strings.Replace(s.mac(), "02:", "00:", 1)
	e := &entry[Subnet]{val: sn, etag: s.etag()}
	id := sn.ID
	s.subnets[id] = e
	return beginCreate(s, c, e, func() { s.dropSubnet(id) }), nil
}

// dropSubnet removes a subnet. The caller holds s.mu.
func (s *Server) dropSubnet(id string) {
	delete(s.subnets, id)
	delete(s.used, id)
	for pid, p := range s.privateIPs {
		if p.val.SubnetID == id {
			delete(s.privateIPs, pid)
		}
	}
}

func (s *Server) getSubnet(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.subnets, observeSelf)
}

func (s *Server) listSubnets(c *oci.Call) (oci.Reply, *oci.Error) {
	return listInVcn(s, c, s.subnets, func(sn *Subnet) string { return sn.VcnID })
}

func (s *Server) deleteSubnet(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return remove(s, c, s.subnets, "Subnet", func(sn *Subnet) (string, string) {
		if id := first(s.vnics, func(v *Vnic) bool { return v.SubnetID == sn.ID }); id != "" {
			return "VNIC", id
		}
		if id := first(s.privateIPs, func(p *PrivateIP) bool { return p.SubnetID == sn.ID }); id != "" {
			return "PrivateIp", id
		}
		return "", ""
	}, func(id string) { finishDelete(s, s.subnets[id], func() { s.dropSubnet(id) }) })
}

// PrivateIPRequest asks for a private IP in a subnet for a resource another
// stand-in makes, such as a mount target.
type PrivateIPRequest struct {
	SubnetID string
	// AvailabilityDomain, when set, must be the subnet's if the subnet has
	// one.
	AvailabilityDomain string
	CompartmentID      string
	DisplayName        string
	HostnameLabel      string
	// IPAddress asks for an address; the lowest free one is given without
	// it.
	IPAddress string
}

// AllocatePrivateIP gives a private IP in a subnet to a resource another
// stand-in makes, such as a mount target, which then keeps the subnet from
// being deleted until [Server.ReleasePrivateIP]. It fails as OCI fails the
// create that asks for it: the subnet does not exist or is being deleted, is
// in another availability domain, or has no free address, or the address or
// hostname label is taken. The error is an OCI error the stand-in answers
// with.
func (s *Server) AllocatePrivateIP(req PrivateIPRequest) (PrivateIP, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sn, ok := s.subnets[req.SubnetID]
	if !ok {
		return PrivateIP{}, oci.RelatedNotFound("The subnet %s does not exist or is not authorized.", req.SubnetID)
	}
	if st := sn.val.LifecycleState; st != "AVAILABLE" {
		return PrivateIP{}, notAvailable("Subnet", req.SubnetID, st)
	}
	if req.AvailabilityDomain != "" && sn.val.AvailabilityDomain != "" && !equalFold(req.AvailabilityDomain, sn.val.AvailabilityDomain) {
		return PrivateIP{}, oci.InvalidParameter("The subnet %s is in the availability domain %s, not %s.", req.SubnetID, sn.val.AvailabilityDomain, req.AvailabilityDomain)
	}
	p, err := s.newPrivateIP(sn, req.CompartmentID, req.AvailabilityDomain, req.DisplayName, req.HostnameLabel, req.IPAddress, "", false)
	if err != nil {
		return PrivateIP{}, err
	}
	return p.val.clone(), nil
}

// ReleasePrivateIP frees a private IP [Server.AllocatePrivateIP] gave.
func (s *Server) ReleasePrivateIP(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropPrivateIP(id)
}

// newPrivateIP allocates an address in sn, the one want names or the lowest
// free one, after the network address and the virtual router's. The caller
// holds s.mu.
func (s *Server) newPrivateIP(sn *entry[Subnet], compartment, ad, name, hostname, want, vnic string, primary bool) (*entry[PrivateIP], *oci.Error) {
	if hostname != "" {
		if !validHostname(hostname) {
			return nil, oci.InvalidParameter("hostnameLabel %q must start with a letter and hold at most 63 letters, digits and hyphens.", hostname)
		}
		if first(s.privateIPs, func(p *PrivateIP) bool {
			return p.SubnetID == sn.val.ID && strings.EqualFold(p.HostnameLabel, hostname)
		}) != "" {
			return nil, oci.Conflict("The hostname label %s is already in use in the subnet %s.", hostname, sn.val.ID)
		}
	}
	prefix := netip.MustParsePrefix(sn.val.CidrBlock)
	used := s.used[sn.val.ID]
	first, last := prefix.Addr().Next().Next(), lastAddr(prefix).Prev()
	var addr netip.Addr
	if want != "" {
		a, err := netip.ParseAddr(want)
		if err != nil || !prefix.Contains(a) || a.Less(first) || last.Less(a) {
			return nil, oci.InvalidParameter("The private IP %s is not an available address in the subnet %s.", want, sn.val.CidrBlock)
		}
		if used[a] {
			return nil, oci.Conflict("The private IP %s is already in use in the subnet %s.", want, sn.val.ID)
		}
		addr = a
	} else {
		for a := first; !last.Less(a); a = a.Next() {
			if !used[a] {
				addr = a
				break
			}
		}
		if !addr.IsValid() {
			return nil, oci.Conflict("The subnet %s has no free private IP addresses.", sn.val.ID)
		}
	}
	if ad == "" {
		ad = sn.val.AvailabilityDomain
	}
	r := s.newResource("privateip", compartment, cmpOr(name, addr.String()), "", nil, nil)
	e := &entry[PrivateIP]{etag: s.etag(), val: PrivateIP{
		Resource: r, AvailabilityDomain: ad, HostnameLabel: hostname, IPAddress: addr.String(),
		IsPrimary: primary, SubnetID: sn.val.ID, VnicID: vnic,
	}}
	s.privateIPs[r.ID] = e
	if used == nil {
		used = map[netip.Addr]bool{}
		s.used[sn.val.ID] = used
	}
	used[addr] = true
	return e, nil
}

// dropPrivateIP frees a private IP's address. The caller holds s.mu.
func (s *Server) dropPrivateIP(id string) {
	if p, ok := s.privateIPs[id]; ok {
		delete(s.used[p.val.SubnetID], netip.MustParseAddr(p.val.IPAddress))
		delete(s.privateIPs, id)
	}
}

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Addr().As4()
	n := binary.BigEndian.Uint32(b[:]) | (1<<(32-p.Bits()) - 1)
	binary.BigEndian.PutUint32(b[:], n)
	return netip.AddrFrom4(b)
}

// validHostname reports whether s is a hostname label OCI takes, as RFC 952
// and RFC 1123 allow.
func validHostname(s string) bool {
	if s == "" || len(s) > 63 || !isLetter(s[0]) || s[len(s)-1] == '-' {
		return false
	}
	for i := range len(s) {
		if !isLetter(s[i]) && (s[i] < '0' || s[i] > '9') && s[i] != '-' {
			return false
		}
	}
	return true
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Subnets returns every subnet, sorted by OCID, as a get would show it now.
func (s *Server) Subnets() []Subnet { return snapshot(s, s.subnets) }

// LookupSubnet returns the subnet id.
func (s *Server) LookupSubnet(id string) (Subnet, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.subnets[id]; ok {
		return e.val.clone(), true
	}
	return Subnet{}, false
}

func snapshot[T any, P item[T]](s *Server, m map[string]*entry[T]) []T {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire()
	out := make([]T, 0, len(m))
	for _, id := range sortedKeys(m) {
		out = append(out, P(&m[id].val).clone())
	}
	return out
}
