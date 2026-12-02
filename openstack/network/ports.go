package network

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	osapi "github.com/parallelworks/squall/internal/openstack"
)

var portListing = listing{"ports", "Port", []string{
	"id", "name", "description", "network_id", "project_id", "tenant_id", "device_id", "device_owner",
	"mac_address", "status", "admin_state_up",
}}

func (s *Server) createPort(c *call) (int, any, *apiError) {
	attrs, err := body(c.r, "port", "network_id", "name", "description", "admin_state_up", "mac_address", "fixed_ips",
		"device_id", "device_owner", "security_groups", "allowed_address_pairs", "tenant_id", "project_id")
	if err != nil {
		return 0, nil, err
	}
	var req struct {
		NetworkID           *string        `json:"network_id"`
		Name                *string        `json:"name"`
		Description         *string        `json:"description"`
		AdminStateUp        *bool          `json:"admin_state_up"`
		MACAddress          *string        `json:"mac_address"`
		FixedIPs            *[]fixedIPOpts `json:"fixed_ips"`
		DeviceID            *string        `json:"device_id"`
		DeviceOwner         *string        `json:"device_owner"`
		SecurityGroups      []string       `json:"security_groups"`
		AllowedAddressPairs []AddressPair  `json:"allowed_address_pairs"`
		TenantID            *string        `json:"tenant_id"`
		ProjectID           *string        `json:"project_id"`
	}
	if err := decode(attrs, &req); err != nil {
		return 0, nil, err
	}
	var extra []string
	if req.FixedIPs != nil {
		extra = append(extra, "create_port:fixed_ips")
	}
	if req.MACAddress != nil {
		extra = append(extra, "create_port:mac_address")
	}
	if req.DeviceOwner != nil {
		extra = append(extra, "create_port:device_owner")
	}
	if req.AllowedAddressPairs != nil {
		extra = append(extra, "create_port:allowed_address_pairs")
	}
	if missing := s.allowed(c, "ports", extra...); missing != nil {
		return 0, nil, policyDenied(missing)
	}
	if len(req.SecurityGroups) > 0 {
		return 0, nil, badRequest("squall: security groups are not supported")
	}
	if req.NetworkID == nil {
		return 0, nil, badRequest("Failed to parse request. Required attribute 'network_id' not specified")
	}
	project, err := owner(c, req.ProjectID, req.TenantID)
	if err != nil {
		return 0, nil, err
	}
	for attr, v := range map[string]string{"name": deref(req.Name), "description": deref(req.Description), "device_id": deref(req.DeviceID), "device_owner": deref(req.DeviceOwner)} {
		if err := checkLen(attr, v); err != nil {
			return 0, nil, err
		}
	}
	for _, pair := range req.AllowedAddressPairs {
		if _, err := netip.ParsePrefix(pair.IPAddress); err != nil {
			if _, err := netip.ParseAddr(pair.IPAddress); err != nil {
				return 0, nil, badRequest("Invalid input for allowed_address_pairs. Reason: '%s' is not a valid IP address.", pair.IPAddress)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.networks[*req.NetworkID]
	if !ok || !n.canUse(c.project) {
		return 0, nil, notFound("Network", *req.NetworkID)
	}
	if err := s.checkQuota("port", project); err != nil {
		return 0, nil, err
	}
	var fixed []fixedIPOpts
	if req.FixedIPs != nil {
		fixed = *req.FixedIPs
	}
	p, err := s.newPort(n, project, deref(req.MACAddress), fixed, req.FixedIPs == nil)
	if err != nil {
		return 0, nil, err
	}
	p.Name, p.Description = deref(req.Name), deref(req.Description)
	p.AdminStateUp = req.AdminStateUp == nil || *req.AdminStateUp
	p.DeviceID, p.DeviceOwner = deref(req.DeviceID), deref(req.DeviceOwner)
	p.AllowedAddressPairs = slices.Clone(req.AllowedAddressPairs)
	for i := range p.AllowedAddressPairs {
		if p.AllowedAddressPairs[i].MACAddress == "" {
			p.AllowedAddressPairs[i].MACAddress = p.MACAddress
		}
	}
	s.ports[p.ID] = p
	return http.StatusCreated, map[string]any{"port": p.clone()}, nil
}

type fixedIPOpts struct {
	SubnetID  string `json:"subnet_id"`
	IPAddress string `json:"ip_address"`
}

// newPort makes a port on n with the addresses fixed asks for, or one from
// the first subnet with a free address when auto is true, and takes them.
// The caller holds s.mu and adds the port to s.ports.
func (s *Server) newPort(n *Network, project, mac string, fixed []fixedIPOpts, auto bool) (*Port, *apiError) {
	if mac != "" {
		hw, err := net.ParseMAC(mac)
		if err != nil || len(hw) != 6 {
			return nil, badRequest("Invalid input for mac_address. Reason: '%s' is not a valid MAC address.", mac)
		}
		mac = hw.String()
		for _, p := range s.ports {
			if p.NetworkID == n.ID && p.MACAddress == mac {
				return nil, conflict("MacAddressInUse", "Unable to complete operation for network %s. The mac address %s is in use.", n.ID, mac)
			}
		}
	} else {
		s.macs++
		mac = osapi.MAC(s.macs)
	}
	now := s.stamp()
	p := &Port{
		ID: s.newID(kindPort), NetworkID: n.ID, ProjectID: project, MACAddress: mac, AdminStateUp: true,
		Status: "DOWN", RevisionNumber: 1, CreatedAt: now, UpdatedAt: now,
	}
	var taken []FixedIP
	undo := func() {
		for _, f := range taken {
			s.release(f.SubnetID, f.IPAddress)
		}
	}
	for _, f := range fixed {
		sn, addr, err := s.fixedIPSubnet(n, f)
		if err != nil {
			undo()
			return nil, err
		}
		a, err := s.allocate(sn, addr, p.ID)
		if err != nil {
			undo()
			return nil, err
		}
		taken = append(taken, FixedIP{SubnetID: sn.ID, IPAddress: a})
	}
	if auto && len(n.Subnets) > 0 {
		var err *apiError
		for _, id := range n.Subnets {
			var a netip.Addr
			if a, err = s.allocate(s.subnets[id], netip.Addr{}, p.ID); err == nil {
				taken = append(taken, FixedIP{SubnetID: id, IPAddress: a})
				break
			}
		}
		if err != nil {
			return nil, err
		}
	}
	p.FixedIPs = taken
	return p, nil
}

// fixedIPSubnet resolves the subnet a fixed_ips entry names, by ID or by the
// address it asks for. The caller holds s.mu.
func (s *Server) fixedIPSubnet(n *Network, f fixedIPOpts) (*Subnet, netip.Addr, *apiError) {
	var addr netip.Addr
	if f.IPAddress != "" {
		var err error
		if addr, err = netip.ParseAddr(f.IPAddress); err != nil {
			return nil, addr, badRequest("Invalid input for fixed_ips. Reason: '%s' is not a valid IP address.", f.IPAddress)
		}
	}
	if f.SubnetID != "" {
		sn, ok := s.subnets[f.SubnetID]
		if !ok || sn.NetworkID != n.ID {
			return nil, addr, badRequest("Invalid input for operation: Failed to create port on network %s, because fixed_ips included invalid subnet %s.", n.ID, f.SubnetID)
		}
		return sn, addr, nil
	}
	if !addr.IsValid() {
		return nil, addr, badRequest("Invalid input for fixed_ips. Reason: each entry needs a subnet_id or an ip_address.")
	}
	for _, id := range n.Subnets {
		if s.subnets[id].CIDR.Contains(addr) {
			return s.subnets[id], addr, nil
		}
	}
	return nil, addr, badRequest("IP address %s is not a valid IP for any of the subnets on the specified network.", addr)
}

func (s *Server) getPort(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.ports[id]
	if !ok || p.ProjectID != c.project || s.allowed(c, "ports/"+id) != nil {
		return 0, nil, notFound("Port", id)
	}
	return http.StatusOK, map[string]any{"port": p.clone()}, nil
}

func (s *Server) listPorts(c *call) (int, any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []json.Marshaler
	for _, id := range slices.Sorted(maps.Keys(s.ports)) {
		if p := s.ports[id]; p.ProjectID == c.project {
			items = append(items, p.clone())
		}
	}
	return s.list(c, portListing, items, func(item json.Marshaler, want map[string][]string) bool {
		for _, f := range item.(Port).FixedIPs {
			if fixedIPMatches(f, want) {
				return true
			}
		}
		return false
	})
}

func fixedIPMatches(f FixedIP, want map[string][]string) bool {
	if v, ok := want["ip_address"]; ok && !slices.Contains(v, f.IPAddress.String()) {
		return false
	}
	if v, ok := want["subnet_id"]; ok && !slices.Contains(v, f.SubnetID) {
		return false
	}
	if v, ok := want["ip_address_substr"]; ok && !slices.ContainsFunc(v, func(sub string) bool { return strings.Contains(f.IPAddress.String(), sub) }) {
		return false
	}
	return true
}

func (s *Server) deletePort(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.ports[id]
	if !ok || p.ProjectID != c.project {
		return 0, nil, notFound("Port", id)
	}
	if missing := s.allowed(c, "ports/"+id); missing != nil {
		return 0, nil, policyDenied(missing)
	}
	s.removePort(p)
	return http.StatusNoContent, nil, nil
}

// removePort deletes p, freeing its addresses and disassociating its
// floating IPs. The caller holds s.mu.
func (s *Server) removePort(p *Port) {
	for _, f := range p.FixedIPs {
		s.release(f.SubnetID, f.IPAddress)
	}
	for _, f := range s.floatingIPs {
		if f.PortID == p.ID {
			s.disassociate(f)
		}
	}
	delete(s.ports, p.ID)
}

// Ports returns every port, ordered by ID.
func (s *Server) Ports() []Port {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Port, 0, len(s.ports))
	for _, id := range slices.Sorted(maps.Keys(s.ports)) {
		out = append(out, s.ports[id].clone())
	}
	return out
}

// Errors [Server.Attach] and [Server.CheckAttachment] wrap.
var (
	// ErrNetworkNotFound is a network the project cannot attach to.
	ErrNetworkNotFound = errors.New("network not found")
	// ErrNoSubnet is a network with no subnet to take an address from.
	ErrNoSubnet = errors.New("network has no subnet")
	// ErrPortNotFound is a port the project does not hold.
	ErrPortNotFound = errors.New("port not found")
	// ErrPortInUse is a port already bound to a device.
	ErrPortInUse = errors.New("port in use")
	// ErrAddressInUse is a fixed address another port holds.
	ErrAddressInUse = errors.New("address in use")
	// ErrAddressInvalid is a fixed address on none of the network's subnets.
	ErrAddressInvalid = errors.New("address not on the network")
	// ErrNoFreeAddress is a network whose subnets have no free address.
	ErrNoFreeAddress = errors.New("no free address")
	// ErrPortQuota is a project at its port quota.
	ErrPortQuota = errors.New("port quota exceeded")
)

// Attachment asks for a port that binds a device, such as a compute server,
// to a network.
type Attachment struct {
	Project string
	// NetworkID names the network to make a port on, when PortID is empty.
	NetworkID string
	// PortID names an existing port of the project's to bind.
	PortID string
	// FixedIP, when valid, is the address a new port takes.
	FixedIP     netip.Addr
	DeviceID    string
	DeviceOwner string
}

// CheckAttachment returns the error [Server.Attach] would fail a with, or nil,
// without making or binding a port, as Nova checks a request before it
// builds a server. It does not check for free addresses.
func (s *Server) CheckAttachment(a Attachment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.checkAttachment(a)
	return err
}

// checkAttachment resolves a's network. The caller holds s.mu.
func (s *Server) checkAttachment(a Attachment) (*Network, error) {
	if a.PortID != "" {
		p, ok := s.ports[a.PortID]
		if !ok || p.ProjectID != a.Project {
			return nil, fmt.Errorf("%w: %s", ErrPortNotFound, a.PortID)
		}
		if p.DeviceID != "" {
			return nil, fmt.Errorf("%w: %s", ErrPortInUse, a.PortID)
		}
		return s.networks[p.NetworkID], nil
	}
	n, ok := s.networks[a.NetworkID]
	if !ok || !n.canUse(a.Project) {
		return nil, fmt.Errorf("%w: %s", ErrNetworkNotFound, a.NetworkID)
	}
	if len(n.Subnets) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNoSubnet, a.NetworkID)
	}
	if a.FixedIP.IsValid() {
		var sn *Subnet
		for _, id := range n.Subnets {
			if s.subnets[id].CIDR.Contains(a.FixedIP) {
				sn = s.subnets[id]
			}
		}
		if sn == nil {
			return nil, fmt.Errorf("%w: %s", ErrAddressInvalid, a.FixedIP)
		}
		if _, taken := s.used[sn.ID][a.FixedIP]; taken || a.FixedIP == sn.GatewayIP {
			return nil, fmt.Errorf("%w: %s", ErrAddressInUse, a.FixedIP)
		}
	}
	if err := s.checkQuota("port", a.Project); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrPortQuota, a.Project)
	}
	return n, nil
}

// Attach binds the port a names to its device, or makes a port on a's
// network bound to it, and returns the port.
func (s *Server) Attach(a Attachment) (Port, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.checkAttachment(a)
	if err != nil {
		return Port{}, err
	}
	p, ok := s.ports[a.PortID]
	if !ok {
		var fixed []fixedIPOpts
		if a.FixedIP.IsValid() {
			fixed = []fixedIPOpts{{IPAddress: a.FixedIP.String()}}
		}
		var aerr *apiError
		if p, aerr = s.newPort(n, a.Project, "", fixed, !a.FixedIP.IsValid()); aerr != nil {
			if aerr.Type == "IpAddressAlreadyAllocated" {
				return Port{}, fmt.Errorf("%w: %s", ErrAddressInUse, aerr.Message)
			}
			return Port{}, fmt.Errorf("%w: %s", ErrNoFreeAddress, aerr.Message)
		}
		s.ports[p.ID] = p
	}
	p.DeviceID, p.DeviceOwner, p.Status = a.DeviceID, a.DeviceOwner, "ACTIVE"
	p.RevisionNumber++
	p.UpdatedAt = s.stamp()
	return p.clone(), nil
}

// Detach deletes the port id, or unbinds it from its device if keep is true,
// as Nova keeps a port it was given rather than made.
func (s *Server) Detach(id string, keep bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.ports[id]
	if !ok {
		return
	}
	if !keep {
		s.removePort(p)
		return
	}
	p.DeviceID, p.DeviceOwner, p.Status = "", "", "DOWN"
	p.RevisionNumber++
	p.UpdatedAt = s.stamp()
}

// DevicePorts returns the ports bound to device, ordered by ID, and the
// floating IPs associated with them.
func (s *Server) DevicePorts(device string) ([]Port, []FloatingIP) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ports []Port
	for _, p := range s.ports {
		if p.DeviceID == device {
			ports = append(ports, p.clone())
		}
	}
	if len(ports) == 0 {
		return nil, nil
	}
	slices.SortFunc(ports, func(a, b Port) int { return strings.Compare(a.ID, b.ID) })
	var fips []FloatingIP
	for _, f := range s.floatingIPs {
		if f.PortID != "" && slices.ContainsFunc(ports, func(p Port) bool { return p.ID == f.PortID }) {
			fips = append(fips, *f)
		}
	}
	slices.SortFunc(fips, func(a, b FloatingIP) int { return strings.Compare(a.ID, b.ID) })
	return ports, fips
}
