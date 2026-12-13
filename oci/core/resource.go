package core

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/squall/internal/oci"
)

// Resource is what every resource here has.
type Resource struct {
	ID             string            `json:"id"`
	CompartmentID  string            `json:"compartmentId"`
	DisplayName    string            `json:"displayName"`
	LifecycleState string            `json:"lifecycleState"`
	TimeCreated    time.Time         `json:"timeCreated"`
	FreeformTags   map[string]string `json:"freeformTags"`
	DefinedTags    oci.DefinedTags   `json:"definedTags"`
}

func (r *Resource) common() *Resource { return r }

func (r Resource) clone() Resource {
	r.FreeformTags = oci.CloneFreeform(r.FreeformTags)
	r.DefinedTags = oci.CloneDefined(r.DefinedTags)
	return r
}

// entry is a stored resource with its etag and the change in progress on it.
type entry[T any] struct {
	val     T
	etag    string
	pending oci.Pending
	// gone is when an instance, volume, boot volume or backup became
	// TERMINATED.
	gone time.Time
	// to is the state an instance action in progress ends in.
	to string
}

// item is a resource type a list or get serves.
type item[T any] interface {
	*T
	common() *Resource
	clone() T
}

// newResource fills in what a create sets on every resource. The caller holds
// s.mu.
func (s *Server) newResource(kind, compartment, name, state string, freeform map[string]string, defined oci.DefinedTags) Resource {
	id := s.newID(kind)
	now := s.stamp()
	if name == "" {
		name = kind + now.Format("20060102150405")
	}
	return Resource{
		ID: id, CompartmentID: compartment, DisplayName: name, LifecycleState: state, TimeCreated: now,
		FreeformTags: oci.CloneFreeform(freeform), DefinedTags: oci.CloneDefined(defined),
	}
}

// get answers a get of the resource the call's path names in m, after
// observe counts the read. The caller holds s.mu.
func get[T any, P item[T]](s *Server, c *oci.Call, m map[string]*entry[T], observe func(*entry[T])) (oci.Reply, *oci.Error) {
	id := c.R.PathValue("id")
	e, ok := m[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	observe(e)
	if _, ok := m[id]; !ok {
		return oci.Reply{}, oci.NotFound()
	}
	return oci.Reply{Status: http.StatusOK, Body: P(&e.val).clone(), ETag: e.etag}, nil
}

func observeSelf[T any](e *entry[T]) { e.pending.Observe() }

// listQuery is a list's parameters after the ones every list takes.
type listQuery struct {
	compartment string
	order       oci.Order
	page        oci.Page
	displayName string
	state       string
}

// parseList reads a list's query, which takes compartmentId, limit, page,
// sortBy, sortOrder and, when states is not empty, displayName and
// lifecycleState, besides extra.
func parseList(c *oci.Call, states []string, extra ...string) (listQuery, *oci.Error) {
	q := c.R.URL.Query()
	allowed := append([]string{"compartmentId", "limit", "page"}, extra...)
	if states != nil {
		allowed = append(allowed, "displayName", "lifecycleState", "sortBy", "sortOrder")
	}
	if err := oci.CheckQuery(q, allowed...); err != nil {
		return listQuery{}, err
	}
	var lq listQuery
	var err *oci.Error
	if lq.compartment, err = oci.Required(q, "compartmentId"); err != nil {
		return listQuery{}, err
	}
	if states != nil {
		if err := oci.OneOf(q, "lifecycleState", states...); err != nil {
			return listQuery{}, err
		}
		if lq.order, err = oci.ParseOrder(q, []string{"TIMECREATED", "DISPLAYNAME"}, "DISPLAYNAME"); err != nil {
			return listQuery{}, err
		}
	}
	if lq.page, err = oci.ParsePage(q, 1000); err != nil {
		return listQuery{}, err
	}
	lq.displayName, lq.state = q.Get("displayName"), q.Get("lifecycleState")
	return lq, nil
}

// list answers a list of the resources in m in the query's compartment that
// keep accepts, after observe counts a read of each. The caller holds s.mu.
func list[T any, P item[T]](s *Server, c *oci.Call, lq listQuery, m map[string]*entry[T], observe func(*entry[T]), keep func(*T) bool) (oci.Reply, *oci.Error) {
	if err := s.checkCompartment(lq.compartment); err != nil {
		return oci.Reply{}, err
	}
	if c.Check(s.policy, lq.compartment, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	var items []*entry[T]
	for id, e := range m {
		r := P(&e.val).common()
		if r.CompartmentID != lq.compartment || (lq.displayName != "" && r.DisplayName != lq.displayName) || (keep != nil && !keep(&e.val)) {
			continue
		}
		observe(e)
		if _, ok := m[id]; !ok || (lq.state != "" && r.LifecycleState != lq.state) {
			continue
		}
		items = append(items, e)
	}
	page, next := oci.Paginate(items, func(e *entry[T]) oci.Key {
		r := P(&e.val).common()
		return oci.Key{Time: r.TimeCreated, Name: r.DisplayName, ID: r.ID}
	}, lq.order, lq.page)
	out := make([]T, len(page))
	for i, e := range page {
		out[i] = P(&e.val).clone()
	}
	return oci.Reply{Status: http.StatusOK, Body: out, NextPage: next}, nil
}

// first returns the lowest key in m whose value match accepts, or "".
func first[T any](m map[string]*entry[T], match func(*T) bool) string {
	best := ""
	for id, e := range m {
		if (best == "" || id < best) && match(&e.val) {
			best = id
		}
	}
	return best
}

func sortedKeys[T any](m map[string]*entry[T]) []string { return slices.Sorted(maps.Keys(m)) }

func equalFold(a, b string) bool { return strings.EqualFold(a, b) }

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
