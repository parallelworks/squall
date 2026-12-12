package objectstorage

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/squall/internal/oci"
)

// PreauthenticatedRequest is a pre-authenticated request on a bucket or its
// objects.
type PreauthenticatedRequest struct {
	ID                  string    `json:"id"`
	Name                string    `json:"name"`
	AccessURI           string    `json:"accessUri,omitempty"`
	ObjectName          string    `json:"objectName,omitempty"`
	BucketListingAction string    `json:"bucketListingAction,omitempty"`
	AccessType          string    `json:"accessType"`
	TimeExpires         time.Time `json:"timeExpires"`
	TimeCreated         time.Time `json:"timeCreated"`
	FullPath            string    `json:"fullPath,omitempty"`
}

var accessTypes = []string{"ObjectRead", "ObjectWrite", "ObjectReadWrite", "AnyObjectWrite", "AnyObjectRead", "AnyObjectReadWrite"}

func (s *Server) createPAR(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		Name                *string    `json:"name"`
		AccessType          *string    `json:"accessType"`
		TimeExpires         *time.Time `json:"timeExpires"`
		ObjectName          *string    `json:"objectName"`
		BucketListingAction *string    `json:"bucketListingAction"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	switch {
	case deref(req.Name) == "":
		return oci.Reply{}, oci.MissingParameter("name")
	case req.AccessType == nil:
		return oci.Reply{}, oci.MissingParameter("accessType")
	case !slices.Contains(accessTypes, *req.AccessType):
		return oci.Reply{}, oci.InvalidParameter("Invalid accessType %q.", *req.AccessType)
	case req.TimeExpires == nil:
		return oci.Reply{}, oci.MissingParameter("timeExpires")
	case strings.HasPrefix(*req.AccessType, "Object") && deref(req.ObjectName) == "":
		return oci.Reply{}, oci.InvalidParameter("The access type %s needs an objectName.", *req.AccessType)
	}
	listing := cmp.Or(deref(req.BucketListingAction), "Deny")
	switch listing {
	case "Deny":
	case "ListObjects":
		if *req.AccessType != "AnyObjectRead" && *req.AccessType != "AnyObjectReadWrite" {
			return oci.Reply{}, oci.InvalidParameter("bucketListingAction ListObjects needs the access type AnyObjectRead or AnyObjectReadWrite.")
		}
	default:
		return oci.Reply{}, oci.InvalidParameter("Invalid bucketListingAction %q.", listing)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.bucketFor(c)
	if err != nil {
		return oci.Reply{}, err
	}
	now := s.stamp()
	if !req.TimeExpires.After(now) {
		return oci.Reply{}, oci.InvalidParameter("timeExpires %s is not in the future.", req.TimeExpires.Format(time.RFC3339))
	}
	s.nextID++
	id := sha256.Sum256(fmt.Appendf(nil, "par/%s/%d", b.ID, s.nextID))
	uri := sha256.Sum256(fmt.Appendf(nil, "uri/%s/%d", b.ID, s.nextID))
	par := PreauthenticatedRequest{
		ID: base64.RawURLEncoding.EncodeToString(id[:]), Name: *req.Name, ObjectName: deref(req.ObjectName), BucketListingAction: listing,
		AccessType: *req.AccessType, TimeExpires: oci.Stamp(*req.TimeExpires), TimeCreated: now,
	}
	par.AccessURI = "/p/" + base64.RawURLEncoding.EncodeToString(uri[:]) + "/n/" + s.namespace + "/b/" + b.Name + "/o/"
	if strings.HasPrefix(par.AccessType, "Object") {
		par.AccessURI += par.ObjectName
	}
	par.FullPath = "https://" + s.Host() + par.AccessURI
	b.pars[par.ID] = par
	return oci.Reply{Status: http.StatusOK, Body: par}, nil
}

func summary(p PreauthenticatedRequest) PreauthenticatedRequest {
	p.AccessURI, p.FullPath = "", ""
	return p
}

func (s *Server) getPAR(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.bucketFor(c)
	if err != nil {
		return oci.Reply{}, err
	}
	p, ok := b.pars[c.R.PathValue("par")]
	if !ok {
		return oci.Reply{}, parNotFound(c.R.PathValue("par"))
	}
	return oci.Reply{Status: http.StatusOK, Body: summary(p)}, nil
}

func (s *Server) listPARs(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "objectNamePrefix", "limit", "page"); err != nil {
		return oci.Reply{}, err
	}
	page, err := oci.ParsePage(q, maxList)
	if err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.bucketFor(c)
	if err != nil {
		return oci.Reply{}, err
	}
	var items []PreauthenticatedRequest
	for _, p := range b.pars {
		if strings.HasPrefix(p.ObjectName, q.Get("objectNamePrefix")) {
			items = append(items, summary(p))
		}
	}
	out, next := oci.Paginate(items, func(p PreauthenticatedRequest) oci.Key { return oci.Key{Name: p.Name, ID: p.ID} }, oci.Order{ByName: true}, page)
	return oci.Reply{Status: http.StatusOK, Body: out, NextPage: next}, nil
}

func (s *Server) deletePAR(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.bucketFor(c)
	if err != nil {
		return oci.Reply{}, err
	}
	id := c.R.PathValue("par")
	if _, ok := b.pars[id]; !ok {
		return oci.Reply{}, parNotFound(id)
	}
	delete(b.pars, id)
	return oci.Reply{Status: http.StatusNoContent}, nil
}
