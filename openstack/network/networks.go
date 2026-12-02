package network

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"net/netip"
	"slices"

	osapi "github.com/parallelworks/squall/internal/openstack"
)

var (
	networkListing = listing{"networks", "Network", []string{
		"id", "name", "description", "status", "project_id", "tenant_id", "shared", "admin_state_up", "router:external", "mtu",
	}}
	subnetListing = listing{"subnets", "Subnet", []string{
		"id", "name", "description", "network_id", "project_id", "tenant_id", "cidr", "gateway_ip", "ip_version", "enable_dhcp",
	}}
)

// canSee reports whether project can see n.
func (n *Network) canSee(project string) bool {
	return n.ProjectID == project || n.Shared || n.External
}

// canUse reports whether project can make ports on n.
func (n *Network) canUse(project string) bool {
	return n.ProjectID == project || n.Shared
}

// subnetVisible reports whether project can see sn. The caller holds s.mu.
func (s *Server) subnetVisible(sn *Subnet, project string) bool {
	return sn.ProjectID == project || s.networks[sn.NetworkID].Shared
}

// owner returns the project a create acts in: the one it names, or the
// caller's.
func owner(c *call, projectID, tenantID *string) (string, *apiError) {
	p, t := deref(projectID), deref(tenantID)
	if p != "" && t != "" && p != t {
		return "", invalidInput("'project_id' and 'tenant_id' do not match")
	}
	return cmp.Or(p, t, c.project), nil
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func (s *Server) createNetwork(c *call) (int, any, *apiError) {
	attrs, err := body(c.r, "network", "name", "description", "admin_state_up", "shared", "router:external",
		"tenant_id", "project_id", "mtu", "port_security_enabled", "availability_zone_hints")
	if err != nil {
		return 0, nil, err
	}
	var req struct {
		Name                  *string  `json:"name"`
		Description           *string  `json:"description"`
		AdminStateUp          *bool    `json:"admin_state_up"`
		Shared                *bool    `json:"shared"`
		External              *bool    `json:"router:external"`
		TenantID              *string  `json:"tenant_id"`
		ProjectID             *string  `json:"project_id"`
		MTU                   *int     `json:"mtu"`
		PortSecurityEnabled   *bool    `json:"port_security_enabled"`
		AvailabilityZoneHints []string `json:"availability_zone_hints"`
	}
	if err := decode(attrs, &req); err != nil {
		return 0, nil, err
	}
	var extra []string
	if deref(req.Shared) {
		extra = append(extra, "create_network:shared")
	}
	if req.External != nil {
		extra = append(extra, "create_network:router:external")
	}
	if missing := s.allowed(c, "networks", extra...); missing != nil {
		return 0, nil, policyDenied(missing)
	}
	project, err := owner(c, req.ProjectID, req.TenantID)
	if err != nil {
		return 0, nil, err
	}
	for attr, v := range map[string]string{"name": deref(req.Name), "description": deref(req.Description)} {
		if err := checkLen(attr, v); err != nil {
			return 0, nil, err
		}
	}
	mtu := 1500
	if req.MTU != nil {
		if *req.MTU < 68 || *req.MTU > 9000 {
			return 0, nil, invalidInput("Requested MTU is too big, maximum is 9000.")
		}
		mtu = *req.MTU
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkQuota("network", project); err != nil {
		return 0, nil, err
	}
	now := s.stamp()
	n := &Network{
		ID: s.newID(kindNetwork), Name: deref(req.Name), Description: deref(req.Description), ProjectID: project,
		AdminStateUp: req.AdminStateUp == nil || *req.AdminStateUp, Shared: deref(req.Shared), External: deref(req.External),
		PortSecurityEnabled: req.PortSecurityEnabled == nil || *req.PortSecurityEnabled,
		Status:              "ACTIVE", MTU: mtu, AvailabilityZoneHints: slices.Clone(req.AvailabilityZoneHints),
		RevisionNumber: 1, CreatedAt: now, UpdatedAt: now,
	}
	s.networks[n.ID] = n
	return http.StatusCreated, map[string]any{"network": n.clone()}, nil
}

func (s *Server) getNetwork(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.networks[id]
	if !ok || !n.canSee(c.project) || s.allowed(c, "networks/"+id) != nil {
		return 0, nil, notFound("Network", id)
	}
	return http.StatusOK, map[string]any{"network": n.clone()}, nil
}

func (s *Server) listNetworks(c *call) (int, any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []json.Marshaler
	for _, id := range slices.Sorted(maps.Keys(s.networks)) {
		if n := s.networks[id]; n.canSee(c.project) {
			items = append(items, n.clone())
		}
	}
	return s.list(c, networkListing, items, nil)
}

func (s *Server) deleteNetwork(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.networks[id]
	if !ok || !n.canSee(c.project) {
		return 0, nil, notFound("Network", id)
	}
	if missing := s.allowed(c, "networks/"+id); missing != nil {
		return 0, nil, policyDenied(missing)
	}
	inUse := false
	for _, p := range s.ports {
		inUse = inUse || p.NetworkID == id
	}
	for _, f := range s.floatingIPs {
		inUse = inUse || f.FloatingNetworkID == id
	}
	if inUse {
		return 0, nil, conflict("NetworkInUse", "Unable to complete operation on network %s. There are one or more ports still in use on the network.", id)
	}
	for _, sn := range n.Subnets {
		delete(s.subnets, sn)
		delete(s.used, sn)
	}
	delete(s.networks, id)
	return http.StatusNoContent, nil, nil
}

func (s *Server) createSubnet(c *call) (int, any, *apiError) {
	attrs, err := body(c.r, "subnet", "network_id", "cidr", "name", "description", "ip_version", "gateway_ip",
		"enable_dhcp", "allocation_pools", "dns_nameservers", "host_routes", "tenant_id", "project_id",
		"subnetpool_id", "prefixlen", "ipv6_address_mode", "ipv6_ra_mode")
	if err != nil {
		return 0, nil, err
	}
	for _, attr := range []string{"subnetpool_id", "prefixlen", "ipv6_address_mode", "ipv6_ra_mode"} {
		if raw, ok := attrs[attr]; ok && string(raw) != "null" {
			return 0, nil, badRequest("squall: %s is not supported", attr)
		}
	}
	var req struct {
		NetworkID       *string          `json:"network_id"`
		CIDR            *string          `json:"cidr"`
		Name            *string          `json:"name"`
		Description     *string          `json:"description"`
		IPVersion       *int             `json:"ip_version"`
		GatewayIP       *string          `json:"gateway_ip"`
		EnableDHCP      *bool            `json:"enable_dhcp"`
		AllocationPools []AllocationPool `json:"allocation_pools"`
		DNSNameservers  []netip.Addr     `json:"dns_nameservers"`
		HostRoutes      []HostRoute      `json:"host_routes"`
		TenantID        *string          `json:"tenant_id"`
		ProjectID       *string          `json:"project_id"`
		SubnetpoolID    any              `json:"subnetpool_id"`
		Prefixlen       any              `json:"prefixlen"`
		IPv6AddressMode any              `json:"ipv6_address_mode"`
		IPv6RAMode      any              `json:"ipv6_ra_mode"`
	}
	if err := decode(attrs, &req); err != nil {
		return 0, nil, err
	}
	if missing := s.allowed(c, "subnets"); missing != nil {
		return 0, nil, policyDenied(missing)
	}
	if req.NetworkID == nil {
		return 0, nil, badRequest("Failed to parse request. Required attribute 'network_id' not specified")
	}
	if req.CIDR == nil {
		return 0, nil, badRequest("Bad subnets request: a subnetpool must be specified in the absence of a cidr.")
	}
	if v := deref(req.IPVersion); v == 6 {
		return 0, nil, badRequest("squall: IPv6 subnets are not supported")
	} else if v != 0 && v != 4 {
		return 0, nil, badRequest("Invalid input for ip_version. Reason: %d is not in [4, 6].", v)
	}
	project, err := owner(c, req.ProjectID, req.TenantID)
	if err != nil {
		return 0, nil, err
	}
	for attr, v := range map[string]string{"name": deref(req.Name), "description": deref(req.Description)} {
		if err := checkLen(attr, v); err != nil {
			return 0, nil, err
		}
	}
	cidr, perr := netip.ParsePrefix(*req.CIDR)
	if perr != nil || !cidr.Addr().Is4() {
		return 0, nil, badRequest("Invalid input for cidr. Reason: '%s' is not a valid IP subnet.", *req.CIDR)
	}
	if cidr != cidr.Masked() {
		return 0, nil, badRequest("Invalid input for cidr. Reason: '%s' isn't a recommended CIDR, '%s' is recommended.", *req.CIDR, cidr.Masked())
	}
	if cidr.Bits() > 30 {
		return 0, nil, badRequest("squall: a subnet needs a prefix of at most /30")
	}
	first, last := hostRange(cidr)
	gateway := first
	if raw, ok := attrs["gateway_ip"]; ok {
		gateway = netip.Addr{}
		if string(raw) != "null" {
			if gateway, perr = netip.ParseAddr(*req.GatewayIP); perr != nil || !gateway.Is4() {
				return 0, nil, badRequest("Invalid input for gateway_ip. Reason: '%s' is not a valid IP address.", *req.GatewayIP)
			}
			if gateway == cidr.Addr() || gateway == last.Next() {
				return 0, nil, badRequest("Bad subnets request: Gateway is not valid on subnet.")
			}
		}
	}
	pools := req.AllocationPools
	if pools == nil {
		pools = defaultPools(first, last, gateway)
	}
	if err := checkPools(cidr, pools, gateway); err != nil {
		return 0, nil, err
	}
	for i, dns := range req.DNSNameservers {
		if slices.Contains(req.DNSNameservers[:i], dns) {
			return 0, nil, badRequest("Invalid input for dns_nameservers. Reason: Duplicate nameserver '%s'.", dns)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.networks[*req.NetworkID]
	if !ok || !n.canSee(c.project) {
		return 0, nil, notFound("Network", *req.NetworkID)
	}
	for _, id := range n.Subnets {
		if s.subnets[id].CIDR.Overlaps(cidr) {
			return 0, nil, invalidInput("Requested subnet with cidr: %s for network: %s overlaps with another subnet.", cidr, n.ID)
		}
	}
	if err := s.checkQuota("subnet", project); err != nil {
		return 0, nil, err
	}
	now := s.stamp()
	sn := &Subnet{
		ID: s.newID(kindSubnet), Name: deref(req.Name), Description: deref(req.Description), NetworkID: n.ID, ProjectID: project,
		CIDR: cidr, GatewayIP: gateway, AllocationPools: slices.Clone(pools),
		DNSNameservers: slices.Clone(req.DNSNameservers), HostRoutes: slices.Clone(req.HostRoutes),
		EnableDHCP: req.EnableDHCP == nil || *req.EnableDHCP, RevisionNumber: 1, CreatedAt: now, UpdatedAt: now,
	}
	s.subnets[sn.ID] = sn
	s.used[sn.ID] = map[netip.Addr]string{}
	n.Subnets = append(n.Subnets, sn.ID)
	n.RevisionNumber++
	n.UpdatedAt = now
	return http.StatusCreated, map[string]any{"subnet": sn.clone()}, nil
}

// hostRange returns the first and last addresses of p a host may hold.
func hostRange(p netip.Prefix) (first, last netip.Addr) {
	a := p.Addr().As4()
	n := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	broadcast := n | (1<<(32-p.Bits()) - 1)
	return p.Addr().Next(), osapi.Addr4(broadcast - 1)
}

// defaultPools are the addresses from first to last but gateway.
func defaultPools(first, last, gateway netip.Addr) []AllocationPool {
	if !gateway.IsValid() || gateway.Less(first) || last.Less(gateway) {
		return []AllocationPool{{first, last}}
	}
	var pools []AllocationPool
	if first.Less(gateway) {
		pools = append(pools, AllocationPool{first, gateway.Prev()})
	}
	if gateway.Less(last) {
		pools = append(pools, AllocationPool{gateway.Next(), last})
	}
	return pools
}

func checkPools(cidr netip.Prefix, pools []AllocationPool, gateway netip.Addr) *apiError {
	first, last := hostRange(cidr)
	for i, p := range pools {
		if !p.Start.Is4() || !p.End.Is4() || p.End.Less(p.Start) {
			return badRequest("The allocation pool %s is not valid.", p)
		}
		if p.Start.Less(first) || last.Less(p.End) {
			return badRequest("The allocation pool %s spans beyond the subnet cidr %s.", p, cidr)
		}
		for _, q := range pools[:i] {
			if !p.End.Less(q.Start) && !q.End.Less(p.Start) {
				return badRequest("Found overlapping allocation pools: %s %s for subnet %s.", q, p, cidr)
			}
		}
		if gateway.IsValid() && !gateway.Less(p.Start) && !p.End.Less(gateway) {
			return conflict("GatewayConflictWithAllocationPools", "Gateway ip %s conflicts with allocation pool %s.", gateway, p)
		}
	}
	return nil
}

func (s *Server) getSubnet(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	sn, ok := s.subnets[id]
	if !ok || !s.subnetVisible(sn, c.project) || s.allowed(c, "subnets/"+id) != nil {
		return 0, nil, notFound("Subnet", id)
	}
	return http.StatusOK, map[string]any{"subnet": sn.clone()}, nil
}

func (s *Server) listSubnets(c *call) (int, any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []json.Marshaler
	for _, id := range slices.Sorted(maps.Keys(s.subnets)) {
		if sn := s.subnets[id]; s.subnetVisible(sn, c.project) {
			items = append(items, sn.clone())
		}
	}
	return s.list(c, subnetListing, items, nil)
}

func (s *Server) deleteSubnet(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	sn, ok := s.subnets[id]
	if !ok || !s.subnetVisible(sn, c.project) {
		return 0, nil, notFound("Subnet", id)
	}
	if missing := s.allowed(c, "subnets/"+id); missing != nil {
		return 0, nil, policyDenied(missing)
	}
	if len(s.used[id]) > 0 {
		return 0, nil, conflict("SubnetInUse", "Unable to complete operation on subnet %s: One or more ports have an IP allocation from this subnet.", id)
	}
	n := s.networks[sn.NetworkID]
	n.Subnets = slices.DeleteFunc(n.Subnets, func(v string) bool { return v == id })
	n.RevisionNumber++
	n.UpdatedAt = s.stamp()
	delete(s.subnets, id)
	delete(s.used, id)
	return http.StatusNoContent, nil, nil
}

// allocate takes addr for holder on sn, or the lowest free address in its
// pools when addr is the zero Addr. The caller holds s.mu.
func (s *Server) allocate(sn *Subnet, addr netip.Addr, holder string) (netip.Addr, *apiError) {
	used := s.used[sn.ID]
	if addr.IsValid() {
		first, last := hostRange(sn.CIDR)
		if !sn.CIDR.Contains(addr) || addr.Less(first) || last.Less(addr) {
			return netip.Addr{}, badRequest("IP address %s is not a valid IP for the specified subnet.", addr)
		}
		if _, taken := used[addr]; taken || addr == sn.GatewayIP {
			return netip.Addr{}, conflict("IpAddressAlreadyAllocated", "IP address %s already allocated in subnet %s", addr, sn.ID)
		}
		used[addr] = holder
		return addr, nil
	}
	for _, p := range sn.AllocationPools {
		for a := p.Start; !p.End.Less(a); a = a.Next() {
			if _, taken := used[a]; !taken {
				used[a] = holder
				return a, nil
			}
		}
	}
	return netip.Addr{}, conflict("IpAddressGenerationFailure", "No more IP addresses available on network %s.", sn.NetworkID)
}

// release frees addr on subnet. The caller holds s.mu.
func (s *Server) release(subnet string, addr netip.Addr) {
	delete(s.used[subnet], addr)
}

// Networks returns every network, ordered by ID.
func (s *Server) Networks() []Network {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Network, 0, len(s.networks))
	for _, id := range slices.Sorted(maps.Keys(s.networks)) {
		out = append(out, s.networks[id].clone())
	}
	return out
}

// Subnets returns every subnet, ordered by ID.
func (s *Server) Subnets() []Subnet {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Subnet, 0, len(s.subnets))
	for _, id := range slices.Sorted(maps.Keys(s.subnets)) {
		out = append(out, s.subnets[id].clone())
	}
	return out
}

// LookupNetwork returns the network id.
func (s *Server) LookupNetwork(id string) (Network, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.networks[id]
	if !ok {
		return Network{}, false
	}
	return n.clone(), true
}
