package identity

import (
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/parallelworks/squall/internal/oci"
)

// TagNamespace is a namespace of defined tags.
type TagNamespace struct {
	// ID is the namespace's OCID; AddTagNamespace makes one when it is empty.
	ID string
	// CompartmentID is the compartment the namespace is in, the tenancy when
	// empty.
	CompartmentID string
	Name          string
	Description   string
	// Tags are the names of the namespace's tag definitions, the keys a
	// resource's defined tags may use in it.
	Tags []string
	// Retired namespaces are INACTIVE, and their tags may not be set.
	Retired      bool
	FreeformTags map[string]string
	TimeCreated  time.Time
}

func (ns *TagNamespace) clone() TagNamespace {
	out := *ns
	out.Tags = slices.Clone(ns.Tags)
	out.FreeformTags = oci.CloneFreeform(ns.FreeformTags)
	return out
}

// AddTagNamespace adds ns and returns it with its OCID, compartment and
// creation time set.
func (s *Server) AddTagNamespace(ns TagNamespace) TagNamespace {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ns.ID == "" {
		ns.ID = s.newID("tagnamespace")
	}
	if ns.CompartmentID == "" {
		ns.CompartmentID = s.tenancy
	}
	if ns.TimeCreated.IsZero() {
		ns.TimeCreated = oci.Stamp(s.now())
	}
	stored := &namespace{TagNamespace: ns.clone()}
	for range ns.Tags {
		stored.tagIDs = append(stored.tagIDs, s.newID("tagdefinition"))
	}
	s.namespaces[ns.ID] = stored
	return stored.clone()
}

type namespace struct {
	TagNamespace
	tagIDs []string
}

// TagNamespaces returns the tag namespaces, sorted by OCID.
func (s *Server) TagNamespaces() []TagNamespace {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TagNamespace, 0, len(s.namespaces))
	for _, id := range slices.Sorted(maps.Keys(s.namespaces)) {
		out = append(out, s.namespaces[id].clone())
	}
	return out
}

// DefinedTagExists reports whether a resource may carry the defined tag key
// in namespace: the namespace exists and is not retired, and defines key.
func (s *Server) DefinedTagExists(namespace, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ns := range s.namespaces {
		if ns.Name == namespace && !ns.Retired && slices.Contains(ns.Tags, key) {
			return true
		}
	}
	return false
}

func lifecycle(retired bool) string {
	if retired {
		return "INACTIVE"
	}
	return "ACTIVE"
}

type tagNamespaceView struct {
	ID             string            `json:"id"`
	CompartmentID  string            `json:"compartmentId"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	FreeformTags   map[string]string `json:"freeformTags"`
	DefinedTags    oci.DefinedTags   `json:"definedTags"`
	IsRetired      bool              `json:"isRetired"`
	LifecycleState string            `json:"lifecycleState"`
	TimeCreated    time.Time         `json:"timeCreated"`
	Locks          []any             `json:"locks"`
}

func (ns *TagNamespace) view() tagNamespaceView {
	return tagNamespaceView{
		ID: ns.ID, CompartmentID: ns.CompartmentID, Name: ns.Name, Description: ns.Description,
		FreeformTags: oci.CloneFreeform(ns.FreeformTags), DefinedTags: oci.DefinedTags{},
		IsRetired: ns.Retired, LifecycleState: lifecycle(ns.Retired), TimeCreated: ns.TimeCreated, Locks: []any{},
	}
}

func (s *Server) listTagNamespaces(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "compartmentId", "includeSubcompartments", "lifecycleState", "limit", "page"); err != nil {
		return oci.Reply{}, err
	}
	compartment, err := oci.Required(q, "compartmentId")
	if err != nil {
		return oci.Reply{}, err
	}
	sub, _, err := oci.Bool(q, "includeSubcompartments")
	if err != nil {
		return oci.Reply{}, err
	}
	if err := oci.OneOf(q, "lifecycleState", "ACTIVE", "INACTIVE", "DELETING", "DELETED"); err != nil {
		return oci.Reply{}, err
	}
	pg, err := oci.ParsePage(q, 1000)
	if err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.compartmentExists(compartment) {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, compartment, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	var items []*namespace
	for _, ns := range s.namespaces {
		in := ns.CompartmentID == compartment || (sub && s.within(ns.CompartmentID, compartment))
		if !in || (q.Get("lifecycleState") != "" && lifecycle(ns.Retired) != q.Get("lifecycleState")) {
			continue
		}
		items = append(items, ns)
	}
	page, next := oci.Paginate(items, func(ns *namespace) oci.Key {
		return oci.Key{Time: ns.TimeCreated, Name: ns.Name, ID: ns.ID}
	}, oci.Order{ByName: true}, pg)
	out := make([]tagNamespaceView, len(page))
	for i, ns := range page {
		out[i] = ns.view()
	}
	return oci.Reply{Status: http.StatusOK, Body: out, NextPage: next}, nil
}

func (s *Server) getTagNamespace(c *oci.Call) (oci.Reply, *oci.Error) {
	id := c.R.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	ns, ok := s.namespaces[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	return oci.Reply{Status: http.StatusOK, Body: ns.view()}, nil
}

type tagView struct {
	CompartmentID  string            `json:"compartmentId"`
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	FreeformTags   map[string]string `json:"freeformTags"`
	DefinedTags    oci.DefinedTags   `json:"definedTags"`
	IsRetired      bool              `json:"isRetired"`
	LifecycleState string            `json:"lifecycleState"`
	TimeCreated    time.Time         `json:"timeCreated"`
	IsCostTracking bool              `json:"isCostTracking"`
}

func (s *Server) listTags(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "lifecycleState", "limit", "page"); err != nil {
		return oci.Reply{}, err
	}
	if err := oci.OneOf(q, "lifecycleState", "ACTIVE", "INACTIVE", "DELETING", "DELETED"); err != nil {
		return oci.Reply{}, err
	}
	page, err := oci.ParsePage(q, 1000)
	if err != nil {
		return oci.Reply{}, err
	}
	id := c.R.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	ns, ok := s.namespaces[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	var items []tagView
	if q.Get("lifecycleState") == "" || q.Get("lifecycleState") == lifecycle(ns.Retired) {
		for i, name := range ns.Tags {
			items = append(items, tagView{
				CompartmentID: ns.CompartmentID, ID: ns.tagIDs[i],
				Name: name, FreeformTags: map[string]string{}, DefinedTags: oci.DefinedTags{},
				IsRetired: ns.Retired, LifecycleState: lifecycle(ns.Retired), TimeCreated: ns.TimeCreated,
			})
		}
	}
	out, next := oci.Paginate(items, func(v tagView) oci.Key {
		return oci.Key{Time: v.TimeCreated, Name: v.Name, ID: v.ID}
	}, oci.Order{ByName: true}, page)
	return oci.Reply{Status: http.StatusOK, Body: out, NextPage: next}, nil
}
