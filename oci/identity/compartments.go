package identity

import (
	"maps"
	"net/http"
	"slices"

	"github.com/parallelworks/squall/internal/oci"
)

// Compartment is a compartment of the tenancy.
type Compartment struct {
	// ID is the compartment's OCID; AddCompartment makes one when it is
	// empty.
	ID   string
	Name string
	// ParentID is the compartment it is in, the tenancy when empty.
	ParentID string
}

// AddCompartment adds c and returns it with its OCID and parent set.
func (s *Server) AddCompartment(c Compartment) Compartment {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.ID == "" {
		c.ID = s.newID("compartment")
	}
	if c.ParentID == "" {
		c.ParentID = s.tenancy
	}
	s.compartments[c.ID] = c
	return c
}

// Compartments returns the compartments added, sorted by OCID.
func (s *Server) Compartments() []Compartment {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Compartment, 0, len(s.compartments))
	for _, id := range slices.Sorted(maps.Keys(s.compartments)) {
		out = append(out, s.compartments[id])
	}
	return out
}

// CompartmentExists reports whether id is the tenancy or one of its
// compartments.
func (s *Server) CompartmentExists(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compartmentExists(id)
}

func (s *Server) compartmentExists(id string) bool {
	_, ok := s.compartments[id]
	return ok || id == s.tenancy
}

// within reports whether id is root or below it. The caller holds s.mu.
func (s *Server) within(id, root string) bool {
	for range len(s.compartments) + 1 {
		if id == root {
			return true
		}
		c, ok := s.compartments[id]
		if !ok {
			return false
		}
		id = c.ParentID
	}
	return false
}

type availabilityDomain struct {
	Name          string `json:"name"`
	ID            string `json:"id"`
	CompartmentID string `json:"compartmentId"`
}

func (s *Server) listAvailabilityDomains(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "compartmentId"); err != nil {
		return oci.Reply{}, err
	}
	compartment, err := oci.Required(q, "compartmentId")
	if err != nil {
		return oci.Reply{}, err
	}
	if !s.CompartmentExists(compartment) {
		return oci.Reply{}, oci.NotFound()
	}
	out := make([]availabilityDomain, len(s.ads))
	for i, name := range s.ads {
		out[i] = availabilityDomain{Name: name, ID: oci.ID("availabilitydomain", service, oci.RegionKey(s.region), uint64(i+1)), CompartmentID: s.tenancy}
	}
	return oci.Reply{Status: http.StatusOK, Body: out}, nil
}
