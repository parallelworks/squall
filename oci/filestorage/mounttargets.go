package filestorage

import (
	"encoding/binary"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/squall/internal/oci"
	"github.com/parallelworks/squall/oci/core"
)

// MountTarget is an NFS endpoint in a subnet, with the export set that holds
// its exports.
type MountTarget struct {
	ID                 string            `json:"id"`
	CompartmentID      string            `json:"compartmentId"`
	DisplayName        string            `json:"displayName"`
	AvailabilityDomain string            `json:"availabilityDomain"`
	LifecycleState     string            `json:"lifecycleState"`
	LifecycleDetails   string            `json:"lifecycleDetails"`
	TimeCreated        time.Time         `json:"timeCreated"`
	SubnetID           string            `json:"subnetId"`
	PrivateIPIDs       []string          `json:"privateIpIds"`
	ExportSetID        string            `json:"exportSetId"`
	NsgIDs             []string          `json:"nsgIds"`
	IdmapType          string            `json:"idmapType"`
	FreeformTags       map[string]string `json:"freeformTags"`
	DefinedTags        oci.DefinedTags   `json:"definedTags"`

	// IPAddress is the address of the mount target's private IP.
	IPAddress string `json:"-"`
	// fake is set when the private IP is the stand-in's own, with no
	// network server to hold it.
	fake bool
}

func (m *MountTarget) clone() MountTarget {
	out := *m
	out.PrivateIPIDs = slices.Clone(m.PrivateIPIDs)
	out.NsgIDs = slices.Clone(m.NsgIDs)
	out.FreeformTags = oci.CloneFreeform(m.FreeformTags)
	out.DefinedTags = oci.CloneDefined(m.DefinedTags)
	return out
}

// unsupportedMountTarget are the fields of a create or update the stand-in
// does not model.
type unsupportedMountTarget struct {
	LdapIdmap          any               `json:"ldapIdmap"`
	NsgIDs             []string          `json:"nsgIds"`
	Kerberos           any               `json:"kerberos"`
	SecurityAttributes map[string]any    `json:"securityAttributes"`
	IdmapType          *string           `json:"idmapType"`
	FreeformTags       map[string]string `json:"freeformTags"`
	DefinedTags        oci.DefinedTags   `json:"definedTags"`
}

func (u unsupportedMountTarget) check() *oci.Error {
	switch {
	case u.LdapIdmap != nil || u.Kerberos != nil || (u.IdmapType != nil && *u.IdmapType != "NONE"):
		return oci.InvalidParameter("squall: LDAP ID mapping and Kerberos are not supported.")
	case len(u.NsgIDs) > 0:
		return oci.InvalidParameter("squall: network security groups are not supported.")
	case len(u.SecurityAttributes) > 0:
		return oci.InvalidParameter("squall: security attributes are not supported.")
	}
	return nil
}

func (s *Server) createMountTarget(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		unsupportedMountTarget
		AvailabilityDomain  *string `json:"availabilityDomain"`
		CompartmentID       *string `json:"compartmentId"`
		SubnetID            *string `json:"subnetId"`
		DisplayName         *string `json:"displayName"`
		HostnameLabel       *string `json:"hostnameLabel"`
		IPAddress           *string `json:"ipAddress"`
		Locks               []any   `json:"locks"`
		RequestedThroughput *int64  `json:"requestedThroughput"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	if err := req.check(); err != nil {
		return oci.Reply{}, err
	}
	if req.Locks != nil || req.RequestedThroughput != nil {
		return oci.Reply{}, oci.InvalidParameter("squall: locks and requested throughput are not supported.")
	}
	compartment, subnet := deref(req.CompartmentID), deref(req.SubnetID)
	switch {
	case compartment == "":
		return oci.Reply{}, oci.MissingParameter("compartmentId")
	case deref(req.AvailabilityDomain) == "":
		return oci.Reply{}, oci.MissingParameter("availabilityDomain")
	case subnet == "":
		return oci.Reply{}, oci.MissingParameter("subnetId")
	}
	ad, ok := s.availabilityDomain(*req.AvailabilityDomain)
	if !ok {
		return oci.Reply{}, oci.InvalidParameter("The availability domain %q does not exist.", *req.AvailabilityDomain)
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
	now := s.stamp()
	m := MountTarget{
		ID: s.newID("mounttarget"), CompartmentID: compartment, AvailabilityDomain: ad, LifecycleState: "CREATING",
		TimeCreated: now, SubnetID: subnet, NsgIDs: []string{}, IdmapType: "NONE", DisplayName: deref(req.DisplayName),
		FreeformTags: oci.CloneFreeform(req.FreeformTags), DefinedTags: oci.CloneDefined(req.DefinedTags),
	}
	if m.DisplayName == "" {
		m.DisplayName = "MountTarget-" + now.Format("20060102-1504-05")
	}
	if s.network != nil {
		p, err := s.network.AllocatePrivateIP(core.PrivateIPRequest{
			SubnetID: subnet, AvailabilityDomain: ad, CompartmentID: compartment, DisplayName: m.DisplayName,
			HostnameLabel: deref(req.HostnameLabel), IPAddress: deref(req.IPAddress),
		})
		if err != nil {
			if e, ok := errors.AsType[*oci.Error](err); ok {
				return oci.Reply{}, e
			}
			return oci.Reply{}, oci.InvalidParameter("%v", err)
		}
		m.PrivateIPIDs, m.IPAddress = []string{p.ID}, p.IPAddress
	} else {
		addr, err := s.fakeAddr(deref(req.IPAddress))
		if err != nil {
			return oci.Reply{}, err
		}
		m.PrivateIPIDs, m.IPAddress, m.fake = []string{s.newID("privateip")}, addr.String(), true
	}
	set := &exportSet{id: s.newID("exportset"), compartment: compartment, ad: ad, mountTarget: m.ID}
	m.ExportSetID = set.id
	e := &entry[MountTarget]{val: m, etag: s.etag()}
	s.mountTargets[m.ID], s.exportSets[set.id] = e, set
	reply := oci.Reply{Status: http.StatusOK, Body: e.val.clone(), ETag: e.etag}
	e.pending.Begin(s.settleAfter, func() {
		e.val.LifecycleState, e.etag = "ACTIVE", s.etag()
		if c.Fail != nil {
			e.val.LifecycleState = "FAILED"
			s.release(e)
		}
	})
	return reply, nil
}

// fakeAddr returns the address want names, or the next one from
// 10.0.0.0/16, for a mount target with no network server. The caller holds
// s.mu.
func (s *Server) fakeAddr(want string) (netip.Addr, *oci.Error) {
	if want != "" {
		a, err := netip.ParseAddr(want)
		if err != nil || !a.Is4() {
			return netip.Addr{}, oci.InvalidParameter("ipAddress %q is not an IPv4 address.", want)
		}
		return a, nil
	}
	s.fakeAddrs++
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], s.fakeAddrs+1)
	return netip.AddrFrom4([4]byte{10, 0, b[2], b[3]}), nil
}

// release gives back a mount target's private IP and drops its export set,
// once or again. The caller holds s.mu.
func (s *Server) release(e *entry[MountTarget]) {
	if s.network != nil && !e.val.fake {
		for _, id := range e.val.PrivateIPIDs {
			s.network.ReleasePrivateIP(id)
		}
	}
	delete(s.exportSets, e.val.ExportSetID)
}

func (s *Server) getMountTarget(c *oci.Call) (oci.Reply, *oci.Error) {
	id := c.R.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.mountTargets[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	e.pending.Observe()
	return oci.Reply{Status: http.StatusOK, Body: e.val.clone(), ETag: e.etag}, nil
}

func (s *Server) listMountTargets(c *oci.Call) (oci.Reply, *oci.Error) {
	lq, err := parseList(c, true, "DISPLAYNAME", states, "exportSetId")
	if err != nil {
		return oci.Reply{}, err
	}
	set := c.R.URL.Query().Get("exportSetId")
	if err := s.checkCompartment(lq.compartment); err != nil {
		return oci.Reply{}, err
	}
	if c.Check(s.policy, lq.compartment, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []*entry[MountTarget]
	for _, e := range s.mountTargets {
		m := &e.val
		if m.CompartmentID != lq.compartment || !equalFold(m.AvailabilityDomain, lq.ad) || (lq.name != "" && m.DisplayName != lq.name) ||
			(lq.id != "" && m.ID != lq.id) || (set != "" && m.ExportSetID != set) {
			continue
		}
		e.pending.Observe()
		if lq.state == "" || m.LifecycleState == lq.state {
			items = append(items, e)
		}
	}
	page, next := oci.Paginate(items, func(e *entry[MountTarget]) oci.Key {
		return oci.Key{Time: e.val.TimeCreated, Name: e.val.DisplayName, ID: e.val.ID}
	}, lq.order, lq.page)
	out := make([]MountTarget, len(page))
	for i, e := range page {
		out[i] = e.val.clone()
	}
	return oci.Reply{Status: http.StatusOK, Body: out, NextPage: next}, nil
}

func (s *Server) updateMountTarget(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "isLockOverride"); err != nil {
		return oci.Reply{}, err
	}
	var req struct {
		unsupportedMountTarget
		DisplayName *string `json:"displayName"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	if err := req.check(); err != nil {
		return oci.Reply{}, err
	}
	id := c.R.PathValue("id")
	if err := s.checkTags(c, id, req.FreeformTags, req.DefinedTags); err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.mountTargets[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := c.IfMatch(e.etag); err != nil {
		return oci.Reply{}, err
	}
	if st := e.val.LifecycleState; st != "ACTIVE" && st != "CREATING" {
		return oci.Reply{}, oci.IncorrectState("The mount target %s is %s.", id, st)
	}
	if req.DisplayName != nil {
		e.val.DisplayName = *req.DisplayName
	}
	if req.FreeformTags != nil {
		e.val.FreeformTags = oci.CloneFreeform(req.FreeformTags)
	}
	if req.DefinedTags != nil {
		e.val.DefinedTags = oci.CloneDefined(req.DefinedTags)
	}
	e.etag = s.etag()
	return oci.Reply{Status: http.StatusOK, Body: e.val.clone(), ETag: e.etag}, nil
}

func (s *Server) deleteMountTarget(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "isLockOverride"); err != nil {
		return oci.Reply{}, err
	}
	id := c.R.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.mountTargets[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	set := e.val.ExportSetID
	if ex := s.liveExport(func(x *Export) bool { return x.ExportSetID == set }); ex != "" && e.val.LifecycleState != "DELETED" {
		return oci.Reply{}, oci.Conflict("The mount target %s's export set %s holds the export %s; delete its exports first.", id, set, ex)
	}
	return s.remove(c, lifecycleOf(e, &e.val.LifecycleState), func() { s.release(e) })
}

func equalFold(a, b string) bool { return strings.EqualFold(a, b) }

// MountTargetIP returns the address of the mount target id's private IP.
func (s *Server) MountTargetIP(id string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.mountTargets[id]; ok {
		return e.val.IPAddress, true
	}
	return "", false
}
