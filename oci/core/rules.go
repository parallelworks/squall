package core

import (
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/squall/internal/oci"
)

const maxRules = 200

// RouteTable is a VCN's route table.
type RouteTable struct {
	Resource
	VcnID      string      `json:"vcnId"`
	RouteRules []RouteRule `json:"routeRules"`
}

// RouteRule sends traffic to a destination CIDR block through a gateway.
type RouteRule struct {
	NetworkEntityID string `json:"networkEntityId"`
	Destination     string `json:"destination,omitempty"`
	DestinationType string `json:"destinationType,omitempty"`
	CidrBlock       string `json:"cidrBlock,omitempty"`
	Description     string `json:"description,omitempty"`
	RouteType       string `json:"routeType,omitempty"`
}

func (t *RouteTable) clone() RouteTable {
	out := *t
	out.Resource = t.Resource.clone()
	out.RouteRules = slices.Clone(t.RouteRules)
	return out
}

// SecurityList is a VCN's set of security rules.
type SecurityList struct {
	Resource
	VcnID                string                `json:"vcnId"`
	IngressSecurityRules []IngressSecurityRule `json:"ingressSecurityRules"`
	EgressSecurityRules  []EgressSecurityRule  `json:"egressSecurityRules"`
}

// IngressSecurityRule allows traffic from a source CIDR block.
type IngressSecurityRule struct {
	Protocol    string       `json:"protocol"`
	Source      string       `json:"source"`
	SourceType  string       `json:"sourceType,omitempty"`
	IsStateless bool         `json:"isStateless"`
	TCPOptions  *PortOptions `json:"tcpOptions,omitempty"`
	UDPOptions  *PortOptions `json:"udpOptions,omitempty"`
	ICMPOptions *ICMPOptions `json:"icmpOptions,omitempty"`
	Description string       `json:"description,omitempty"`
}

// EgressSecurityRule allows traffic to a destination CIDR block.
type EgressSecurityRule struct {
	Protocol        string       `json:"protocol"`
	Destination     string       `json:"destination"`
	DestinationType string       `json:"destinationType,omitempty"`
	IsStateless     bool         `json:"isStateless"`
	TCPOptions      *PortOptions `json:"tcpOptions,omitempty"`
	UDPOptions      *PortOptions `json:"udpOptions,omitempty"`
	ICMPOptions     *ICMPOptions `json:"icmpOptions,omitempty"`
	Description     string       `json:"description,omitempty"`
}

// PortOptions are a TCP or UDP rule's port ranges.
type PortOptions struct {
	DestinationPortRange *PortRange `json:"destinationPortRange,omitempty"`
	SourcePortRange      *PortRange `json:"sourcePortRange,omitempty"`
}

// PortRange is an inclusive range of ports.
type PortRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// ICMPOptions are an ICMP rule's type and code.
type ICMPOptions struct {
	Type int  `json:"type"`
	Code *int `json:"code,omitempty"`
}

func (l *SecurityList) clone() SecurityList {
	out := *l
	out.Resource = l.Resource.clone()
	out.IngressSecurityRules = slices.Clone(l.IngressSecurityRules)
	out.EgressSecurityRules = slices.Clone(l.EgressSecurityRules)
	return out
}

func (s *Server) createRouteTable(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		vcnChild
		RouteRules *[]RouteRule `json:"routeRules"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	if req.RouteRules == nil {
		return oci.Reply{}, oci.MissingParameter("routeRules")
	}
	rules, extra, err := normalizeRoutes(*req.RouteRules)
	if err != nil {
		return oci.Reply{}, err
	}
	v, err := s.checkChild(c, req.vcnChild, extra...)
	if err != nil {
		return oci.Reply{}, err
	}
	defer s.mu.Unlock()
	for _, rule := range rules {
		if !s.gatewayInVcn(rule.NetworkEntityID, v.val.ID) {
			return oci.Reply{}, oci.InvalidParameter("The route target %s is not an internet or NAT gateway of the Vcn %s.", rule.NetworkEntityID, v.val.ID)
		}
	}
	e := &entry[RouteTable]{etag: s.etag(), val: RouteTable{
		Resource: s.newResource("routetable", *req.CompartmentID, deref(req.DisplayName), "PROVISIONING", req.FreeformTags, req.DefinedTags),
		VcnID:    v.val.ID, RouteRules: rules,
	}}
	id := e.val.ID
	s.routeTables[id] = e
	return beginCreate(s, c, e, func() { delete(s.routeTables, id) }), nil
}

// normalizeRoutes checks route rules and fills in what OCI does, returning
// the permissions their targets add.
func normalizeRoutes(rules []RouteRule) ([]RouteRule, []string, *oci.Error) {
	if len(rules) > maxRules {
		return nil, nil, oci.LimitExceeded("A route table can have at most %d rules.", maxRules)
	}
	out := make([]RouteRule, 0, len(rules))
	var extra []string
	seen := map[netip.Prefix]bool{}
	for _, r := range rules {
		if r.NetworkEntityID == "" {
			return nil, nil, oci.MissingParameter("networkEntityId")
		}
		dest := r.Destination
		switch {
		case dest == "" && r.CidrBlock == "":
			return nil, nil, oci.MissingParameter("destination")
		case dest == "":
			dest = r.CidrBlock
		case r.CidrBlock != "" && r.CidrBlock != dest:
			return nil, nil, oci.InvalidParameter("A route rule's cidrBlock and destination must match.")
		}
		switch r.DestinationType {
		case "", "CIDR_BLOCK":
		case "SERVICE_CIDR_BLOCK":
			return nil, nil, oci.InvalidParameter("squall: destinationType SERVICE_CIDR_BLOCK is not supported.")
		default:
			return nil, nil, oci.InvalidParameter("Invalid destinationType %q.", r.DestinationType)
		}
		switch r.RouteType {
		case "", "STATIC":
		case "LOCAL":
			return nil, nil, oci.InvalidParameter("squall: routeType LOCAL is not supported.")
		default:
			return nil, nil, oci.InvalidParameter("Invalid routeType %q.", r.RouteType)
		}
		p, err := netip.ParsePrefix(dest)
		if err != nil || !p.Addr().Is4() || p != p.Masked() {
			return nil, nil, oci.InvalidParameter("The route destination %q is not a valid IPv4 CIDR block.", dest)
		}
		if seen[p] {
			return nil, nil, oci.InvalidParameter("Two route rules have the destination %s.", p)
		}
		seen[p] = true
		perm, ok := gatewayAttach[ocidKind(r.NetworkEntityID)]
		if !ok {
			return nil, nil, oci.InvalidParameter("squall: the route target %s is not an internet or NAT gateway.", r.NetworkEntityID)
		}
		if !slices.Contains(extra, perm) {
			extra = append(extra, perm)
		}
		out = append(out, RouteRule{NetworkEntityID: r.NetworkEntityID, Destination: dest, DestinationType: "CIDR_BLOCK", CidrBlock: dest, Description: r.Description, RouteType: "STATIC"})
	}
	return out, extra, nil
}

// ocidKind is the resource type an OCID names, such as internetgateway.
func ocidKind(id string) string {
	parts := strings.SplitN(id, ".", 3)
	if len(parts) < 2 || parts[0] != "ocid1" {
		return ""
	}
	return parts[1]
}

// gatewayInVcn reports whether id is a gateway of vcn. The caller holds s.mu.
func (s *Server) gatewayInVcn(id, vcn string) bool {
	if g, ok := s.internetGateways[id]; ok {
		return g.val.VcnID == vcn
	}
	if g, ok := s.natGateways[id]; ok {
		return g.val.VcnID == vcn
	}
	return false
}

func (s *Server) getRouteTable(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.routeTables, observeSelf)
}

func (s *Server) listRouteTables(c *oci.Call) (oci.Reply, *oci.Error) {
	return listInVcn(s, c, s.routeTables, func(t *RouteTable) string { return t.VcnID })
}

func (s *Server) deleteRouteTable(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return remove(s, c, s.routeTables, "RouteTable", func(t *RouteTable) (string, string) {
		if v, ok := s.vcns[t.VcnID]; ok && v.val.DefaultRouteTableID == t.ID {
			return "Vcn", t.VcnID
		}
		if id := first(s.subnets, func(sn *Subnet) bool { return sn.RouteTableID == t.ID && sn.LifecycleState != "TERMINATED" }); id != "" {
			return "Subnet", id
		}
		return "", ""
	}, func(id string) { delete(s.routeTables, id) })
}

func (s *Server) createSecurityList(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		vcnChild
		IngressSecurityRules *[]IngressSecurityRule `json:"ingressSecurityRules"`
		EgressSecurityRules  *[]EgressSecurityRule  `json:"egressSecurityRules"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	switch {
	case req.IngressSecurityRules == nil:
		return oci.Reply{}, oci.MissingParameter("ingressSecurityRules")
	case req.EgressSecurityRules == nil:
		return oci.Reply{}, oci.MissingParameter("egressSecurityRules")
	}
	ingress, egress, err := normalizeSecurityRules(*req.IngressSecurityRules, *req.EgressSecurityRules)
	if err != nil {
		return oci.Reply{}, err
	}
	v, err := s.checkChild(c, req.vcnChild)
	if err != nil {
		return oci.Reply{}, err
	}
	defer s.mu.Unlock()
	e := &entry[SecurityList]{etag: s.etag(), val: SecurityList{
		Resource: s.newResource("securitylist", *req.CompartmentID, deref(req.DisplayName), "PROVISIONING", req.FreeformTags, req.DefinedTags),
		VcnID:    v.val.ID, IngressSecurityRules: ingress, EgressSecurityRules: egress,
	}}
	id := e.val.ID
	s.securityLists[id] = e
	return beginCreate(s, c, e, func() { delete(s.securityLists, id) }), nil
}

func (s *Server) getSecurityList(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.securityLists, observeSelf)
}

func (s *Server) listSecurityLists(c *oci.Call) (oci.Reply, *oci.Error) {
	return listInVcn(s, c, s.securityLists, func(l *SecurityList) string { return l.VcnID })
}

func (s *Server) updateSecurityList(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		DisplayName          *string                `json:"displayName"`
		IngressSecurityRules *[]IngressSecurityRule `json:"ingressSecurityRules"`
		EgressSecurityRules  *[]EgressSecurityRule  `json:"egressSecurityRules"`
		FreeformTags         map[string]string      `json:"freeformTags"`
		DefinedTags          oci.DefinedTags        `json:"definedTags"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	ingress, egress, err := normalizeSecurityRules(deref(req.IngressSecurityRules), deref(req.EgressSecurityRules))
	if err != nil {
		return oci.Reply{}, err
	}
	id := c.R.PathValue("id")
	if err := s.checkTags(c, id, req.FreeformTags, req.DefinedTags); err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.securityLists[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := c.IfMatch(e.etag); err != nil {
		return oci.Reply{}, err
	}
	if e.val.LifecycleState == "TERMINATING" {
		return oci.Reply{}, terminating("SecurityList", id)
	}
	if req.DisplayName != nil {
		e.val.DisplayName = *req.DisplayName
	}
	if req.IngressSecurityRules != nil {
		e.val.IngressSecurityRules = ingress
	}
	if req.EgressSecurityRules != nil {
		e.val.EgressSecurityRules = egress
	}
	updateTags(&e.val.Resource, req.FreeformTags, req.DefinedTags)
	e.etag = s.etag()
	return oci.Reply{Status: http.StatusOK, Body: e.val.clone(), ETag: e.etag}, nil
}

func (s *Server) deleteSecurityList(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return remove(s, c, s.securityLists, "SecurityList", func(l *SecurityList) (string, string) {
		if v, ok := s.vcns[l.VcnID]; ok && v.val.DefaultSecurityListID == l.ID {
			return "Vcn", l.VcnID
		}
		if id := first(s.subnets, func(sn *Subnet) bool {
			return slices.Contains(sn.SecurityListIDs, l.ID) && sn.LifecycleState != "TERMINATED"
		}); id != "" {
			return "Subnet", id
		}
		return "", ""
	}, func(id string) { delete(s.securityLists, id) })
}

// normalizeSecurityRules checks security rules and fills in what OCI does.
func normalizeSecurityRules(ingress []IngressSecurityRule, egress []EgressSecurityRule) ([]IngressSecurityRule, []EgressSecurityRule, *oci.Error) {
	if len(ingress) > maxRules || len(egress) > maxRules {
		return nil, nil, oci.LimitExceeded("A security list can have at most %d ingress and %d egress rules.", maxRules, maxRules)
	}
	in := make([]IngressSecurityRule, len(ingress))
	for i, r := range ingress {
		t, err := checkRule(r.Protocol, "source", r.Source, r.SourceType, r.TCPOptions, r.UDPOptions, r.ICMPOptions, r.Description)
		if err != nil {
			return nil, nil, err
		}
		r.SourceType = t
		in[i] = r
	}
	out := make([]EgressSecurityRule, len(egress))
	for i, r := range egress {
		t, err := checkRule(r.Protocol, "destination", r.Destination, r.DestinationType, r.TCPOptions, r.UDPOptions, r.ICMPOptions, r.Description)
		if err != nil {
			return nil, nil, err
		}
		r.DestinationType = t
		out[i] = r
	}
	return in, out, nil
}

func checkRule(protocol, field, cidr, cidrType string, tcp, udp *PortOptions, icmp *ICMPOptions, description string) (string, *oci.Error) {
	if protocol != "all" {
		n, err := strconv.Atoi(protocol)
		if err != nil || n < 0 || n > 255 || strconv.Itoa(n) != protocol {
			return "", oci.InvalidParameter("protocol %q must be all or a protocol number from 0 to 255.", protocol)
		}
	}
	switch cidrType {
	case "", "CIDR_BLOCK":
	case "SERVICE_CIDR_BLOCK", "NETWORK_SECURITY_GROUP":
		return "", oci.InvalidParameter("squall: a %s type of %s is not supported.", field, cidrType)
	default:
		return "", oci.InvalidParameter("Invalid %s type %q.", field, cidrType)
	}
	if p, err := netip.ParsePrefix(cidr); err != nil || !p.Addr().Is4() {
		return "", oci.InvalidParameter("The %s %q is not a valid IPv4 CIDR block.", field, cidr)
	}
	switch {
	case tcp != nil && protocol != "6":
		return "", oci.InvalidParameter("tcpOptions are allowed only with protocol 6 (TCP).")
	case udp != nil && protocol != "17":
		return "", oci.InvalidParameter("udpOptions are allowed only with protocol 17 (UDP).")
	case icmp != nil && protocol != "1":
		return "", oci.InvalidParameter("icmpOptions are allowed only with protocol 1 (ICMP).")
	case len(description) > 255:
		return "", oci.InvalidParameter("A rule's description can be at most 255 characters.")
	}
	for _, o := range []*PortOptions{tcp, udp} {
		if o == nil {
			continue
		}
		for _, pr := range []*PortRange{o.DestinationPortRange, o.SourcePortRange} {
			if pr != nil && (pr.Min < 1 || pr.Max > 65535 || pr.Min > pr.Max) {
				return "", oci.InvalidParameter("The port range %d-%d must lie in 1-65535 with min at most max.", pr.Min, pr.Max)
			}
		}
	}
	if icmp != nil && (icmp.Type < 0 || icmp.Type > 255 || (icmp.Code != nil && (*icmp.Code < 0 || *icmp.Code > 255))) {
		return "", oci.InvalidParameter("ICMP type and code must be from 0 to 255.")
	}
	return "CIDR_BLOCK", nil
}
