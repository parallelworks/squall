package core

import (
	"net/http"
	"slices"

	"github.com/parallelworks/squall/internal/oci"
)

// vcnChild is what a create of a resource in a VCN names.
type vcnChild struct {
	CompartmentID *string           `json:"compartmentId"`
	VcnID         *string           `json:"vcnId"`
	DisplayName   *string           `json:"displayName"`
	FreeformTags  map[string]string `json:"freeformTags"`
	DefinedTags   oci.DefinedTags   `json:"definedTags"`
}

// checkChild checks the compartment, VCN, permissions and tags of a create
// in a VCN, extra being permissions the request's fields add. It returns the
// VCN with s.mu held, or an error with it released.
func (s *Server) checkChild(c *oci.Call, req vcnChild, extra ...string) (*entry[Vcn], *oci.Error) {
	compartment, vcnID := deref(req.CompartmentID), deref(req.VcnID)
	switch {
	case compartment == "":
		return nil, oci.MissingParameter("compartmentId")
	case vcnID == "":
		return nil, oci.MissingParameter("vcnId")
	}
	if err := s.checkCompartment(compartment); err != nil {
		return nil, err
	}
	if c.Check(s.policy, compartment, need(c.Method, extra...)...) != nil {
		return nil, refused()
	}
	if err := s.checkTags(c, compartment, req.FreeformTags, req.DefinedTags); err != nil {
		return nil, err
	}
	s.mu.Lock()
	v, ok := s.vcns[vcnID]
	if !ok {
		s.mu.Unlock()
		return nil, oci.NotFound()
	}
	if st := v.val.LifecycleState; st == "TERMINATING" || st == "TERMINATED" {
		s.mu.Unlock()
		return nil, notAvailable("Vcn", vcnID, st)
	}
	return v, nil
}

// beginCreate answers the create of e, which settles AVAILABLE, or is
// dropped when a fault fails it. The caller holds s.mu.
func beginCreate[T any, P item[T]](s *Server, c *oci.Call, e *entry[T], drop func()) oci.Reply {
	reply := oci.Reply{Status: http.StatusOK, Body: P(&e.val).clone(), ETag: e.etag}
	e.pending.Begin(s.settleAfter, func() {
		if c.Fail != nil {
			drop()
			return
		}
		P(&e.val).common().LifecycleState, e.etag = "AVAILABLE", s.etag()
	})
	return reply
}

// remove answers the delete of the resource the call's path names in m:
// refused while dependent names a resource that depends on it, and
// TERMINATING until it settles, when drop removes it, or returns to its state
// when a fault fails it. One already TERMINATED answers 404. The caller holds
// s.mu.
func remove[T any, P item[T]](s *Server, c *oci.Call, m map[string]*entry[T], kind string, dependent func(*T) (string, string), drop func(id string)) (oci.Reply, *oci.Error) {
	id := c.R.PathValue("id")
	e, ok := m[id]
	if !ok || P(&e.val).common().LifecycleState == "TERMINATED" {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := c.IfMatch(e.etag); err != nil {
		return oci.Reply{}, err
	}
	r := P(&e.val).common()
	if r.LifecycleState == "TERMINATING" {
		return oci.Reply{Status: http.StatusNoContent}, nil
	}
	if otherKind, other := dependent(&e.val); other != "" {
		return oci.Reply{}, referenced(kind, id, otherKind, other)
	}
	e.pending.Finish()
	if _, ok := m[id]; !ok {
		return oci.Reply{}, oci.NotFound()
	}
	was := r.LifecycleState
	r.LifecycleState, e.etag = "TERMINATING", s.etag()
	e.pending.Begin(s.settleAfter, func() {
		if c.Fail != nil {
			r.LifecycleState, e.etag = was, s.etag()
			return
		}
		drop(id)
	})
	return oci.Reply{Status: http.StatusNoContent}, nil
}

// finishDelete ends the delete of the VCN or subnet e: drop removes it, at
// once or, with WithTerminatedNetworksVisible, after it has been TERMINATED
// for the reads that option allows or until Settle. The caller holds s.mu.
func finishDelete[T any, P item[T]](s *Server, e *entry[T], drop func()) {
	if s.terminatedReads == 0 {
		drop()
		return
	}
	P(&e.val).common().LifecycleState, e.etag = "TERMINATED", s.etag()
	e.pending.Begin(s.terminatedReads, drop)
}

// InternetGateway is a VCN's internet gateway.
type InternetGateway struct {
	Resource
	VcnID     string `json:"vcnId"`
	IsEnabled bool   `json:"isEnabled"`
}

func (g *InternetGateway) clone() InternetGateway {
	out := *g
	out.Resource = g.Resource.clone()
	return out
}

// NatGateway is a VCN's NAT gateway.
type NatGateway struct {
	Resource
	VcnID        string `json:"vcnId"`
	BlockTraffic bool   `json:"blockTraffic"`
	NatIP        string `json:"natIp"`
	PublicIPID   string `json:"publicIpId"`
}

func (g *NatGateway) clone() NatGateway {
	out := *g
	out.Resource = g.Resource.clone()
	return out
}

func (s *Server) createInternetGateway(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		vcnChild
		IsEnabled    *bool   `json:"isEnabled"`
		RouteTableID *string `json:"routeTableId"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	switch {
	case req.IsEnabled == nil:
		return oci.Reply{}, oci.MissingParameter("isEnabled")
	case req.RouteTableID != nil:
		return oci.Reply{}, oci.InvalidParameter("squall: routeTableId is not supported.")
	}
	v, err := s.checkChild(c, req.vcnChild)
	if err != nil {
		return oci.Reply{}, err
	}
	defer s.mu.Unlock()
	if ids := inVcn(s.internetGateways, v.val.ID, func(g *InternetGateway) string { return g.VcnID }); len(ids) > 0 {
		return oci.Reply{}, oci.Conflict("The Vcn %s already has the internet gateway %s; a VCN can have only one.", v.val.ID, ids[0])
	}
	e := &entry[InternetGateway]{etag: s.etag(), val: InternetGateway{
		Resource: s.newResource("internetgateway", *req.CompartmentID, deref(req.DisplayName), "PROVISIONING", req.FreeformTags, req.DefinedTags),
		VcnID:    v.val.ID, IsEnabled: *req.IsEnabled,
	}}
	id := e.val.ID
	s.internetGateways[id] = e
	return beginCreate(s, c, e, func() { delete(s.internetGateways, id) }), nil
}

func (s *Server) getInternetGateway(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.internetGateways, observeSelf)
}

func (s *Server) listInternetGateways(c *oci.Call) (oci.Reply, *oci.Error) {
	return listInVcn(s, c, s.internetGateways, func(g *InternetGateway) string { return g.VcnID })
}

func (s *Server) deleteInternetGateway(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return remove(s, c, s.internetGateways, "InternetGateway", func(g *InternetGateway) (string, string) {
		return s.routeTarget(g.ID)
	}, func(id string) { delete(s.internetGateways, id) })
}

func (s *Server) createNatGateway(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		vcnChild
		BlockTraffic *bool   `json:"blockTraffic"`
		PublicIPID   *string `json:"publicIpId"`
		RouteTableID *string `json:"routeTableId"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	if req.PublicIPID != nil || req.RouteTableID != nil {
		return oci.Reply{}, oci.InvalidParameter("squall: publicIpId and routeTableId are not supported.")
	}
	v, err := s.checkChild(c, req.vcnChild)
	if err != nil {
		return oci.Reply{}, err
	}
	defer s.mu.Unlock()
	if ids := inVcn(s.natGateways, v.val.ID, func(g *NatGateway) string { return g.VcnID }); len(ids) > 0 {
		return oci.Reply{}, oci.Conflict("The Vcn %s already has the NAT gateway %s; a VCN can have only one.", v.val.ID, ids[0])
	}
	e := &entry[NatGateway]{etag: s.etag(), val: NatGateway{
		Resource: s.newResource("natgateway", *req.CompartmentID, deref(req.DisplayName), "PROVISIONING", req.FreeformTags, req.DefinedTags),
		VcnID:    v.val.ID, BlockTraffic: deref(req.BlockTraffic),
	}}
	id := e.val.ID
	ip := s.addPublicIP(*req.CompartmentID, "", "NAT_GATEWAY", id, "RESERVED")
	e.val.NatIP, e.val.PublicIPID = ip.IPAddress, ip.ID
	s.natGateways[id] = e
	return beginCreate(s, c, e, func() { s.dropNatGateway(id) }), nil
}

// dropNatGateway removes a NAT gateway and its public IP. The caller holds
// s.mu.
func (s *Server) dropNatGateway(id string) {
	if g, ok := s.natGateways[id]; ok {
		delete(s.publicIPs, g.val.PublicIPID)
		delete(s.natGateways, id)
	}
}

func (s *Server) getNatGateway(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get(s, c, s.natGateways, observeSelf)
}

func (s *Server) listNatGateways(c *oci.Call) (oci.Reply, *oci.Error) {
	return listInVcn(s, c, s.natGateways, func(g *NatGateway) string { return g.VcnID })
}

func (s *Server) deleteNatGateway(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return remove(s, c, s.natGateways, "NatGateway", func(g *NatGateway) (string, string) {
		return s.routeTarget(g.ID)
	}, s.dropNatGateway)
}

// routeTarget returns a route table with a rule that targets id. The caller
// holds s.mu.
func (s *Server) routeTarget(id string) (string, string) {
	if rt := first(s.routeTables, func(t *RouteTable) bool {
		return slices.ContainsFunc(t.RouteRules, func(r RouteRule) bool { return r.NetworkEntityID == id })
	}); rt != "" {
		return "RouteTable", rt
	}
	return "", ""
}

// listInVcn answers a list of resources in m that takes a vcnId filter.
func listInVcn[T any, P item[T]](s *Server, c *oci.Call, m map[string]*entry[T], vcnOf func(*T) string) (oci.Reply, *oci.Error) {
	lq, err := parseList(c, networkStates, "vcnId")
	if err != nil {
		return oci.Reply{}, err
	}
	vcn := c.R.URL.Query().Get("vcnId")
	s.mu.Lock()
	defer s.mu.Unlock()
	return list[T, P](s, c, lq, m, observeSelf, func(v *T) bool { return vcn == "" || vcnOf(v) == vcn })
}
