package objectstorage

import (
	"crypto/md5" //nolint:gosec // Object Storage reports MD5 digests of content; nothing here relies on them for security.
	"encoding/base64"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/parallelworks/squall/internal/oci"
)

// Object is an object in a bucket.
type Object struct {
	Name string
	Data []byte
	Size int64
	// MD5 is the base64 MD5 digest of Data.
	MD5         string
	ETag        string
	ContentType string
	// Metadata is the object's opc-meta-* headers, keyed without the prefix.
	Metadata     map[string]string
	TimeCreated  time.Time
	TimeModified time.Time
}

func (o *Object) clone() Object {
	out := *o
	out.Data = slices.Clone(o.Data)
	out.Metadata = oci.CloneFreeform(o.Metadata)
	return out
}

var unsupportedPutHeaders = []string{
	"opc-sse-customer-algorithm", "opc-sse-customer-key", "opc-sse-customer-key-sha256", "opc-sse-kms-key-id",
	"opc-checksum-algorithm", "opc-content-crc32c", "opc-content-sha256", "opc-content-sha384",
}

func (s *Server) putObject(c *oci.Call) (oci.Reply, *oci.Error) {
	if err := oci.CheckQuery(c.R.URL.Query()); err != nil {
		return oci.Reply{}, err
	}
	name := c.R.PathValue("object")
	if name == "" || len(name) > 1024 {
		return oci.Reply{}, oci.InvalidParameter("An object name must be 1 to 1024 bytes.")
	}
	for _, h := range unsupportedPutHeaders {
		if c.R.Header.Get(h) != "" {
			return oci.Reply{}, oci.InvalidParameter("squall: the %s header is not supported.", h)
		}
	}
	if tier := c.R.Header.Get("storage-tier"); tier != "" && tier != "Standard" {
		return oci.Reply{}, oci.InvalidParameter("squall: storage-tier %q is not supported; only Standard is.", tier)
	}
	sum := md5.Sum(c.Body) //nolint:gosec // Object Storage reports MD5 digests of content.
	digest := base64.StdEncoding.EncodeToString(sum[:])
	if want := c.R.Header.Get("Content-MD5"); want != "" && want != digest {
		return oci.Reply{}, oci.Errorf(http.StatusBadRequest, "UnmatchedContentMD5", "The computed MD5 of the request body (%s) does not match the Content-MD5 header (%s).", digest, want)
	}
	meta := map[string]string{}
	for k, v := range c.R.Header {
		if rest, ok := strings.CutPrefix(strings.ToLower(k), "opc-meta-"); ok && rest != "" {
			meta[rest] = strings.Join(v, ",")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var extra []string
	if b, ok := s.buckets[c.R.PathValue("bucket")]; ok && b.objects[name] != nil {
		extra = append(extra, "OBJECT_OVERWRITE")
	}
	b, err := s.bucketFor(c, extra...)
	if err != nil {
		return oci.Reply{}, err
	}
	old := b.objects[name]
	switch {
	case old != nil && c.R.Header.Get("If-None-Match") == "*":
		return oci.Reply{}, oci.Errorf(http.StatusPreconditionFailed, "IfNoneMatchFailed", "The object '%s' already exists.", name)
	case old == nil && c.R.Header.Get("If-Match") != "":
		return oci.Reply{}, oci.Errorf(http.StatusPreconditionFailed, "IfMatchFailed", "The object '%s' does not exist.", name)
	case old != nil:
		if err := ifMatch(c, old.ETag); err != nil {
			return oci.Reply{}, err
		}
	}
	now := s.stamp()
	o := &Object{
		Name: name, Data: c.Body, Size: int64(len(c.Body)), MD5: digest, ETag: s.etag(),
		ContentType: c.R.Header.Get("Content-Type"), Metadata: meta, TimeCreated: now, TimeModified: now,
	}
	if o.ContentType == "" {
		o.ContentType = "application/octet-stream"
	}
	if old != nil {
		o.TimeCreated = old.TimeCreated
	} else {
		i, _ := slices.BinarySearch(b.names, name)
		b.names = slices.Insert(b.names, i, name)
	}
	b.objects[name] = o
	return oci.Reply{Status: http.StatusOK, ETag: o.ETag, Header: map[string]string{
		"opc-content-md5": digest, "last-modified": now.Format(http.TimeFormat),
	}}, nil
}

// objectFor returns the object the call's path names. The caller holds s.mu.
func (s *Server) objectFor(c *oci.Call) (*Object, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q); err != nil {
		return nil, err
	}
	if c.R.Header.Get("Range") != "" {
		return nil, oci.InvalidParameter("squall: range requests are not supported.")
	}
	b, err := s.bucketFor(c)
	if err != nil {
		return nil, err
	}
	name := c.R.PathValue("object")
	o, ok := b.objects[name]
	if !ok {
		return nil, objectNotFound(name, b.Name, s.namespace)
	}
	if err := ifMatch(c, o.ETag); err != nil {
		return nil, err
	}
	return o, nil
}

// objectHeaders are the headers a get or head of o answers with. OCI sends
// the MD5 digest as Content-MD5 here, and as opc-content-md5 on a put.
func objectHeaders(o *Object) map[string]string {
	h := map[string]string{
		"Content-MD5": o.MD5, "last-modified": o.TimeModified.Format(http.TimeFormat),
		"Content-Length": strconv.FormatInt(o.Size, 10), "Content-Type": o.ContentType, "storage-tier": "Standard",
	}
	for k, v := range o.Metadata {
		h["opc-meta-"+k] = v
	}
	return h
}

func (s *Server) getObject(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.objectFor(c)
	if err != nil {
		return oci.Reply{}, err
	}
	if m := c.R.Header.Get("If-None-Match"); m != "" && (m == "*" || m == o.ETag) {
		return oci.Reply{Status: http.StatusNotModified, ETag: o.ETag}, nil
	}
	return oci.Reply{Status: http.StatusOK, Raw: o.Data, ContentType: o.ContentType, ETag: o.ETag, Header: objectHeaders(o)}, nil
}

func (s *Server) headObject(c *oci.Call) (oci.Reply, *oci.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.objectFor(c)
	if err != nil {
		return oci.Reply{}, err
	}
	if m := c.R.Header.Get("If-None-Match"); m != "" && (m == "*" || m == o.ETag) {
		return oci.Reply{Status: http.StatusNotModified, ETag: o.ETag}, nil
	}
	return oci.Reply{Status: http.StatusOK, ETag: o.ETag, Header: objectHeaders(o)}, nil
}

func (s *Server) deleteObject(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "versionId"); err != nil {
		return oci.Reply{}, err
	}
	if q.Get("versionId") != "" {
		return oci.Reply{}, oci.InvalidParameter("squall: object versions are not supported.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.bucketFor(c)
	if err != nil {
		return oci.Reply{}, err
	}
	name := c.R.PathValue("object")
	o, ok := b.objects[name]
	if !ok {
		return oci.Reply{}, objectNotFound(name, b.Name, s.namespace)
	}
	if err := ifMatch(c, o.ETag); err != nil {
		return oci.Reply{}, err
	}
	delete(b.objects, name)
	if i, ok := slices.BinarySearch(b.names, name); ok {
		b.names = slices.Delete(b.names, i, i+1)
	}
	return oci.Reply{Status: http.StatusNoContent, Header: map[string]string{"last-modified": s.stamp().Format(http.TimeFormat)}}, nil
}

type objectSummary struct {
	Name          string     `json:"name"`
	Size          *int64     `json:"size,omitempty"`
	MD5           string     `json:"md5,omitempty"`
	TimeCreated   *time.Time `json:"timeCreated,omitempty"`
	Etag          string     `json:"etag,omitempty"`
	StorageTier   string     `json:"storageTier,omitempty"`
	ArchivalState string     `json:"archivalState,omitempty"`
	TimeModified  *time.Time `json:"timeModified,omitempty"`
}

type objectList struct {
	Objects       []objectSummary `json:"objects"`
	Prefixes      []string        `json:"prefixes,omitempty"`
	NextStartWith string          `json:"nextStartWith,omitempty"`
}

var objectFields = []string{"name", "size", "etag", "timeCreated", "md5", "timeModified", "storageTier", "archivalState"}

func (s *Server) listObjects(c *oci.Call) (oci.Reply, *oci.Error) {
	q := c.R.URL.Query()
	if err := oci.CheckQuery(q, "prefix", "start", "end", "limit", "delimiter", "fields", "startAfter"); err != nil {
		return oci.Reply{}, err
	}
	if d := q.Get("delimiter"); d != "" && d != "/" {
		return oci.Reply{}, oci.InvalidParameter("The delimiter must be '/', not %q.", d)
	}
	fields, err := csv(q.Get("fields"), objectFields...)
	if err != nil {
		return oci.Reply{}, err
	}
	limit := maxList
	if v := q.Get("limit"); v != "" {
		n, perr := strconv.Atoi(v)
		if perr != nil || n < 1 {
			return oci.Reply{}, oci.InvalidParameter("limit must be a positive integer, not %q.", v)
		}
		limit = min(n, maxList)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.bucketFor(c)
	if err != nil {
		return oci.Reply{}, err
	}
	prefix, start, end, after, delim := q.Get("prefix"), q.Get("start"), q.Get("end"), q.Get("startAfter"), q.Get("delimiter")
	lower := max(prefix, start)
	if after != "" {
		lower = max(lower, after+"\x00")
	}
	out := objectList{Objects: []objectSummary{}}
	i, _ := slices.BinarySearch(b.names, lower)
	for i < len(b.names) {
		name := b.names[i]
		if !strings.HasPrefix(name, prefix) || (end != "" && name >= end) {
			break
		}
		if len(out.Objects)+len(out.Prefixes) == limit {
			out.NextStartWith = name
			break
		}
		if j := strings.Index(name[len(prefix):], delim); delim != "" && j >= 0 {
			p := name[:len(prefix)+j+len(delim)]
			out.Prefixes = append(out.Prefixes, p)
			i, _ = slices.BinarySearch(b.names, p[:len(p)-1]+string(p[len(p)-1]+1))
			continue
		}
		out.Objects = append(out.Objects, summarize(b.objects[name], fields))
		i++
	}
	return oci.Reply{Status: http.StatusOK, Body: out}, nil
}

func summarize(o *Object, fields []string) objectSummary {
	sum := objectSummary{Name: o.Name}
	for _, f := range fields {
		switch f {
		case "size":
			sum.Size = new(o.Size)
		case "etag":
			sum.Etag = o.ETag
		case "md5":
			sum.MD5 = o.MD5
		case "timeCreated":
			sum.TimeCreated = new(o.TimeCreated)
		case "timeModified":
			sum.TimeModified = new(o.TimeModified)
		case "storageTier":
			sum.StorageTier = "Standard"
		}
	}
	return sum
}
