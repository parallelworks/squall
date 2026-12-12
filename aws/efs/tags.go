package efs

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxTags        = 50
	maxTagKeyLen   = 128
	maxTagValueLen = 256
)

type tagResourceInput struct {
	Tags []tagInput `json:"Tags"`
}

type listTagsOutput struct {
	Tags      []tagJSON `json:"Tags"`
	NextToken string    `json:"NextToken,omitzero"`
}

// tagMap reads a request's tags, which must name each key once.
func tagMap(tags []tagInput) (map[string]string, *apiError) {
	if len(tags) == 0 {
		return nil, nil
	}
	m := make(map[string]string, len(tags))
	for _, t := range tags {
		if t.Key == nil || t.Value == nil {
			return nil, badRequest("Each tag needs a Key and a Value")
		}
		if _, ok := m[*t.Key]; ok {
			return nil, badRequest("Tag key '%s' appears more than once", *t.Key)
		}
		m[*t.Key] = *t.Value
	}
	if err := checkTags(m); err != nil {
		return nil, err
	}
	return m, nil
}

func checkTags(tags map[string]string) *apiError {
	if len(tags) > maxTags {
		return badRequest("A resource can have at most %d tags", maxTags)
	}
	for _, k := range slices.Sorted(maps.Keys(tags)) {
		if n := utf8.RuneCountInString(k); n < 1 || n > maxTagKeyLen {
			return badRequest("Tag key '%s' must be 1 to %d characters", k, maxTagKeyLen)
		}
		if strings.HasPrefix(strings.ToLower(k), "aws:") {
			return badRequest("Tag key '%s' uses the reserved prefix aws:", k)
		}
		if utf8.RuneCountInString(tags[k]) > maxTagValueLen {
			return badRequest("The value of tag '%s' must be at most %d characters", k, maxTagValueLen)
		}
	}
	return nil
}

// taggedFileSystem returns the file system a tag call's resource ID or ARN
// names. The server holds no access points, so one never exists. The caller
// holds s.mu.
func (s *Server) taggedFileSystem(rs *regionState, region, v string) (*FileSystem, *apiError) {
	var kind string
	switch {
	case strings.HasPrefix(v, "arn:"):
		k, _, err := s.parseARN(region, v)
		if err != nil {
			return nil, err
		}
		kind = k
	case strings.HasPrefix(v, "fsap-"):
		kind = "access-point"
	case strings.HasPrefix(v, "fs-"):
		kind = "file-system"
	default:
		return nil, badRequest("%s is not a file system or access point ID or ARN", v)
	}
	if kind == "access-point" {
		return nil, accessPointNotFound(v)
	}
	return s.lookupFileSystem(rs, region, v)
}

func (s *Server) tagResource(c *call) (int, any, *apiError) {
	in := c.in.(*tagResourceInput)
	if in.Tags == nil {
		return 0, nil, badRequest("Tags is required")
	}
	tags, err := tagMap(in.Tags)
	if err != nil {
		return 0, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fs, err := s.taggedFileSystem(s.lookupRegion(c.region), c.region, c.id)
	if err != nil {
		return 0, nil, err
	}
	next := maps.Clone(fs.Tags)
	if next == nil {
		next = map[string]string{}
	}
	maps.Copy(next, tags)
	if len(next) > maxTags {
		return 0, nil, badRequest("A resource can have at most %d tags", maxTags)
	}
	if len(next) > 0 {
		fs.Tags = next
	}
	return http.StatusOK, nil, nil
}

func (s *Server) untagResource(c *call) (int, any, *apiError) {
	keys := c.query["tagKeys"]
	if len(keys) == 0 {
		return 0, nil, badRequest("tagKeys is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fs, err := s.taggedFileSystem(s.lookupRegion(c.region), c.region, c.id)
	if err != nil {
		return 0, nil, err
	}
	for _, k := range keys {
		delete(fs.Tags, k)
	}
	if len(fs.Tags) == 0 {
		fs.Tags = nil
	}
	return http.StatusOK, nil, nil
}

func (s *Server) listTagsForResource(c *call) (int, any, *apiError) {
	limit, err := pageSize(c.query, "MaxResults")
	if err != nil {
		return 0, nil, err
	}
	start, err := pageStart(c.query, "NextToken")
	if err != nil {
		return 0, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fs, err := s.taggedFileSystem(s.lookupRegion(c.region), c.region, c.id)
	if err != nil {
		return 0, nil, err
	}
	keys, next := page(slices.Sorted(maps.Keys(fs.Tags)), func(k string) string { return k }, start, limit)
	out := listTagsOutput{Tags: []tagJSON{}, NextToken: next}
	for _, k := range keys {
		out.Tags = append(out.Tags, tagJSON{k, fs.Tags[k]})
	}
	return http.StatusOK, out, nil
}
