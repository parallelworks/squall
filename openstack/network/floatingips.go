package network

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/netip"
	"slices"
)

var floatingIPListing = listing{"floatingips", "FloatingIP", []string{
	"id", "description", "floating_network_id", "floating_ip_address", "port_id", "fixed_ip_address", "router_id",
	"status", "project_id", "tenant_id",
}}

func fixedIPWithoutPort() *apiError {
	return badRequest("Bad floatingip request: fixed_ip_address cannot be specified without a port_id.")
}

func (s *Server) createFloatingIP(c *call) (int, any, *apiError) {
	attrs, err := body(c.r, "floatingip", "floating_network_id", "floating_ip_address", "subnet_id", "port_id",
		"fixed_ip_address", "description", "tenant_id", "project_id")
	if err != nil {
		return 0, nil, err
	}
	var req struct {
		FloatingNetworkID *string `json:"floating_network_id"`
		FloatingIPAddress *string `json:"floating_ip_address"`
		SubnetID          *string `json:"subnet_id"`
		PortID            *string `json:"port_id"`
		FixedIPAddress    *string `json:"fixed_ip_address"`
		Description       *string `json:"description"`
		TenantID          *string `json:"tenant_id"`
		ProjectID         *string `json:"project_id"`
	}
	if err := decode(attrs, &req); err != nil {
		return 0, nil, err
	}
	var extra []string
	if req.FloatingIPAddress != nil {
		extra = append(extra, "create_floatingip:floating_ip_address")
	}
	if missing := s.allowed(c, "floatingips", extra...); missing != nil {
		return 0, nil, policyDenied(missing)
	}
	if req.FloatingNetworkID == nil {
		return 0, nil, badRequest("Failed to parse request. Required attribute 'floating_network_id' not specified")
	}
	if deref(req.FixedIPAddress) != "" && deref(req.PortID) == "" {
		return 0, nil, fixedIPWithoutPort()
	}
	project, err := owner(c, req.ProjectID, req.TenantID)
	if err != nil {
		return 0, nil, err
	}
	if err := checkLen("description", deref(req.Description)); err != nil {
		return 0, nil, err
	}
	var want netip.Addr
	if v := deref(req.FloatingIPAddress); v != "" {
		var perr error
		if want, perr = netip.ParseAddr(v); perr != nil {
			return 0, nil, badRequest("Invalid input for floating_ip_address. Reason: '%s' is not a valid IP address.", v)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.networks[*req.FloatingNetworkID]
	if !ok || !n.canSee(c.project) {
		return 0, nil, notFound("Network", *req.FloatingNetworkID)
	}
	if !n.External {
		return 0, nil, badRequest("Bad floatingip request: Network %s is not a valid external network.", n.ID)
	}
	if len(n.Subnets) == 0 {
		return 0, nil, badRequest("Bad floatingip request: Network %s does not contain any IPv4 subnet.", n.ID)
	}
	f := &FloatingIP{ID: s.newID(kindFloatingIP), FloatingNetworkID: n.ID, ProjectID: project, Description: deref(req.Description), Status: "DOWN"}
	if err := s.checkQuota("floatingip", project); err != nil {
		return 0, nil, err
	}
	subnets := n.Subnets
	if id := deref(req.SubnetID); id != "" {
		if !slices.Contains(n.Subnets, id) {
			return 0, nil, badRequest("Bad floatingip request: Subnet %s is not on network %s.", id, n.ID)
		}
		subnets = []string{id}
	}
	if want.IsValid() {
		subnets = slices.DeleteFunc(slices.Clone(subnets), func(id string) bool { return !s.subnets[id].CIDR.Contains(want) })
		if len(subnets) == 0 {
			return 0, nil, badRequest("IP address %s is not a valid IP for any of the subnets on the specified network.", want)
		}
	}
	for _, id := range subnets {
		addr, aerr := s.allocate(s.subnets[id], want, f.ID)
		if aerr == nil {
			f.FloatingIPAddress, f.SubnetID = addr, id
			break
		}
		err = aerr
	}
	if !f.FloatingIPAddress.IsValid() {
		return 0, nil, err
	}
	if id := deref(req.PortID); id != "" {
		port, fixed, err := s.associable(c.project, f, id, deref(req.FixedIPAddress))
		if err != nil {
			s.release(f.SubnetID, f.FloatingIPAddress)
			return 0, nil, err
		}
		f.PortID, f.FixedIPAddress, f.Status = port.ID, fixed, "ACTIVE"
	}
	now := s.stamp()
	f.RevisionNumber, f.CreatedAt, f.UpdatedAt = 1, now, now
	s.floatingIPs[f.ID] = f
	return http.StatusCreated, map[string]any{"floatingip": *f}, nil
}

// associable checks that f may be associated with the port id at fixedIP, or
// at its only IPv4 address when fixedIP is empty, and returns the port and
// address. The caller holds s.mu.
func (s *Server) associable(project string, f *FloatingIP, id, fixedIP string) (*Port, netip.Addr, *apiError) {
	p, ok := s.ports[id]
	if !ok || p.ProjectID != project {
		return nil, netip.Addr{}, notFound("Port", id)
	}
	var fixed netip.Addr
	switch {
	case fixedIP != "":
		var err error
		if fixed, err = netip.ParseAddr(fixedIP); err != nil {
			return nil, fixed, badRequest("Invalid input for fixed_ip_address. Reason: '%s' is not a valid IP address.", fixedIP)
		}
		if !slices.ContainsFunc(p.FixedIPs, func(ip FixedIP) bool { return ip.IPAddress == fixed }) {
			return nil, fixed, badRequest("Bad floatingip request: Port %s does not have fixed ip %s.", id, fixed)
		}
	case len(p.FixedIPs) == 0:
		return nil, fixed, badRequest("Bad floatingip request: Port %s does not have any IPv4 address.", id)
	case len(p.FixedIPs) > 1:
		return nil, fixed, badRequest("Bad floatingip request: Port %s has multiple fixed IPv4 addresses. Must provide a specific IPv4 address when assigning a floating IP.", id)
	default:
		fixed = p.FixedIPs[0].IPAddress
	}
	for _, other := range s.floatingIPs {
		if other.ID != f.ID && other.PortID == id && other.FixedIPAddress == fixed && other.FloatingNetworkID == f.FloatingNetworkID {
			return nil, fixed, conflict("FloatingIPPortAlreadyAssociated",
				"Cannot associate floating IP %s (%s) with port %s using fixed IP %s, as that fixed IP already has a floating IP on external network %s.",
				f.FloatingIPAddress, f.ID, id, fixed, f.FloatingNetworkID)
		}
	}
	return p, fixed, nil
}

func (s *Server) getFloatingIP(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.floatingIPs[id]
	if !ok || f.ProjectID != c.project || s.allowed(c, "floatingips/"+id) != nil {
		return 0, nil, notFound("FloatingIP", id)
	}
	return http.StatusOK, map[string]any{"floatingip": *f}, nil
}

func (s *Server) listFloatingIPs(c *call) (int, any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []json.Marshaler
	for _, id := range slices.Sorted(maps.Keys(s.floatingIPs)) {
		if f := s.floatingIPs[id]; f.ProjectID == c.project {
			items = append(items, *f)
		}
	}
	return s.list(c, floatingIPListing, items, nil)
}

func (s *Server) updateFloatingIP(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	attrs, err := body(c.r, "floatingip", "port_id", "fixed_ip_address", "description")
	if err != nil {
		return 0, nil, err
	}
	var req struct {
		PortID         *string `json:"port_id"`
		FixedIPAddress *string `json:"fixed_ip_address"`
		Description    *string `json:"description"`
	}
	if err := decode(attrs, &req); err != nil {
		return 0, nil, err
	}
	if err := checkLen("description", deref(req.Description)); err != nil {
		return 0, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.floatingIPs[id]
	if !ok || f.ProjectID != c.project {
		return 0, nil, notFound("FloatingIP", id)
	}
	if missing := s.allowed(c, "floatingips/"+id); missing != nil {
		return 0, nil, policyDenied(missing)
	}
	if deref(req.FixedIPAddress) != "" && deref(req.PortID) == "" {
		return 0, nil, fixedIPWithoutPort()
	}
	if _, ok := attrs["port_id"]; ok {
		if portID := deref(req.PortID); portID == "" {
			s.disassociate(f)
		} else {
			p, fixed, err := s.associable(c.project, f, portID, deref(req.FixedIPAddress))
			if err != nil {
				return 0, nil, err
			}
			f.PortID, f.FixedIPAddress, f.Status = p.ID, fixed, "ACTIVE"
		}
	}
	if req.Description != nil {
		f.Description = *req.Description
	}
	f.RevisionNumber++
	f.UpdatedAt = s.stamp()
	return http.StatusOK, map[string]any{"floatingip": *f}, nil
}

// disassociate unbinds f from its port. The caller holds s.mu.
func (s *Server) disassociate(f *FloatingIP) {
	f.PortID, f.FixedIPAddress, f.Status = "", netip.Addr{}, "DOWN"
	f.RevisionNumber++
	f.UpdatedAt = s.stamp()
}

func (s *Server) deleteFloatingIP(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.floatingIPs[id]
	if !ok || f.ProjectID != c.project {
		return 0, nil, notFound("FloatingIP", id)
	}
	if missing := s.allowed(c, "floatingips/"+id); missing != nil {
		return 0, nil, policyDenied(missing)
	}
	s.release(f.SubnetID, f.FloatingIPAddress)
	delete(s.floatingIPs, id)
	return http.StatusNoContent, nil, nil
}

// FloatingIPs returns every floating IP, ordered by ID.
func (s *Server) FloatingIPs() []FloatingIP {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]FloatingIP, 0, len(s.floatingIPs))
	for _, id := range slices.Sorted(maps.Keys(s.floatingIPs)) {
		out = append(out, *s.floatingIPs[id])
	}
	return out
}
