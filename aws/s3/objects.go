package s3

import (
	"cmp"
	"crypto/md5" //nolint:gosec // S3 ETags are MD5 digests; nothing here relies on them for security
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/fault"
)

const (
	nullVersion = "null"
	maxKeys     = 1000
	maxKeyBytes = 1024
)

func keyTooLong() *apiError {
	return &apiError{Status: http.StatusBadRequest, Code: "KeyTooLongError", Message: "Your key is too long"}
}

// ObjectVersion is one version of an object, or a delete marker.
type ObjectVersion struct {
	Key string
	// VersionID is "null" for a version written while versioning was off or suspended.
	VersionID    string
	IsLatest     bool
	DeleteMarker bool
	Size         int64
	// ETag is the quoted hex MD5 of the object's data; empty for a delete marker.
	ETag         string
	LastModified time.Time
	// RetentionMode is GOVERNANCE or COMPLIANCE for a version given a retention period, which may have expired.
	RetentionMode string
	RetainUntil   time.Time
	LegalHold     bool
}

type version struct {
	// seq orders a key's versions, and is what a version ID other than "null" encodes.
	seq          uint64
	id           string
	deleteMarker bool
	size         int64
	etag         string
	modified     time.Time
	lock         objectLock
}

func (v *version) export(key string, latest bool) ObjectVersion {
	return ObjectVersion{
		Key: key, VersionID: v.id, IsLatest: latest, DeleteMarker: v.deleteMarker, Size: v.size, ETag: v.etag, LastModified: v.modified,
		RetentionMode: v.lock.mode, RetainUntil: v.lock.until, LegalHold: v.lock.hold == legalHoldOn,
	}
}

// newVersion returns a version written now, "null" unless versioning is on. The caller holds s.mu.
func (s *Server) newVersion(b *bucket) *version {
	s.nextVersion++
	v := &version{seq: s.nextVersion, id: nullVersion, modified: s.now().UTC()}
	if b.Versioning == versioningEnabled {
		v.id = fmt.Sprintf("%032x", v.seq)
	}
	return v
}

// validVersionID reports whether the server could have made id, and the sequence number it encodes.
func validVersionID(id string) (uint64, bool) {
	if id == nullVersion {
		return 0, true
	}
	if len(id) != 32 {
		return 0, false
	}
	n, err := strconv.ParseUint(id, 16, 64)
	return n, err == nil
}

func invalidVersion() *apiError { return invalidArgument("Invalid version id specified") }

// write adds v as key's newest version, replacing its "null" version unless v has an ID. The caller holds s.mu.
func (b *bucket) write(key string, v *version) {
	versions := b.objects[key]
	if v.id == nullVersion {
		versions = slices.DeleteFunc(versions, func(old *version) bool { return old.id == nullVersion })
		if b.nullSeqs == nil {
			b.nullSeqs = map[string]uint64{}
		}
		b.nullSeqs[key] = v.seq
	}
	b.objects[key] = append([]*version{v}, versions...)
}

// forget removes every version of key. The caller holds s.mu.
func (b *bucket) forget(key string) {
	delete(b.objects, key)
	delete(b.nullSeqs, key)
}

// deleted is the result of deleting one object or version.
type deleted struct {
	Key                   string `xml:"Key"`
	VersionID             string `xml:"VersionId,omitempty"`
	DeleteMarker          bool   `xml:"DeleteMarker,omitempty"`
	DeleteMarkerVersionID string `xml:"DeleteMarkerVersionId,omitempty"`
}

// remove deletes version id of key, or with no id deletes key as the bucket's versioning says. The caller holds s.mu.
func (s *Server) remove(b *bucket, key, id string, bypass bool, method string) (deleted, *apiError) {
	if id != "" {
		out := deleted{Key: key, VersionID: id}
		versions := b.objects[key]
		i := slices.IndexFunc(versions, func(v *version) bool { return v.id == id })
		if i < 0 {
			return out, nil
		}
		if err := s.protects(versions[i], bypass, method, b.Name+"/"+key); err != nil {
			return deleted{}, err
		}
		if versions[i].deleteMarker {
			out.DeleteMarker, out.DeleteMarkerVersionID = true, id
		}
		versions = slices.Delete(versions, i, i+1)
		if len(versions) == 0 {
			b.forget(key)
		} else {
			b.objects[key] = versions
		}
		return out, nil
	}
	if b.Versioning == "" {
		b.forget(key)
		return deleted{Key: key}, nil
	}
	marker := s.newVersion(b)
	marker.deleteMarker = true
	b.write(key, marker)
	return deleted{Key: key, DeleteMarker: true, DeleteMarkerVersionID: marker.id}, nil
}

func (s *Server) putObject(c *call) (*reply, *apiError) {
	if len(c.key) > maxKeyBytes {
		return nil, keyTooLong()
	}
	if c.r.Header.Get("x-amz-copy-source") != "" {
		return nil, &apiError{Status: http.StatusNotFound, Code: "NotImplemented", Message: "squall: CopyObject is not implemented"}
	}
	if acl := c.r.Header.Get("x-amz-acl"); acl != "" && acl != "private" && acl != "bucket-owner-full-control" {
		return nil, &apiError{Status: http.StatusBadRequest, Code: "AccessControlListNotSupported", Message: "The bucket does not allow ACLs"}
	}
	if c.r.Header.Get("X-Amz-Tagging") != "" {
		return nil, invalidArgument("squall: the x-amz-tagging header is not supported")
	}
	lock, err := s.lockHeaders(c.r.Header)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.lookup(c)
	if err != nil {
		return nil, err
	}
	if err := checkLockable(b, lock); err != nil {
		return nil, err
	}
	if (lock.mode != "" || b.DefaultRetention != nil) && !hasChecksum(c.r.Header) {
		return nil, lockChecksumMissing("Put Object")
	}
	v := s.storeObject(b, c.key, c.body)
	s.applyLock(b, v, lock)
	header := map[string]string{"ETag": v.etag}
	if b.Versioning != "" {
		header["x-amz-version-id"] = v.id
	}
	return &reply{header: header}, nil
}

// storeObject writes data as key's newest version. The caller holds s.mu.
func (s *Server) storeObject(b *bucket, key string, data []byte) *version {
	return s.storeVersion(b, key, int64(len(data)), etagOf(data))
}

// storeVersion writes a version of size bytes with etag as key's newest. The caller holds s.mu.
func (s *Server) storeVersion(b *bucket, key string, size int64, etag string) *version {
	v := s.newVersion(b)
	v.size, v.etag = size, etag
	b.write(key, v)
	return v
}

func etagOf(data []byte) string {
	sum := md5.Sum(data) //nolint:gosec // an ETag, not a security check
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// bypassing reports whether c asks to bypass governance retention.
func bypassing(c *call) bool {
	return strings.EqualFold(c.r.Header.Get("X-Amz-Bypass-Governance-Retention"), "true")
}

func (s *Server) deleteObject(c *call) (*reply, *apiError) {
	id := c.query.Get("versionId")
	if c.query.Has("versionId") {
		if _, ok := validVersionID(id); !ok {
			return nil, invalidVersion()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.lookup(c)
	if err != nil {
		return nil, err
	}
	d, err := s.remove(b, c.key, id, bypassing(c), "s3.DeleteObject")
	if err != nil {
		return nil, err
	}
	header := map[string]string{}
	if d.DeleteMarker {
		header["x-amz-delete-marker"] = "true"
	}
	if v := cmp.Or(d.DeleteMarkerVersionID, d.VersionID); v != "" {
		header["x-amz-version-id"] = v
	}
	return &reply{status: http.StatusNoContent, header: header}, nil
}

type deleteXML struct {
	Quiet   bool                  `xml:"Quiet"`
	Objects []objectIdentifierXML `xml:"Object"`
}

type objectIdentifierXML struct {
	Key       string `xml:"Key"`
	VersionID string `xml:"VersionId"`
}

type deleteResultXML struct {
	XMLName xml.Name         `xml:"http://s3.amazonaws.com/doc/2006-03-01/ DeleteResult"`
	Deleted []deleted        `xml:"Deleted"`
	Errors  []deleteErrorXML `xml:"Error"`
}

type deleteErrorXML struct {
	Key       string `xml:"Key"`
	VersionID string `xml:"VersionId,omitempty"`
	Code      string `xml:"Code"`
	Message   string `xml:"Message"`
}

func (s *Server) deleteObjects(c *call) (*reply, *apiError) {
	var in deleteXML
	if err := decodeXML(c.body, &in); err != nil {
		return nil, err
	}
	emptyKey := slices.ContainsFunc(in.Objects, func(o objectIdentifierXML) bool { return o.Key == "" })
	if len(in.Objects) == 0 || len(in.Objects) > maxKeys || emptyKey {
		return nil, malformedXML()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.lookup(c)
	if err != nil {
		return nil, err
	}
	out := deleteResultXML{}
	for _, o := range in.Objects {
		if len(o.Key) > maxKeyBytes {
			out.Errors = append(out.Errors, deleteErrorXML{o.Key, o.VersionID, "KeyTooLongError", "Your key is too long"})
			continue
		}
		if o.VersionID != "" {
			if _, ok := validVersionID(o.VersionID); !ok {
				out.Errors = append(out.Errors, deleteErrorXML{o.Key, o.VersionID, "NoSuchVersion", "The specified version does not exist."})
				continue
			}
		}
		if s.policy != nil && s.policy.Check(access.Call{Method: "s3.DeleteObjects", Resource: c.bucket + "/" + o.Key, Needs: []string{deleteAction(o.VersionID)}}) != nil {
			out.Errors = append(out.Errors, deleteErrorXML{o.Key, o.VersionID, "AccessDenied", "Access Denied"})
			continue
		}
		f, failed := s.keyFault(c.bucket, o)
		if failed && f.Mode != fault.ModeFailAfter {
			e := faultError(f)
			out.Errors = append(out.Errors, deleteErrorXML{o.Key, o.VersionID, e.Code, e.Message})
			continue
		}
		d, err := s.remove(b, o.Key, o.VersionID, bypassing(c), "s3.DeleteObjects")
		if err == nil && failed {
			err = faultError(f)
		}
		if err != nil {
			out.Errors = append(out.Errors, deleteErrorXML{o.Key, o.VersionID, err.Code, err.Message})
			continue
		}
		if !in.Quiet {
			out.Deleted = append(out.Deleted, d)
		}
	}
	return &reply{body: out}, nil
}

// keyFault is the fault for one key of a DeleteObjects call: a rule naming its version, as bucket/key?versionId=v, decides before one naming the key.
func (s *Server) keyFault(bucket string, o objectIdentifierXML) (fault.Fault, bool) {
	if s.faults == nil {
		return fault.Fault{}, false
	}
	resource := bucket + "/" + o.Key
	if o.VersionID != "" {
		if f, ok := s.faults.DecideItem(fault.Call{Method: "s3.DeleteObjects", Resource: resource + "?versionId=" + o.VersionID}); ok {
			return f, true
		}
	}
	return s.faults.DecideItem(fault.Call{Method: "s3.DeleteObjects", Resource: resource})
}

type listVersionsXML struct {
	XMLName             xml.Name     `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListVersionsResult"`
	Name                string       `xml:"Name"`
	Prefix              string       `xml:"Prefix"`
	KeyMarker           string       `xml:"KeyMarker"`
	VersionIDMarker     string       `xml:"VersionIdMarker"`
	NextKeyMarker       string       `xml:"NextKeyMarker,omitempty"`
	NextVersionIDMarker string       `xml:"NextVersionIdMarker,omitempty"`
	MaxKeys             int          `xml:"MaxKeys"`
	IsTruncated         bool         `xml:"IsTruncated"`
	Entries             []versionXML `xml:""`
}

// versionXML is a Version or, by its XMLName, a DeleteMarker, so the two interleave in order.
type versionXML struct {
	XMLName      xml.Name
	Key          string   `xml:"Key"`
	VersionID    string   `xml:"VersionId"`
	IsLatest     bool     `xml:"IsLatest"`
	LastModified string   `xml:"LastModified"`
	ETag         string   `xml:"ETag,omitempty"`
	Size         *int64   `xml:"Size,omitempty"`
	StorageClass string   `xml:"StorageClass,omitempty"`
	Owner        ownerXML `xml:"Owner"`
}

func (s *Server) listObjectVersions(c *call) (*reply, *apiError) {
	limit, err := maxKeysOf(c)
	if err != nil {
		return nil, err
	}
	prefix, keyMarker, idMarker := c.query.Get("prefix"), c.query.Get("key-marker"), c.query.Get("version-id-marker")
	var markerSeq uint64
	if idMarker != "" {
		if keyMarker == "" {
			return nil, invalidArgument("A version-id marker cannot be specified without a key marker.")
		}
		seq, ok := validVersionID(idMarker)
		if !ok {
			return nil, invalidArgument("Invalid version id specified")
		}
		markerSeq = seq
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.lookup(c)
	if err != nil {
		return nil, err
	}
	if idMarker == nullVersion {
		markerSeq = b.nullSeqs[keyMarker]
	}
	out := listVersionsXML{Name: c.bucket, Prefix: prefix, KeyMarker: keyMarker, VersionIDMarker: idMarker, MaxKeys: limit}
	var last *versionXML
	for _, key := range slices.Sorted(maps.Keys(b.objects)) {
		if !strings.HasPrefix(key, prefix) || key < keyMarker || key == keyMarker && idMarker == "" {
			continue
		}
		for i, v := range b.objects[key] {
			// A key's versions are newest first, so those after the marker have lower sequence numbers.
			if key == keyMarker && v.seq >= markerSeq {
				continue
			}
			if len(out.Entries) == limit {
				out.IsTruncated = true
				if last != nil {
					out.NextKeyMarker, out.NextVersionIDMarker = last.Key, last.VersionID
				}
				return &reply{body: out}, nil
			}
			out.Entries = append(out.Entries, entryXML(v.export(key, i == 0)))
			last = &out.Entries[len(out.Entries)-1]
		}
	}
	return &reply{body: out}, nil
}

// maxKeysOf reads a listing's max-keys, which defaults to and is capped at 1000.
func maxKeysOf(c *call) (int, *apiError) {
	v := c.query.Get("max-keys")
	if v == "" {
		return maxKeys, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, invalidArgument("Provided max-keys not an integer or within integer range")
	}
	return min(n, maxKeys), nil
}

var listObjectsV2Params = []string{"prefix", "delimiter", "max-keys", "continuation-token", "start-after", "encoding-type", "fetch-owner"}

type listObjectsV2XML struct {
	XMLName               xml.Name          `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
	Name                  string            `xml:"Name"`
	Prefix                string            `xml:"Prefix"`
	Delimiter             string            `xml:"Delimiter,omitempty"`
	MaxKeys               int               `xml:"MaxKeys"`
	EncodingType          string            `xml:"EncodingType,omitempty"`
	KeyCount              int               `xml:"KeyCount"`
	IsTruncated           bool              `xml:"IsTruncated"`
	ContinuationToken     string            `xml:"ContinuationToken,omitempty"`
	NextContinuationToken string            `xml:"NextContinuationToken,omitempty"`
	StartAfter            string            `xml:"StartAfter,omitempty"`
	Contents              []objectXML       `xml:"Contents"`
	CommonPrefixes        []commonPrefixXML `xml:"CommonPrefixes"`
}

type objectXML struct {
	Key          string    `xml:"Key"`
	LastModified string    `xml:"LastModified"`
	ETag         string    `xml:"ETag"`
	Size         int64     `xml:"Size"`
	StorageClass string    `xml:"StorageClass"`
	Owner        *ownerXML `xml:"Owner,omitempty"`
}

type commonPrefixXML struct {
	Prefix string `xml:"Prefix"`
}

// A continuation token is the last key or common prefix a page listed, behind a byte saying which.
const (
	tokenKey    = 'k'
	tokenPrefix = 'p'
)

func badContinuationToken() *apiError {
	return invalidArgument("The continuation token provided is incorrect")
}

func (s *Server) listObjectsV2(c *call) (*reply, *apiError) {
	if c.query.Get("list-type") != "2" {
		return nil, invalidArgument("Invalid List Type specified in Request")
	}
	limit, err := maxKeysOf(c)
	if err != nil {
		return nil, err
	}
	encode, err := encodingOf(c)
	if err != nil {
		return nil, err
	}
	var fetchOwner bool
	switch c.query.Get("fetch-owner") {
	case "", "false":
	case "true":
		fetchOwner = true
	default:
		return nil, invalidArgument("Invalid fetch-owner specified in Request")
	}
	prefix, delimiter, startAfter, token := c.query.Get("prefix"), c.query.Get("delimiter"), c.query.Get("start-after"), c.query.Get("continuation-token")
	after, afterPrefix := startAfter, false
	if c.query.Has("continuation-token") {
		raw, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || len(raw) < 2 || raw[0] != tokenKey && raw[0] != tokenPrefix {
			return nil, badContinuationToken()
		}
		after, afterPrefix = string(raw[1:]), raw[0] == tokenPrefix
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.lookup(c)
	if err != nil {
		return nil, err
	}
	out := listObjectsV2XML{
		Name: c.bucket, Prefix: encode(prefix), Delimiter: encode(delimiter), MaxKeys: limit,
		ContinuationToken: token, StartAfter: encode(startAfter),
	}
	if c.query.Get("encoding-type") != "" {
		out.EncodingType = "url"
	}
	var last string
	var lastKind byte
	for _, key := range slices.Sorted(maps.Keys(b.objects)) {
		if !strings.HasPrefix(key, prefix) || key <= after || afterPrefix && strings.HasPrefix(key, after) {
			continue
		}
		if b.objects[key][0].deleteMarker {
			continue
		}
		entry, kind := key, byte(tokenKey)
		if delimiter != "" {
			if i := strings.Index(key[len(prefix):], delimiter); i >= 0 {
				entry, kind = key[:len(prefix)+i+len(delimiter)], tokenPrefix
				if kind == lastKind && entry == last {
					continue
				}
			}
		}
		if out.KeyCount == limit {
			out.IsTruncated = true
			if last != "" {
				out.NextContinuationToken = base64.RawURLEncoding.EncodeToString(append([]byte{lastKind}, last...))
			}
			break
		}
		if kind == tokenPrefix {
			out.CommonPrefixes = append(out.CommonPrefixes, commonPrefixXML{Prefix: encode(entry)})
		} else {
			v := b.objects[key][0]
			o := objectXML{Key: encode(key), LastModified: v.modified.Format(timeFormat), ETag: v.etag, Size: v.size, StorageClass: "STANDARD"}
			if fetchOwner {
				o.Owner = &ownerXML{ID: ownerID}
			}
			out.Contents = append(out.Contents, o)
		}
		out.KeyCount++
		last, lastKind = entry, kind
	}
	return &reply{body: out}, nil
}

// encodingOf reads a listing's encoding-type into how it encodes keys and prefixes.
func encodingOf(c *call) (func(string) string, *apiError) {
	switch c.query.Get("encoding-type") {
	case "":
		return func(v string) string { return v }, nil
	case "url":
		return func(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "%2F", "/") }, nil
	}
	return nil, invalidArgument("Invalid Encoding Method specified in Request")
}

func entryXML(v ObjectVersion) versionXML {
	e := versionXML{
		XMLName: xml.Name{Local: "Version"}, Key: v.Key, VersionID: v.VersionID, IsLatest: v.IsLatest,
		LastModified: v.LastModified.Format(timeFormat), Owner: ownerXML{ID: ownerID},
	}
	if v.DeleteMarker {
		e.XMLName.Local = "DeleteMarker"
		return e
	}
	e.ETag, e.Size, e.StorageClass = v.ETag, &v.Size, "STANDARD"
	return e
}

// ObjectVersions returns the named bucket's versions and delete markers in ListObjectVersions order.
func (s *Server) ObjectVersions(bucketName string) []ObjectVersion {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[bucketName]
	if !ok {
		return nil
	}
	var out []ObjectVersion
	for _, key := range slices.Sorted(maps.Keys(b.objects)) {
		for i, v := range b.objects[key] {
			out = append(out, v.export(key, i == 0))
		}
	}
	return out
}

// PutObject writes data to key in the named bucket, as PutObject does, and returns the version it made.
func (s *Server) PutObject(bucketName, key string, data []byte) (ObjectVersion, error) {
	if key == "" {
		return ObjectVersion{}, errors.New("squall: an object needs a key")
	}
	if len(key) > maxKeyBytes {
		return ObjectVersion{}, keyTooLong()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[bucketName]
	if !ok {
		return ObjectVersion{}, noSuchBucket(bucketName)
	}
	return s.storeObject(b, key, data).export(key, true), nil
}
