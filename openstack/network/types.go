package network

import (
	"encoding/json"
	"net/netip"
	"slices"
	"time"
)

const timeLayout = "2006-01-02T15:04:05Z"

// Network is a network.
type Network struct {
	ID                    string
	Name                  string
	Description           string
	ProjectID             string
	AdminStateUp          bool
	Shared                bool
	External              bool
	PortSecurityEnabled   bool
	Status                string
	Subnets               []string
	MTU                   int
	AvailabilityZoneHints []string
	RevisionNumber        int
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// MarshalJSON writes n in Neutron's JSON shape.
func (n Network) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{
		"id": n.ID, "name": n.Name, "description": n.Description,
		"project_id": n.ProjectID, "tenant_id": n.ProjectID,
		"admin_state_up": n.AdminStateUp, "shared": n.Shared, "router:external": n.External,
		"port_security_enabled": n.PortSecurityEnabled, "status": n.Status,
		"subnets": nonNil(n.Subnets), "mtu": n.MTU,
		"availability_zone_hints": nonNil(n.AvailabilityZoneHints), "availability_zones": []string{"nova"},
		"ipv4_address_scope": nil, "ipv6_address_scope": nil, "tags": []string{},
		"revision_number": n.RevisionNumber,
		"created_at":      n.CreatedAt.Format(timeLayout), "updated_at": n.UpdatedAt.Format(timeLayout),
	})
}

func (n *Network) clone() Network {
	out := *n
	out.Subnets = slices.Clone(n.Subnets)
	out.AvailabilityZoneHints = slices.Clone(n.AvailabilityZoneHints)
	return out
}

// Subnet is an IPv4 subnet of a network.
type Subnet struct {
	ID          string
	Name        string
	Description string
	NetworkID   string
	ProjectID   string
	CIDR        netip.Prefix
	// GatewayIP is the zero Addr for a subnet with no gateway.
	GatewayIP       netip.Addr
	AllocationPools []AllocationPool
	DNSNameservers  []netip.Addr
	HostRoutes      []HostRoute
	EnableDHCP      bool
	RevisionNumber  int
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// AllocationPool is a range of addresses a subnet allocates from.
type AllocationPool struct {
	Start netip.Addr `json:"start"`
	End   netip.Addr `json:"end"`
}

func (p AllocationPool) String() string { return p.Start.String() + "-" + p.End.String() }

// HostRoute is a route a subnet's DHCP hands out.
type HostRoute struct {
	Destination netip.Prefix `json:"destination"`
	NextHop     netip.Addr   `json:"nexthop"`
}

// MarshalJSON writes n in Neutron's JSON shape.
func (n Subnet) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{
		"id": n.ID, "name": n.Name, "description": n.Description, "network_id": n.NetworkID,
		"project_id": n.ProjectID, "tenant_id": n.ProjectID,
		"cidr": n.CIDR.String(), "ip_version": 4, "gateway_ip": nullAddr(n.GatewayIP),
		"allocation_pools": nonNil(n.AllocationPools), "dns_nameservers": nonNil(n.DNSNameservers),
		"host_routes": nonNil(n.HostRoutes), "enable_dhcp": n.EnableDHCP,
		"ipv6_address_mode": nil, "ipv6_ra_mode": nil, "subnetpool_id": nil, "segment_id": nil,
		"service_types": []string{}, "tags": []string{}, "dns_publish_fixed_ip": false,
		"revision_number": n.RevisionNumber,
		"created_at":      n.CreatedAt.Format(timeLayout), "updated_at": n.UpdatedAt.Format(timeLayout),
	})
}

func (n *Subnet) clone() Subnet {
	out := *n
	out.AllocationPools = slices.Clone(n.AllocationPools)
	out.DNSNameservers = slices.Clone(n.DNSNameservers)
	out.HostRoutes = slices.Clone(n.HostRoutes)
	return out
}

// Port is a port on a network.
type Port struct {
	ID                  string
	Name                string
	Description         string
	NetworkID           string
	ProjectID           string
	MACAddress          string
	AdminStateUp        bool
	Status              string
	DeviceID            string
	DeviceOwner         string
	FixedIPs            []FixedIP
	AllowedAddressPairs []AddressPair
	RevisionNumber      int
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// FixedIP is an address a port holds on one of its network's subnets.
type FixedIP struct {
	SubnetID  string     `json:"subnet_id"`
	IPAddress netip.Addr `json:"ip_address"`
}

// AddressPair is an address a port may also send from.
type AddressPair struct {
	IPAddress  string `json:"ip_address"`
	MACAddress string `json:"mac_address"`
}

// MarshalJSON writes p in Neutron's JSON shape.
func (p Port) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{
		"id": p.ID, "name": p.Name, "description": p.Description, "network_id": p.NetworkID,
		"project_id": p.ProjectID, "tenant_id": p.ProjectID, "mac_address": p.MACAddress,
		"admin_state_up": p.AdminStateUp, "status": p.Status,
		"device_id": p.DeviceID, "device_owner": p.DeviceOwner,
		"fixed_ips": nonNil(p.FixedIPs), "allowed_address_pairs": nonNil(p.AllowedAddressPairs),
		"security_groups": []string{}, "port_security_enabled": true, "binding:vnic_type": "normal",
		"tags": []string{}, "revision_number": p.RevisionNumber,
		"created_at": p.CreatedAt.Format(timeLayout), "updated_at": p.UpdatedAt.Format(timeLayout),
	})
}

func (p *Port) clone() Port {
	out := *p
	out.FixedIPs = slices.Clone(p.FixedIPs)
	out.AllowedAddressPairs = slices.Clone(p.AllowedAddressPairs)
	return out
}

// FloatingIP is an address on an external network, associated with a port
// or not.
type FloatingIP struct {
	ID                string
	FloatingIPAddress netip.Addr
	FloatingNetworkID string
	// SubnetID is the external subnet the address is from.
	SubnetID string
	// PortID and FixedIPAddress are empty and the zero Addr when the
	// floating IP is not associated.
	PortID         string
	FixedIPAddress netip.Addr
	Status         string
	ProjectID      string
	Description    string
	RevisionNumber int
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// MarshalJSON writes f in Neutron's JSON shape.
func (f FloatingIP) MarshalJSON() ([]byte, error) {
	var port any
	if f.PortID != "" {
		port = f.PortID
	}
	return json.Marshal(map[string]any{
		"id": f.ID, "floating_ip_address": f.FloatingIPAddress.String(), "floating_network_id": f.FloatingNetworkID,
		"port_id": port, "fixed_ip_address": nullAddr(f.FixedIPAddress), "router_id": nil,
		"status": f.Status, "project_id": f.ProjectID, "tenant_id": f.ProjectID, "description": f.Description,
		"port_details": nil, "tags": []string{}, "revision_number": f.RevisionNumber,
		"created_at": f.CreatedAt.Format(timeLayout), "updated_at": f.UpdatedAt.Format(timeLayout),
	})
}

func nullAddr(a netip.Addr) any {
	if !a.IsValid() {
		return nil
	}
	return a.String()
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
