package core

import (
	"net/http"
	"slices"

	"github.com/parallelworks/squall/internal/oci"
)

// Vnic is a virtual network interface card of an instance.
type Vnic struct {
	Resource
	AvailabilityDomain  string   `json:"availabilityDomain"`
	HostnameLabel       string   `json:"hostnameLabel,omitempty"`
	IsPrimary           bool     `json:"isPrimary"`
	MacAddress          string   `json:"macAddress"`
	PrivateIP           string   `json:"privateIp"`
	PublicIP            string   `json:"publicIp,omitempty"`
	SkipSourceDestCheck bool     `json:"skipSourceDestCheck"`
	SubnetID            string   `json:"subnetId"`
	NsgIDs              []string `json:"nsgIds"`

	instance    string
	privateIPID string
	publicIPID  string
}

func (v *Vnic) clone() Vnic {
	out := *v
	out.Resource = v.Resource.clone()
	out.NsgIDs = slices.Clone(v.NsgIDs)
	return out
}

// VnicAttachment attaches a VNIC to an instance.
type VnicAttachment struct {
	Resource
	AvailabilityDomain string `json:"availabilityDomain"`
	InstanceID         string `json:"instanceId"`
	NicIndex           int    `json:"nicIndex"`
	SubnetID           string `json:"subnetId"`
	// VnicID is set once the attachment is ATTACHED, as OCI sets it.
	VnicID string `json:"vnicId,omitempty"`

	vnic string
}

func (a *VnicAttachment) clone() VnicAttachment {
	out := *a
	out.Resource = a.Resource.clone()
	return out
}

// PrivateIP is a private IP address of a VNIC, or of a resource another
// stand-in makes in a subnet, such as a mount target.
type PrivateIP struct {
	Resource
	AvailabilityDomain string `json:"availabilityDomain,omitempty"`
	HostnameLabel      string `json:"hostnameLabel,omitempty"`
	IPAddress          string `json:"ipAddress"`
	IsPrimary          bool   `json:"isPrimary"`
	SubnetID           string `json:"subnetId"`
	VnicID             string `json:"vnicId,omitempty"`
}

func (p *PrivateIP) clone() PrivateIP {
	out := *p
	out.Resource = p.Resource.clone()
	return out
}

// PublicIP is a public IP address: an instance's ephemeral one or a NAT
// gateway's.
type PublicIP struct {
	Resource
	AssignedEntityID   string `json:"assignedEntityId,omitempty"`
	AssignedEntityType string `json:"assignedEntityType,omitempty"`
	AvailabilityDomain string `json:"availabilityDomain,omitempty"`
	IPAddress          string `json:"ipAddress"`
	Lifetime           string `json:"lifetime"`
	PrivateIPID        string `json:"privateIpId,omitempty"`
	Scope              string `json:"scope"`
}

func (p *PublicIP) clone() PublicIP {
	out := *p
	out.Resource = p.Resource.clone()
	return out
}

// addPublicIP allocates a public IP assigned to entity, a private IP or a NAT
// gateway. The caller holds s.mu.
func (s *Server) addPublicIP(compartment, ad, entityType, entity, lifetime string) *PublicIP {
	r := s.newResource("publicip", compartment, "", "ASSIGNED", nil, nil)
	addr := s.publicAddr().String()
	r.DisplayName = addr
	p := PublicIP{Resource: r, AssignedEntityID: entity, AssignedEntityType: entityType, IPAddress: addr, Lifetime: lifetime, Scope: "REGION"}
	if entityType == "PRIVATE_IP" {
		p.PrivateIPID, p.AvailabilityDomain, p.Scope = entity, ad, "AVAILABILITY_DOMAIN"
	}
	e := &entry[PublicIP]{val: p, etag: s.etag()}
	s.publicIPs[r.ID] = e
	return &e.val
}

// observeVnicInstance counts a read of the instance a VNIC belongs to. The
// caller holds s.mu.
func (s *Server) observeVnicInstance(e *entry[Vnic]) {
	if inst, ok := s.instances[e.val.instance]; ok {
		inst.pending.Observe()
	}
}

func (s *Server) getVnic(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.vnics, s.observeVnicInstance)
}

func (s *Server) getPrivateIP(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.privateIPs, func(*entry[PrivateIP]) {})
}

func (s *Server) getPublicIP(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.publicIPs, func(*entry[PublicIP]) {})
}

func (s *Server) updatePublicIP(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		DisplayName  *string           `json:"displayName"`
		FreeformTags map[string]string `json:"freeformTags"`
		DefinedTags  oci.DefinedTags   `json:"definedTags"`
		PrivateIPID  *string           `json:"privateIpId"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	if req.PrivateIPID != nil {
		return oci.Reply{}, oci.InvalidParameter("squall: moving a public IP with privateIpId is not supported.")
	}
	id := c.R.PathValue("id")
	if err := s.checkTags(c, id, req.FreeformTags, req.DefinedTags); err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.publicIPs[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := c.IfMatch(e.etag); err != nil {
		return oci.Reply{}, err
	}
	if req.DisplayName != nil {
		e.val.DisplayName = *req.DisplayName
	}
	updateTags(&e.val.Resource, req.FreeformTags, req.DefinedTags)
	e.etag = s.etag()
	return oci.Reply{Status: http.StatusOK, Body: e.val.clone(), ETag: e.etag}, nil
}

// Vnics returns every VNIC, sorted by OCID, as a get would show it now.
func (s *Server) Vnics() []Vnic { return snapshot(s, s.vnics) }

// PrivateIPs returns every private IP, sorted by OCID.
func (s *Server) PrivateIPs() []PrivateIP { return snapshot(s, s.privateIPs) }

// PublicIPs returns every public IP, sorted by OCID.
func (s *Server) PublicIPs() []PublicIP { return snapshot(s, s.publicIPs) }
