package objectstorage

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/parallelworks/squall/internal/oci"
)

// Bucket is a bucket of objects.
type Bucket struct {
	Namespace           string            `json:"namespace"`
	Name                string            `json:"name"`
	ID                  string            `json:"id"`
	CompartmentID       string            `json:"compartmentId"`
	Metadata            map[string]string `json:"metadata"`
	CreatedBy           string            `json:"createdBy"`
	TimeCreated         time.Time         `json:"timeCreated"`
	Etag                string            `json:"etag"`
	PublicAccessType    string            `json:"publicAccessType"`
	StorageTier         string            `json:"storageTier"`
	ObjectEventsEnabled bool              `json:"objectEventsEnabled"`
	Versioning          string            `json:"versioning"`
	AutoTiering         string            `json:"autoTiering,omitempty"`
	ReplicationEnabled  bool              `json:"replicationEnabled"`
	IsReadOnly          bool              `json:"isReadOnly"`
	FreeformTags        map[string]string `json:"freeformTags"`
	DefinedTags         oci.DefinedTags   `json:"definedTags"`
	ApproximateCount    *int64            `json:"approximateCount,omitempty"`
	ApproximateSize     *int64            `json:"approximateSize,omitempty"`
}

type bucket struct {
	Bucket
	objects map[string]*Object
	// names are the objects' names, sorted.
	names []string
	pars  map[string]PreauthenticatedRequest
}

func (b *bucket) clone() Bucket {
	out := b.Bucket
	out.Metadata = oci.CloneFreeform(b.Metadata)
	out.FreeformTags = oci.CloneFreeform(b.FreeformTags)
	out.DefinedTags = oci.CloneDefined(b.DefinedTags)
	return out
}

var publicAccessTypes = []string{"NoPublicAccess", "ObjectRead", "ObjectReadWithoutList"}

func validBucketName(name string) bool {
	return name != "" && len(name) <= 256 && !strings.ContainsFunc(name, func(r rune) bool {
		return !isLetterOrDigit(r) && r != '-' && r != '_' && r != '.'
	})
}

func isLetterOrDigit(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// bucketOptions are the fields of a create or update the stand-in models
// only as their defaults.
type bucketOptions struct {
	StorageTier         *string `json:"storageTier"`
	ObjectEventsEnabled *bool   `json:"objectEventsEnabled"`
	KmsKeyID            *string `json:"kmsKeyId"`
	IsBucketKeyEnabled  *bool   `json:"isBucketKeyEnabled"`
	Versioning          *string `json:"versioning"`
	AutoTiering         *string `json:"autoTiering"`
	BucketScope         *string `json:"bucketScope"`
}

func (o bucketOptions) check() *oci.Error {
	switch {
	case o.StorageTier != nil && *o.StorageTier != "Standard":
		return oci.InvalidParameter("squall: storageTier %q is not supported; only Standard is.", *o.StorageTier)
	case o.ObjectEventsEnabled != nil && *o.ObjectEventsEnabled:
		return oci.InvalidParameter("squall: object events are not supported.")
	case o.KmsKeyID != nil || (o.IsBucketKeyEnabled != nil && *o.IsBucketKeyEnabled):
		return oci.InvalidParameter("squall: customer-managed keys are not supported.")
	case o.Versioning != nil && *o.Versioning != "Disabled":
		return oci.InvalidParameter("squall: versioning %q is not supported.", *o.Versioning)
	case o.AutoTiering != nil && *o.AutoTiering != "Disabled":
		return oci.InvalidParameter("squall: autoTiering %q is not supported.", *o.AutoTiering)
	case o.BucketScope != nil:
		return oci.InvalidParameter("squall: bucketScope is not supported.")
	}
	return nil
}

func (s *Server) createBucket(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		bucketOptions
		Name             *string           `json:"name"`
		CompartmentID    *string           `json:"compartmentId"`
		Metadata         map[string]string `json:"metadata"`
		PublicAccessType *string           `json:"publicAccessType"`
		FreeformTags     map[string]string `json:"freeformTags"`
		DefinedTags      oci.DefinedTags   `json:"definedTags"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	if err := s.checkNamespace(c); err != nil {
		return oci.Reply{}, err
	}
	name, compartment := deref(req.Name), deref(req.CompartmentID)
	switch {
	case req.Name == nil:
		return oci.Reply{}, oci.MissingParameter("name")
	case !validBucketName(name):
		return oci.Reply{}, oci.Errorf(http.StatusBadRequest, "InvalidBucketName", "The bucket name '%s' is not valid: use 1 to 256 letters, digits, hyphens, underscores and periods.", name)
	case compartment == "":
		return oci.Reply{}, oci.MissingParameter("compartmentId")
	}
	access := cmp.Or(deref(req.PublicAccessType), "NoPublicAccess")
	if !slices.Contains(publicAccessTypes, access) {
		return oci.Reply{}, oci.InvalidParameter("Invalid publicAccessType %q.", access)
	}
	if err := req.check(); err != nil {
		return oci.Reply{}, err
	}
	if err := s.checkCompartment(compartment); err != nil {
		return oci.Reply{}, err
	}
	var extra []string
	if access != "NoPublicAccess" {
		extra = append(extra, "BUCKET_UPDATE")
	}
	if c.Check(s.policy, compartment, need(c.Method, extra...)...) != nil {
		return oci.Reply{}, refused()
	}
	if err := s.checkTags(c, compartment, req.FreeformTags, req.DefinedTags); err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.buckets[name]; ok {
		return oci.Reply{}, oci.Errorf(http.StatusConflict, "BucketAlreadyExists", "Either the bucket '%s' in namespace '%s' already exists or you are not authorized to create it", name, s.namespace)
	}
	b := &bucket{
		objects: map[string]*Object{}, pars: map[string]PreauthenticatedRequest{},
	}
	b.Bucket = Bucket{
		Namespace: s.namespace, Name: name, ID: s.newID("bucket"), CompartmentID: compartment, Metadata: oci.CloneFreeform(req.Metadata),
		CreatedBy: cmp.Or(c.Principal.User, "squall"), TimeCreated: s.stamp(), Etag: s.etag(), PublicAccessType: access,
		StorageTier: "Standard", Versioning: "Disabled", FreeformTags: oci.CloneFreeform(req.FreeformTags), DefinedTags: oci.CloneDefined(req.DefinedTags),
	}
	s.buckets[name] = b
	return oci.Reply{Status: http.StatusOK, Body: b.clone(), ETag: b.Etag, Header: map[string]string{"Location": "/n/" + s.namespace + "/b/" + name}}, nil
}

func (s *Server) getBucket(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "fields"); err != nil {
		return oci.Reply{}, err
	}
	fields, err := csv(q.Get("fields"), "approximateCount", "approximateSize", "autoTiering")
	if err != nil {
		return oci.Reply{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.bucketFor(c)
	if err != nil {
		return oci.Reply{}, err
	}
	if err := ifMatch(c, b.Etag); err != nil {
		return oci.Reply{}, err
	}
	if m := c.R.Header.Get("If-None-Match"); m != "" && (m == "*" || m == b.Etag) {
		return oci.Reply{Status: http.StatusNotModified, ETag: b.Etag}, nil
	}
	out := b.clone()
	if slices.Contains(fields, "approximateCount") {
		out.ApproximateCount = new(int64(len(b.objects)))
	}
	if slices.Contains(fields, "approximateSize") {
		var size int64
		for _, o := range b.objects {
			size += o.Size
		}
		out.ApproximateSize = &size
	}
	if slices.Contains(fields, "autoTiering") {
		out.AutoTiering = "Disabled"
	}
	return oci.Reply{Status: http.StatusOK, Body: out, ETag: b.Etag}, nil
}

// csv splits a comma-separated parameter, refusing a value allowed does not
// name.
func csv(v string, allowed ...string) ([]string, *oci.Error) {
	if v == "" {
		return nil, nil
	}
	parts := strings.Split(v, ",")
	for _, p := range parts {
		if !slices.Contains(allowed, p) {
			return nil, oci.InvalidParameter("Invalid field %q; fields may be %s.", p, strings.Join(allowed, ", "))
		}
	}
	return parts, nil
}

type bucketSummary struct {
	Namespace     string            `json:"namespace"`
	Name          string            `json:"name"`
	CompartmentID string            `json:"compartmentId"`
	CreatedBy     string            `json:"createdBy"`
	TimeCreated   time.Time         `json:"timeCreated"`
	Etag          string            `json:"etag"`
	FreeformTags  map[string]string `json:"freeformTags,omitempty"`
	DefinedTags   oci.DefinedTags   `json:"definedTags,omitempty"`
}

func (s *Server) listBuckets(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "compartmentId", "limit", "page", "fields"); err != nil {
		return oci.Reply{}, err
	}
	compartment, err := oci.Required(q, "compartmentId")
	if err != nil {
		return oci.Reply{}, err
	}
	fields, err := csv(q.Get("fields"), "tags")
	if err != nil {
		return oci.Reply{}, err
	}
	page, err := oci.ParsePage(q, maxList)
	if err != nil {
		return oci.Reply{}, err
	}
	if err := s.checkNamespace(c); err != nil {
		return oci.Reply{}, err
	}
	if err := s.checkCompartment(compartment); err != nil {
		return oci.Reply{}, err
	}
	if c.Check(s.policy, compartment, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var items []*bucket
	for _, b := range s.buckets {
		if b.CompartmentID == compartment {
			items = append(items, b)
		}
	}
	got, next := oci.Paginate(items, func(b *bucket) oci.Key { return oci.Key{Name: b.Name, ID: b.ID} }, oci.Order{ByName: true}, page)
	out := make([]bucketSummary, len(got))
	for i, b := range got {
		out[i] = bucketSummary{Namespace: b.Namespace, Name: b.Name, CompartmentID: b.CompartmentID, CreatedBy: b.CreatedBy, TimeCreated: b.TimeCreated, Etag: b.Etag}
		if len(fields) > 0 {
			out[i].FreeformTags, out[i].DefinedTags = oci.CloneFreeform(b.FreeformTags), oci.CloneDefined(b.DefinedTags)
		}
	}
	return oci.Reply{Status: http.StatusOK, Body: out, NextPage: next}, nil
}

func (s *Server) updateBucket(c *oci.Call) (oci.Reply, *oci.Error) {
	var req struct {
		bucketOptions
		Namespace        *string           `json:"namespace"`
		CompartmentID    *string           `json:"compartmentId"`
		Name             *string           `json:"name"`
		Metadata         map[string]string `json:"metadata"`
		PublicAccessType *string           `json:"publicAccessType"`
		FreeformTags     map[string]string `json:"freeformTags"`
		DefinedTags      oci.DefinedTags   `json:"definedTags"`
	}
	if err := oci.Decode(c.Body, &req); err != nil {
		return oci.Reply{}, err
	}
	if err := req.check(); err != nil {
		return oci.Reply{}, err
	}
	if req.PublicAccessType != nil && !slices.Contains(publicAccessTypes, *req.PublicAccessType) {
		return oci.Reply{}, oci.InvalidParameter("Invalid publicAccessType %q.", *req.PublicAccessType)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.bucketFor(c)
	if err != nil {
		return oci.Reply{}, err
	}
	switch {
	case req.Namespace != nil && *req.Namespace != s.namespace:
		return oci.Reply{}, oci.InvalidParameter("The namespace %q in the body is not the bucket's.", *req.Namespace)
	case req.Name != nil && *req.Name != b.Name:
		return oci.Reply{}, oci.InvalidParameter("squall: renaming a bucket is not supported.")
	case req.CompartmentID != nil && *req.CompartmentID != b.CompartmentID:
		return oci.Reply{}, oci.InvalidParameter("squall: moving a bucket to another compartment is not supported.")
	}
	if err := ifMatch(c, b.Etag); err != nil {
		return oci.Reply{}, err
	}
	if err := s.checkTags(c, b.CompartmentID, req.FreeformTags, req.DefinedTags); err != nil {
		return oci.Reply{}, err
	}
	if req.Metadata != nil {
		b.Metadata = oci.CloneFreeform(req.Metadata)
	}
	if req.PublicAccessType != nil {
		b.PublicAccessType = *req.PublicAccessType
	}
	if req.FreeformTags != nil {
		b.FreeformTags = oci.CloneFreeform(req.FreeformTags)
	}
	if req.DefinedTags != nil {
		b.DefinedTags = oci.CloneDefined(req.DefinedTags)
	}
	b.Etag = s.etag()
	return oci.Reply{Status: http.StatusOK, Body: b.clone(), ETag: b.Etag}, nil
}

func (s *Server) deleteBucket(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.bucketFor(c)
	if err != nil {
		return oci.Reply{}, err
	}
	if err := ifMatch(c, b.Etag); err != nil {
		return oci.Reply{}, err
	}
	if len(b.pars) > 0 {
		return oci.Reply{}, oci.Errorf(http.StatusConflict, "PreauthenticatedRequestStillExists",
			"Bucket named '%s' has pre-authenticated requests. Delete all pre-authenticated requests first.", b.Name)
	}
	if len(b.objects) > 0 {
		return oci.Reply{}, oci.Errorf(http.StatusConflict, "BucketNotEmpty", "Bucket named '%s' is not empty. Delete all objects first.", b.Name)
	}
	delete(s.buckets, b.Name)
	return oci.Reply{Status: http.StatusNoContent}, nil
}

func (s *Server) getNamespace(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "compartmentId"); err != nil {
		return oci.Reply{}, err
	}
	resource := s.namespace
	if compartment := q.Get("compartmentId"); compartment != "" {
		if err := s.checkCompartment(compartment); err != nil {
			return oci.Reply{}, err
		}
		resource = compartment
	}
	if c.Check(s.policy, resource, need(c.Method)...) != nil {
		return oci.Reply{}, refused()
	}
	return oci.Reply{Status: http.StatusOK, Body: s.namespace}, nil
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
