package filestorage

import (
	"net/http"
	"time"

	"github.com/parallelworks/squall/internal/oci"
)

var states = []string{"CREATING", "ACTIVE", "UPDATING", "DELETING", "DELETED", "FAILED"}

// FileSystem is a file system.
type FileSystem struct {
	ID                 string            `json:"id"`
	CompartmentID      string            `json:"compartmentId"`
	DisplayName        string            `json:"displayName"`
	AvailabilityDomain string            `json:"availabilityDomain"`
	LifecycleState     string            `json:"lifecycleState"`
	TimeCreated        time.Time         `json:"timeCreated"`
	MeteredBytes       int64             `json:"meteredBytes"`
	IsCloneParent      bool              `json:"isCloneParent"`
	IsHydrated         bool              `json:"isHydrated"`
	FreeformTags       map[string]string `json:"freeformTags"`
	DefinedTags        oci.DefinedTags   `json:"definedTags"`
}

func (f *FileSystem) clone() FileSystem {
	out := *f
	out.FreeformTags = oci.CloneFreeform(f.FreeformTags)
	out.DefinedTags = oci.CloneDefined(f.DefinedTags)
	return out
}

func (s *Server) createFileSystem(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		AvailabilityDomain         *string           `json:"availabilityDomain"`
		CompartmentID              *string           `json:"compartmentId"`
		DisplayName                *string           `json:"displayName"`
		FreeformTags               map[string]string `json:"freeformTags"`
		DefinedTags                oci.DefinedTags   `json:"definedTags"`
		Locks                      []any             `json:"locks"`
		KmsKeyID                   *string           `json:"kmsKeyId"`
		SourceSnapshotID           *string           `json:"sourceSnapshotId"`
		CloneAttachStatus          *string           `json:"cloneAttachStatus"`
		FilesystemSnapshotPolicyID *string           `json:"filesystemSnapshotPolicyId"`
		AreQuotaRulesEnabled       *bool             `json:"areQuotaRulesEnabled"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	if req.Locks != nil || req.KmsKeyID != nil || req.SourceSnapshotID != nil || req.CloneAttachStatus != nil ||
		req.FilesystemSnapshotPolicyID != nil || deref(req.AreQuotaRulesEnabled) {
		return oci.Reply{}, oci.InvalidParameter("squall: locks, customer-managed keys, clones, snapshot policies and quota rules are not supported.")
	}
	compartment := deref(req.CompartmentID)
	switch {
	case compartment == "":
		return oci.Reply{}, oci.MissingParameter("compartmentId")
	case deref(req.AvailabilityDomain) == "":
		return oci.Reply{}, oci.MissingParameter("availabilityDomain")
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
	e := &entry[FileSystem]{etag: s.etag(), val: FileSystem{
		ID: s.newID("filesystem"), CompartmentID: compartment, AvailabilityDomain: ad, LifecycleState: "CREATING", TimeCreated: now,
		DisplayName: deref(req.DisplayName), IsHydrated: true,
		FreeformTags: oci.CloneFreeform(req.FreeformTags), DefinedTags: oci.CloneDefined(req.DefinedTags),
	}}
	if e.val.DisplayName == "" {
		e.val.DisplayName = "FileSystem-" + now.Format("20060102-1504-05")
	}
	s.fileSystems[e.val.ID] = e
	reply := oci.Reply{Status: http.StatusOK, Body: e.val.clone(), ETag: e.etag}
	e.pending.Begin(s.settleAfter, func() {
		e.val.LifecycleState, e.etag = "ACTIVE", s.etag()
		if c.Fail != nil {
			e.val.LifecycleState = "FAILED"
		}
	})
	return reply, nil
}

func (s *Server) getFileSystem(c *oci.Call) (oci.Reply, *oci.Error) {
	id := c.R.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.fileSystems[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	e.pending.Observe()
	return oci.Reply{Status: http.StatusOK, Body: e.val.clone(), ETag: e.etag}, nil
}

func (s *Server) listFileSystems(c *oci.Call) (oci.Reply, *oci.Error) {
	lq, err := parseList(c, true, "DISPLAYNAME", states, "sourceSnapshotId", "parentFileSystemId", "filesystemSnapshotPolicyId")
	if err != nil {
		return oci.Reply{}, err
	}
	q := c.R.URL.Query()
	if q.Has("sourceSnapshotId") || q.Has("parentFileSystemId") || q.Has("filesystemSnapshotPolicyId") {
		return oci.Reply{}, oci.InvalidParameter("squall: snapshots, clones and snapshot policies are not supported.")
	}
	if err := s.checkCompartment(lq.compartment); err != nil {
		return oci.Reply{}, err
	}
	if c.Check(s.policy, lq.compartment, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []*entry[FileSystem]
	for _, e := range s.fileSystems {
		f := &e.val
		if f.CompartmentID != lq.compartment || !equalFold(f.AvailabilityDomain, lq.ad) || (lq.name != "" && f.DisplayName != lq.name) || (lq.id != "" && f.ID != lq.id) {
			continue
		}
		e.pending.Observe()
		if lq.state == "" || f.LifecycleState == lq.state {
			items = append(items, e)
		}
	}
	page, next := oci.Paginate(items, func(e *entry[FileSystem]) oci.Key {
		return oci.Key{Time: e.val.TimeCreated, Name: e.val.DisplayName, ID: e.val.ID}
	}, lq.order, lq.page)
	out := make([]FileSystem, len(page))
	for i, e := range page {
		out[i] = e.val.clone()
	}
	return oci.Reply{Status: http.StatusOK, Body: out, NextPage: next}, nil
}

func (s *Server) deleteFileSystem(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "isLockOverride", "canDetachChildFileSystem"); err != nil {
		return oci.Reply{}, err
	}
	for _, name := range []string{"isLockOverride", "canDetachChildFileSystem"} {
		if _, _, err := oci.Bool(q, name); err != nil {
			return oci.Reply{}, err
		}
	}
	id := c.R.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.fileSystems[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, id, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	if ex := s.liveExport(func(x *Export) bool { return x.FileSystemID == id }); ex != "" && e.val.LifecycleState != "DELETED" {
		return oci.Reply{}, oci.Conflict("The file system %s is exported by %s; delete its exports first.", id, ex)
	}
	return s.remove(c, lifecycleOf(e, &e.val.LifecycleState), nil)
}

// liveExport returns the lowest OCID of an export match accepts that is not
// DELETED, or "". The caller holds s.mu.
func (s *Server) liveExport(match func(*Export) bool) string {
	best := ""
	for id, e := range s.exports {
		if e.val.LifecycleState != "DELETED" && match(&e.val) && (best == "" || id < best) {
			best = id
		}
	}
	return best
}
