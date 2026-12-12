package filestorage

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/squall/internal/oci"
)

// Export makes a file system reachable at a path of a mount target's export
// set.
type Export struct {
	ID                      string          `json:"id"`
	ExportSetID             string          `json:"exportSetId"`
	FileSystemID            string          `json:"fileSystemId"`
	Path                    string          `json:"path"`
	LifecycleState          string          `json:"lifecycleState"`
	TimeCreated             time.Time       `json:"timeCreated"`
	ExportOptions           []ClientOptions `json:"exportOptions"`
	IsIdmapGroupsForSysAuth bool            `json:"isIdmapGroupsForSysAuth"`

	compartment string
}

// ClientOptions are the NFS options of an export for the clients in a
// source CIDR block.
type ClientOptions struct {
	Source                      string   `json:"source"`
	RequirePrivilegedSourcePort bool     `json:"requirePrivilegedSourcePort"`
	Access                      string   `json:"access"`
	IdentitySquash              string   `json:"identitySquash"`
	AnonymousUID                int64    `json:"anonymousUid"`
	AnonymousGID                int64    `json:"anonymousGid"`
	IsAnonymousAccessAllowed    bool     `json:"isAnonymousAccessAllowed"`
	AllowedAuth                 []string `json:"allowedAuth"`
}

func (x *Export) clone() Export {
	out := *x
	out.ExportOptions = make([]ClientOptions, len(x.ExportOptions))
	for i, o := range x.ExportOptions {
		o.AllowedAuth = slices.Clone(o.AllowedAuth)
		out.ExportOptions[i] = o
	}
	return out
}

type clientOptionsRequest struct {
	Source                      *string  `json:"source"`
	RequirePrivilegedSourcePort *bool    `json:"requirePrivilegedSourcePort"`
	Access                      *string  `json:"access"`
	IdentitySquash              *string  `json:"identitySquash"`
	AnonymousUID                *int64   `json:"anonymousUid"`
	AnonymousGID                *int64   `json:"anonymousGid"`
	IsAnonymousAccessAllowed    *bool    `json:"isAnonymousAccessAllowed"`
	AllowedAuth                 []string `json:"allowedAuth"`
}

// exportOptions fills in OCI's defaults for the options of an export.
func exportOptions(req *[]clientOptionsRequest) ([]ClientOptions, *oci.Error) {
	if req == nil {
		return []ClientOptions{{Source: "0.0.0.0/0", Access: "READ_WRITE", IdentitySquash: "NONE", AnonymousUID: 65534, AnonymousGID: 65534, AllowedAuth: []string{"SYS"}}}, nil
	}
	if len(*req) > 100 {
		return nil, oci.LimitExceeded("An export can have at most 100 client options.")
	}
	out := make([]ClientOptions, 0, len(*req))
	for _, r := range *req {
		o := ClientOptions{
			Source: deref(r.Source), RequirePrivilegedSourcePort: deref(r.RequirePrivilegedSourcePort),
			Access: deref(r.Access), IdentitySquash: deref(r.IdentitySquash), AnonymousUID: 65534, AnonymousGID: 65534,
			IsAnonymousAccessAllowed: deref(r.IsAnonymousAccessAllowed), AllowedAuth: []string{"SYS"},
		}
		if o.Source == "" {
			return nil, oci.MissingParameter("exportOptions.source")
		}
		if !validSource(o.Source) {
			return nil, oci.InvalidParameter("The export option source %q is not an IPv4 address or CIDR block.", o.Source)
		}
		if o.Access == "" {
			o.Access = "READ_WRITE"
		}
		if o.IdentitySquash == "" {
			o.IdentitySquash = "NONE"
		}
		switch {
		case o.Access != "READ_WRITE" && o.Access != "READ_ONLY":
			return nil, oci.InvalidParameter("Invalid access %q.", o.Access)
		case !slices.Contains([]string{"NONE", "ROOT", "ALL"}, o.IdentitySquash):
			return nil, oci.InvalidParameter("Invalid identitySquash %q.", o.IdentitySquash)
		case r.AllowedAuth != nil && !slices.Equal(r.AllowedAuth, []string{"SYS"}):
			return nil, oci.InvalidParameter("squall: allowedAuth other than SYS is not supported.")
		}
		if r.AnonymousUID != nil {
			o.AnonymousUID = *r.AnonymousUID
		}
		if r.AnonymousGID != nil {
			o.AnonymousGID = *r.AnonymousGID
		}
		out = append(out, o)
	}
	return out, nil
}

func (s *Server) createExport(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		ExportSetID             *string                 `json:"exportSetId"`
		FileSystemID            *string                 `json:"fileSystemId"`
		Path                    *string                 `json:"path"`
		ExportOptions           *[]clientOptionsRequest `json:"exportOptions"`
		Locks                   []any                   `json:"locks"`
		IsIdmapGroupsForSysAuth *bool                   `json:"isIdmapGroupsForSysAuth"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	if req.Locks != nil || deref(req.IsIdmapGroupsForSysAuth) {
		return oci.Reply{}, oci.InvalidParameter("squall: locks and ID mapping are not supported.")
	}
	setID, fsID, path := deref(req.ExportSetID), deref(req.FileSystemID), deref(req.Path)
	switch {
	case setID == "":
		return oci.Reply{}, oci.MissingParameter("exportSetId")
	case fsID == "":
		return oci.Reply{}, oci.MissingParameter("fileSystemId")
	case path == "":
		return oci.Reply{}, oci.MissingParameter("path")
	case !strings.HasPrefix(path, "/") || (len(path) > 1 && strings.HasSuffix(path, "/")) || strings.Contains(path, "//") || len(path) > 1024:
		return oci.Reply{}, oci.InvalidParameter("The export path %q must start with /, hold no empty segments and not end with /.", path)
	}
	opts, err := exportOptions(req.ExportOptions)
	if err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	set, ok := s.exportSets[setID]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	fs, ok := s.fileSystems[fsID]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, setID, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	switch {
	case !equalFold(set.ad, fs.val.AvailabilityDomain):
		return oci.Reply{}, oci.InvalidParameter("The file system %s is in %s and the export set %s in %s.", fsID, fs.val.AvailabilityDomain, setID, set.ad)
	case fs.val.LifecycleState != "ACTIVE":
		return oci.Reply{}, oci.IncorrectState("The file system %s is %s.", fsID, fs.val.LifecycleState)
	}
	if mt := s.mountTargets[set.mountTarget]; mt.val.LifecycleState != "ACTIVE" {
		return oci.Reply{}, oci.IncorrectState("The mount target %s is %s.", mt.val.ID, mt.val.LifecycleState)
	}
	if other := s.liveExport(func(x *Export) bool { return x.ExportSetID == setID && x.Path == path }); other != "" {
		return oci.Reply{}, oci.Conflict("The path %s is already used by the export %s in the export set %s.", path, other, setID)
	}
	e := &entry[Export]{etag: s.etag(), val: Export{
		ID: s.newID("export"), ExportSetID: setID, FileSystemID: fsID, Path: path, LifecycleState: "CREATING",
		TimeCreated: s.stamp(), ExportOptions: opts, compartment: set.compartment,
	}}
	s.exports[e.val.ID] = e
	reply := oci.Reply{Status: http.StatusOK, Body: e.val.clone(), ETag: e.etag}
	e.pending.Begin(s.settleAfter, func() {
		e.val.LifecycleState, e.etag = "ACTIVE", s.etag()
		if c.Fail != nil {
			e.val.LifecycleState, e.gone = "DELETED", s.now()
		}
	})
	return reply, nil
}

func (s *Server) getExport(c *oci.Call) (oci.Reply, *oci.Error) {
	id := c.R.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.exports[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, e.val.ExportSetID, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	e.pending.Observe()
	return oci.Reply{Status: http.StatusOK, Body: e.val.clone(), ETag: e.etag}, nil
}

type exportSummary struct {
	ID                      string    `json:"id"`
	ExportSetID             string    `json:"exportSetId"`
	FileSystemID            string    `json:"fileSystemId"`
	Path                    string    `json:"path"`
	LifecycleState          string    `json:"lifecycleState"`
	TimeCreated             time.Time `json:"timeCreated"`
	IsIdmapGroupsForSysAuth bool      `json:"isIdmapGroupsForSysAuth"`
}

func (s *Server) listExports(c *oci.Call) (oci.Reply, *oci.Error) {
	lq, err := parseList(c, false, "PATH", []string{"CREATING", "ACTIVE", "DELETING", "DELETED"}, "exportSetId", "fileSystemId")
	if err != nil {
		return oci.Reply{}, err
	}
	q := c.R.URL.Query()
	setID, fsID := q.Get("exportSetId"), q.Get("fileSystemId")
	if lq.compartment == "" && setID == "" && fsID == "" {
		return oci.Reply{}, oci.MissingParameter("compartmentId")
	}
	resource := cmpOr(lq.compartment, setID, fsID)
	if lq.compartment != "" {
		if err := s.checkCompartment(lq.compartment); err != nil {
			return oci.Reply{}, err
		}
	}
	if c.Check(s.policy, resource, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []*entry[Export]
	for _, e := range s.exports {
		x := &e.val
		if (setID != "" && x.ExportSetID != setID) || (fsID != "" && x.FileSystemID != fsID) || (lq.id != "" && x.ID != lq.id) ||
			(lq.compartment != "" && x.compartment != lq.compartment) {
			continue
		}
		e.pending.Observe()
		if lq.state == "" || x.LifecycleState == lq.state {
			items = append(items, e)
		}
	}
	page, next := oci.Paginate(items, func(e *entry[Export]) oci.Key {
		return oci.Key{Time: e.val.TimeCreated, Name: e.val.Path, ID: e.val.ID}
	}, lq.order, lq.page)
	out := make([]exportSummary, len(page))
	for i, e := range page {
		x := e.val
		out[i] = exportSummary{ID: x.ID, ExportSetID: x.ExportSetID, FileSystemID: x.FileSystemID, Path: x.Path, LifecycleState: x.LifecycleState, TimeCreated: x.TimeCreated}
	}
	return oci.Reply{Status: http.StatusOK, Body: out, NextPage: next}, nil
}

func (s *Server) deleteExport(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "isLockOverride"); err != nil {
		return oci.Reply{}, err
	}
	id := c.R.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.exports[id]
	if !ok {
		return oci.Reply{}, oci.NotFound()
	}
	if c.Check(s.policy, e.val.ExportSetID, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	return s.remove(c, lifecycleOf(e, &e.val.LifecycleState), nil)
}

func cmpOr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
