package core

import (
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/parallelworks/squall/internal/oci"
)

// Vcn is a virtual cloud network.
type Vcn struct {
	Resource
	CidrBlock             string   `json:"cidrBlock"`
	CidrBlocks            []string `json:"cidrBlocks"`
	DefaultDhcpOptionsID  string   `json:"defaultDhcpOptionsId"`
	DefaultRouteTableID   string   `json:"defaultRouteTableId"`
	DefaultSecurityListID string   `json:"defaultSecurityListId"`
	DNSLabel              string   `json:"dnsLabel,omitempty"`
	VcnDomainName         string   `json:"vcnDomainName,omitempty"`
}

func (v *Vcn) clone() Vcn {
	out := *v
	out.Resource = v.Resource.clone()
	out.CidrBlocks = slices.Clone(v.CidrBlocks)
	return out
}

func (v *Vcn) prefixes() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(v.CidrBlocks))
	for _, c := range v.CidrBlocks {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}

// DhcpOptions are the DHCP options of a VCN's subnets.
type DhcpOptions struct {
	Resource
	VcnID          string       `json:"vcnId"`
	Options        []DhcpOption `json:"options"`
	DomainNameType string       `json:"domainNameType,omitempty"`
}

// DhcpOption is a DomainNameServer or SearchDomain option.
type DhcpOption struct {
	Type              string   `json:"type"`
	ServerType        string   `json:"serverType,omitempty"`
	CustomDNSServers  []string `json:"customDnsServers,omitempty"`
	SearchDomainNames []string `json:"searchDomainNames,omitempty"`
}

func (d *DhcpOptions) clone() DhcpOptions {
	out := *d
	out.Resource = d.Resource.clone()
	out.Options = make([]DhcpOption, len(d.Options))
	for i, o := range d.Options {
		o.CustomDNSServers = slices.Clone(o.CustomDNSServers)
		o.SearchDomainNames = slices.Clone(o.SearchDomainNames)
		out.Options[i] = o
	}
	return out
}

var networkStates = []string{"PROVISIONING", "AVAILABLE", "TERMINATING", "TERMINATED", "UPDATING"}

// parseCIDR reads an IPv4 CIDR block of /16 to /30 for field.
func parseCIDR(field, s string) (netip.Prefix, *oci.Error) {
	p, err := netip.ParsePrefix(s)
	if err != nil || !p.Addr().Is4() {
		return netip.Prefix{}, oci.InvalidParameter("%s %q is not a valid IPv4 CIDR block.", field, s)
	}
	if p != p.Masked() {
		return netip.Prefix{}, oci.InvalidParameter("%s %q is not a valid CIDR block; did you mean %s?", field, s, p.Masked())
	}
	if p.Bits() < 16 || p.Bits() > 30 {
		return netip.Prefix{}, oci.InvalidParameter("%s %q must have a prefix length from /16 to /30.", field, s)
	}
	return p, nil
}

// validLabel reports whether s is a DNS label OCI takes: a letter, then
// letters and digits, at most n in all.
func validLabel(s string, n int) bool {
	if s == "" || len(s) > n || !isLetter(s[0]) {
		return false
	}
	for i := range len(s) {
		if !isLetter(s[i]) && (s[i] < '0' || s[i] > '9') {
			return false
		}
	}
	return true
}

func isLetter(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

func (s *Server) createVcn(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		CompartmentID *string           `json:"compartmentId"`
		CidrBlock     *string           `json:"cidrBlock"`
		CidrBlocks    []string          `json:"cidrBlocks"`
		DisplayName   *string           `json:"displayName"`
		DNSLabel      *string           `json:"dnsLabel"`
		FreeformTags  map[string]string `json:"freeformTags"`
		DefinedTags   oci.DefinedTags   `json:"definedTags"`
		IsIpv6Enabled *bool             `json:"isIpv6Enabled"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	compartment := deref(req.CompartmentID)
	if compartment == "" {
		return oci.Reply{}, oci.MissingParameter("compartmentId")
	}
	if deref(req.IsIpv6Enabled) {
		return oci.Reply{}, oci.InvalidParameter("squall: IPv6 is not supported.")
	}
	blocks := slices.Clone(req.CidrBlocks)
	switch {
	case req.CidrBlock != nil && blocks != nil && (len(blocks) != 1 || blocks[0] != *req.CidrBlock):
		return oci.Reply{}, oci.InvalidParameter("Specify either cidrBlock or cidrBlocks, not both.")
	case req.CidrBlock != nil:
		blocks = []string{*req.CidrBlock}
	case len(blocks) == 0:
		return oci.Reply{}, oci.MissingParameter("cidrBlocks")
	}
	if len(blocks) > 5 {
		return oci.Reply{}, oci.LimitExceeded("A VCN can have at most 5 CIDR blocks.")
	}
	var prefixes []netip.Prefix
	for _, b := range blocks {
		p, err := parseCIDR("cidrBlock", b)
		if err != nil {
			return oci.Reply{}, err
		}
		for _, q := range prefixes {
			if p.Overlaps(q) {
				return oci.Reply{}, oci.InvalidParameter("The CIDR blocks %s and %s overlap.", q, p)
			}
		}
		prefixes = append(prefixes, p)
	}
	label := deref(req.DNSLabel)
	if req.DNSLabel != nil && !validLabel(label, 15) {
		return oci.Reply{}, oci.InvalidParameter("dnsLabel %q must start with a letter and hold at most 15 letters and digits.", label)
	}
	if err := s.checkCompartment(compartment); err != nil {
		return oci.Reply{}, err
	}
	if c.Check(s.policy, compartment, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := s.checkTags(c, compartment, req.FreeformTags, req.DefinedTags); err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v := &entry[Vcn]{etag: s.etag(), val: Vcn{
		Resource:  s.newResource("vcn", compartment, deref(req.DisplayName), "PROVISIONING", req.FreeformTags, req.DefinedTags),
		CidrBlock: blocks[0], CidrBlocks: blocks, DNSLabel: label,
	}}
	if label != "" {
		v.val.VcnDomainName = strings.ToLower(label) + ".oraclevcn.com"
	}
	id, name := v.val.ID, v.val.DisplayName
	v.val.DefaultRouteTableID = addDefault(s, s.routeTables, func(r Resource) RouteTable {
		r.DisplayName = "Default Route Table for " + name
		return RouteTable{Resource: r, VcnID: id, RouteRules: []RouteRule{}}
	}, "routetable", compartment)
	v.val.DefaultSecurityListID = addDefault(s, s.securityLists, func(r Resource) SecurityList {
		r.DisplayName = "Default Security List for " + name
		return SecurityList{Resource: r, VcnID: id, IngressSecurityRules: defaultIngress(blocks[0]), EgressSecurityRules: defaultEgress()}
	}, "securitylist", compartment)
	v.val.DefaultDhcpOptionsID = addDefault(s, s.dhcpOptions, func(r Resource) DhcpOptions {
		r.DisplayName = "Default DHCP Options for " + name
		opts := []DhcpOption{{Type: "DomainNameServer", ServerType: "VcnLocalPlusInternet"}}
		if v.val.VcnDomainName != "" {
			opts = append(opts, DhcpOption{Type: "SearchDomain", SearchDomainNames: []string{v.val.VcnDomainName}})
		}
		return DhcpOptions{Resource: r, VcnID: id, Options: opts, DomainNameType: "CUSTOM_DOMAIN"}
	}, "dhcpoptions", compartment)
	s.vcns[id] = v
	reply := oci.Reply{Status: http.StatusOK, Body: v.val.clone(), ETag: v.etag}
	v.pending.Begin(s.settleAfter, func() {
		if c.Fail != nil {
			s.dropVcn(id)
			return
		}
		v.val.LifecycleState, v.etag = "AVAILABLE", s.etag()
	})
	return reply, nil
}

// addDefault adds one of a VCN's default resources. The caller holds s.mu.
func addDefault[T any](s *Server, m map[string]*entry[T], build func(Resource) T, kind, compartment string) string {
	r := s.newResource(kind, compartment, "", "AVAILABLE", nil, nil)
	m[r.ID] = &entry[T]{val: build(r), etag: s.etag()}
	return r.ID
}

// dropVcn removes a VCN and everything in it, as when its create fails:
// its subnets, terminating the instances with VNICs in them, gateways, route
// tables, security lists and DHCP options. The caller holds s.mu.
func (s *Server) dropVcn(id string) {
	if _, ok := s.vcns[id]; !ok {
		return
	}
	for snID, sn := range s.subnets {
		if sn.val.VcnID != id {
			continue
		}
		for _, a := range s.attachments {
			if inst, ok := s.instances[a.val.InstanceID]; ok && a.val.SubnetID == snID && inst.val.LifecycleState != "TERMINATED" {
				inst.pending.Finish()
				s.terminated(inst, false)
			}
		}
		s.dropSubnet(snID)
	}
	maps.DeleteFunc(s.internetGateways, func(_ string, g *entry[InternetGateway]) bool { return g.val.VcnID == id })
	for natID, g := range s.natGateways {
		if g.val.VcnID == id {
			s.dropNatGateway(natID)
		}
	}
	s.dropDefaults(id)
	delete(s.vcns, id)
}

// dropDefaults removes the route tables, security lists and DHCP options in
// a VCN: its defaults and, when its create fails, any others. The caller
// holds s.mu.
func (s *Server) dropDefaults(id string) {
	maps.DeleteFunc(s.routeTables, func(_ string, t *entry[RouteTable]) bool { return t.val.VcnID == id })
	maps.DeleteFunc(s.securityLists, func(_ string, l *entry[SecurityList]) bool { return l.val.VcnID == id })
	maps.DeleteFunc(s.dhcpOptions, func(_ string, d *entry[DhcpOptions]) bool { return d.val.VcnID == id })
}

func defaultIngress(vcnCIDR string) []IngressSecurityRule {
	return []IngressSecurityRule{
		{Protocol: "6", Source: "0.0.0.0/0", SourceType: "CIDR_BLOCK", TCPOptions: &PortOptions{DestinationPortRange: &PortRange{Min: 22, Max: 22}}},
		{Protocol: "1", Source: "0.0.0.0/0", SourceType: "CIDR_BLOCK", ICMPOptions: &ICMPOptions{Type: 3, Code: new(4)}},
		{Protocol: "1", Source: vcnCIDR, SourceType: "CIDR_BLOCK", ICMPOptions: &ICMPOptions{Type: 3}},
	}
}

func defaultEgress() []EgressSecurityRule {
	return []EgressSecurityRule{{Protocol: "all", Destination: "0.0.0.0/0", DestinationType: "CIDR_BLOCK"}}
}

func (s *Server) getVcn(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.vcns, observeSelf)
}

func (s *Server) listVcns(c *oci.Call) (oci.Reply, *oci.Error) {
	lq, err := parseList(c, networkStates)
	if err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return list(s, c, lq, s.vcns, observeSelf, nil)
}

func (s *Server) deleteVcn(c *oci.Call) (oci.Reply, *oci.Error) {
	id := c.R.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.vcns[id]
	if !ok || v.val.LifecycleState == "TERMINATED" {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := c.IfMatch(v.etag); err != nil {
		return oci.Reply{}, err
	}
	if v.val.LifecycleState == "TERMINATING" {
		return oci.Reply{Status: http.StatusNoContent}, nil
	}
	if kind, other := s.vcnDependent(v); other != "" {
		return oci.Reply{}, referenced("Vcn", id, kind, other)
	}
	v.pending.Finish()
	if _, ok := s.vcns[id]; !ok {
		return oci.Reply{}, oci.NotFound()
	}
	was := v.val.LifecycleState
	v.val.LifecycleState, v.etag = "TERMINATING", s.etag()
	v.pending.Begin(s.settleAfter, func() {
		if c.Fail != nil {
			v.val.LifecycleState, v.etag = was, s.etag()
			return
		}
		s.dropDefaults(id)
		finishDelete(s, v, func() { delete(s.vcns, id) })
	})
	return oci.Reply{Status: http.StatusNoContent}, nil
}

// vcnDependent returns a resource that keeps v from being deleted, by kind
// and OCID, or "" for none. The caller holds s.mu.
func (s *Server) vcnDependent(v *entry[Vcn]) (string, string) {
	id := v.val.ID
	for _, check := range []struct {
		kind string
		ids  []string
	}{
		{"Subnet", inVcn(s.subnets, id, func(x *Subnet) string { return x.VcnID })},
		{"InternetGateway", inVcn(s.internetGateways, id, func(x *InternetGateway) string { return x.VcnID })},
		{"NatGateway", inVcn(s.natGateways, id, func(x *NatGateway) string { return x.VcnID })},
		{"RouteTable", without(inVcn(s.routeTables, id, func(x *RouteTable) string { return x.VcnID }), v.val.DefaultRouteTableID)},
		{"SecurityList", without(inVcn(s.securityLists, id, func(x *SecurityList) string { return x.VcnID }), v.val.DefaultSecurityListID)},
	} {
		if len(check.ids) > 0 {
			return check.kind, check.ids[0]
		}
	}
	return "", ""
}

// inVcn returns the OCIDs of the resources in m that are in vcn, sorted,
// but for TERMINATED ones, which hold on to nothing.
func inVcn[T any, P item[T]](m map[string]*entry[T], vcn string, of func(*T) string) []string {
	var out []string
	for id, e := range m {
		if of(&e.val) == vcn && P(&e.val).common().LifecycleState != "TERMINATED" {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func without(ids []string, id string) []string {
	return slices.DeleteFunc(ids, func(x string) bool { return x == id })
}

func (s *Server) getDhcpOptions(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.dhcpOptions, observeSelf)
}

func (s *Server) updateDhcpOptions(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		DisplayName    *string           `json:"displayName"`
		Options        *[]DhcpOption     `json:"options"`
		DomainNameType *string           `json:"domainNameType"`
		FreeformTags   map[string]string `json:"freeformTags"`
		DefinedTags    oci.DefinedTags   `json:"definedTags"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	if req.Options != nil {
		if err := checkDhcpOptions(*req.Options); err != nil {
			return oci.Reply{}, err
		}
	}
	if t := deref(req.DomainNameType); req.DomainNameType != nil && !slices.Contains([]string{"SUBNET_DOMAIN", "VCN_DOMAIN", "CUSTOM_DOMAIN"}, t) {
		return oci.Reply{}, oci.InvalidParameter("Invalid domainNameType %q.", t)
	}
	id := c.R.PathValue("id")
	if err := s.checkTags(c, id, req.FreeformTags, req.DefinedTags); err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.dhcpOptions[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := c.IfMatch(d.etag); err != nil {
		return oci.Reply{}, err
	}
	if req.DisplayName != nil {
		d.val.DisplayName = *req.DisplayName
	}
	if req.Options != nil {
		d.val.Options = slices.Clone(*req.Options)
	}
	if req.DomainNameType != nil {
		d.val.DomainNameType = *req.DomainNameType
	}
	updateTags(&d.val.Resource, req.FreeformTags, req.DefinedTags)
	d.etag = s.etag()
	return oci.Reply{Status: http.StatusOK, Body: d.val.clone(), ETag: d.etag}, nil
}

func checkDhcpOptions(opts []DhcpOption) *oci.Error {
	seen := map[string]bool{}
	for _, o := range opts {
		if seen[o.Type] {
			return oci.InvalidParameter("DHCP options may hold one option of each type, not two of type %s.", o.Type)
		}
		seen[o.Type] = true
		switch o.Type {
		case "DomainNameServer":
			switch {
			case o.SearchDomainNames != nil:
				return oci.InvalidParameter("A DomainNameServer option takes no searchDomainNames.")
			case o.ServerType == "CustomDnsServer" && (len(o.CustomDNSServers) == 0 || len(o.CustomDNSServers) > 3):
				return oci.InvalidParameter("A CustomDnsServer option needs 1 to 3 customDnsServers.")
			case o.ServerType == "VcnLocal" || o.ServerType == "VcnLocalPlusInternet":
				if len(o.CustomDNSServers) > 0 {
					return oci.InvalidParameter("customDnsServers are allowed only with serverType CustomDnsServer.")
				}
			case o.ServerType != "CustomDnsServer":
				return oci.InvalidParameter("Invalid serverType %q.", o.ServerType)
			}
			for _, a := range o.CustomDNSServers {
				if ip, err := netip.ParseAddr(a); err != nil || !ip.Is4() {
					return oci.InvalidParameter("customDnsServers holds %q, which is not an IPv4 address.", a)
				}
			}
		case "SearchDomain":
			if o.ServerType != "" || o.CustomDNSServers != nil || len(o.SearchDomainNames) != 1 {
				return oci.InvalidParameter("A SearchDomain option takes exactly one search domain name.")
			}
		default:
			return oci.InvalidParameter("Invalid DHCP option type %q.", o.Type)
		}
	}
	return nil
}

// updateTags replaces a resource's tags with those an update sets.
func updateTags(r *Resource, freeform map[string]string, defined oci.DefinedTags) {
	if freeform != nil {
		r.FreeformTags = oci.CloneFreeform(freeform)
	}
	if defined != nil {
		r.DefinedTags = oci.CloneDefined(defined)
	}
}
