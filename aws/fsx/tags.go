package fsx

import (
	"encoding/base64"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const maxTags = 50

// tags checks a list of tags against the API reference.
func (v *violations) tags(tags []tagJSON, path string) {
	if tags == nil {
		return
	}
	switch {
	case len(tags) < 1:
		*v = append(*v, fmt.Sprintf("Value at '%s' failed to satisfy constraint: Member must have length greater than or equal to 1", path))
	case len(tags) > maxTags:
		*v = append(*v, fmt.Sprintf("Value at '%s' failed to satisfy constraint: Member must have length less than or equal to %d", path, maxTags))
	}
	for i, t := range tags {
		p := fmt.Sprintf("%s.%d.member.", path, i+1)
		if t.Key == nil {
			v.null(p + "key")
		}
		v.str(t.Key, p+"key", 1, 128, tagPattern, tagRE)
		if t.Value == nil {
			v.null(p + "value")
		}
		v.str(t.Value, p+"value", 0, 256, tagPattern, tagRE)
	}
}

// tagMap returns tags as a map, nil for none, refusing duplicate and reserved keys.
func tagMap(tags []tagJSON) (map[string]string, *apiError) {
	if len(tags) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(tags))
	for _, t := range tags {
		key := *t.Key
		if _, ok := out[key]; ok {
			return nil, badRequest("Tag keys must be unique; %s appears more than once.", key)
		}
		if strings.HasPrefix(strings.ToLower(key), "aws:") {
			return nil, badRequest("Tag key %s is not allowed: keys beginning with aws: are reserved.", key)
		}
		out[key] = *t.Value
	}
	return out, nil
}

// tagList returns tags ordered by key.
func tagList(tags map[string]string) []tagJSON {
	out := make([]tagJSON, 0, len(tags))
	for _, key := range slices.Sorted(maps.Keys(tags)) {
		out = append(out, tagJSON{Key: new(key), Value: new(tags[key])})
	}
	return out
}

// tagged returns the file system arn names in region. The caller holds s.mu.
func (s *Server) tagged(region, arn string) (*fileSystem, *apiError) {
	if rs, ok := s.regions[region]; ok {
		for _, fs := range rs.fileSystems {
			if fs.ResourceARN == arn {
				return fs, nil
			}
		}
	}
	return nil, resourceNotFound(arn)
}

var (
	arnPrefixRE = regexp.MustCompile(`^arn:([^:]+):fsx:([^:]+):\d{12}:`)
	ipv4RE      = regexp.MustCompile(`^\d{1,3}(\.\d{1,3}){3}`)
	lineBreakRE = regexp.MustCompile(`[\r\n\x{85}\x{2028}\x{2029}]`)
)

// validARN reports whether arn matches arnPattern, whose lookarounds Go's
// expressions lack, reading the pattern's four segments as the partition,
// the service, the region and the account.
func validARN(arn string) bool {
	m := arnPrefixRE.FindStringSubmatch(arn)
	return m != nil && arnSegment(m[1]) && arnSegment(m[2]) &&
		!strings.HasPrefix(arn[len(m[0]):], "/") && !lineBreakRE.MatchString(arn)
}

func arnSegment(s string) bool {
	first := s[0]
	return ('a' <= first && first <= 'z' || '0' <= first && first <= '9') && !strings.HasSuffix(s, "-") &&
		!strings.Contains(s, "--") && !strings.Contains(s, "-.") && !strings.Contains(s, ".-") && !ipv4RE.MatchString(s)
}

func (v *violations) arn(arn *string) {
	if arn == nil {
		v.null("resourceARN")
		return
	}
	v.str(arn, "resourceARN", 8, 512, "", nil)
	if !validARN(*arn) {
		v.add("'"+*arn+"'", "resourceARN", "satisfy regular expression pattern: "+arnPattern)
	}
}

type tagInput struct {
	ResourceARN *string   `json:"ResourceARN"`
	Tags        []tagJSON `json:"Tags"`
}

func (s *Server) tagResource(c *call, in *tagInput) (any, *apiError) {
	var v violations
	v.arn(in.ResourceARN)
	if in.Tags == nil {
		v.null("tags")
	}
	v.tags(in.Tags, "tags")
	if err := v.err(); err != nil {
		return nil, err
	}
	tags, err := tagMap(in.Tags)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fs, err := s.tagged(c.region, *in.ResourceARN)
	if err != nil {
		return nil, err
	}
	merged := maps.Clone(fs.Tags)
	if merged == nil {
		merged = map[string]string{}
	}
	maps.Copy(merged, tags)
	if len(merged) > maxTags {
		return nil, badRequest("A file system takes at most %d tags; these would give %s %d.", maxTags, fs.FileSystemID, len(merged))
	}
	fs.Tags = merged
	return struct{}{}, nil
}

type untagInput struct {
	ResourceARN *string  `json:"ResourceARN"`
	TagKeys     []string `json:"TagKeys"`
}

func (s *Server) untagResource(c *call, in *untagInput) (any, *apiError) {
	var v violations
	v.arn(in.ResourceARN)
	if in.TagKeys == nil {
		v.null("tagKeys")
	}
	v.count(in.TagKeys, "tagKeys", 1)
	for i, key := range in.TagKeys {
		v.str(&key, fmt.Sprintf("tagKeys.%d.member", i+1), 1, 128, tagPattern, tagRE)
	}
	if err := v.err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fs, err := s.tagged(c.region, *in.ResourceARN)
	if err != nil {
		return nil, err
	}
	for _, key := range in.TagKeys {
		delete(fs.Tags, key)
	}
	if len(fs.Tags) == 0 {
		fs.Tags = nil
	}
	return struct{}{}, nil
}

type listTagsInput struct {
	MaxResults  *int32  `json:"MaxResults"`
	NextToken   *string `json:"NextToken"`
	ResourceARN *string `json:"ResourceARN"`
}

type listTagsOutput struct {
	Tags      []tagJSON `json:"Tags"`
	NextToken string    `json:"NextToken,omitempty"`
}

// listTagsForResource pages by offset into the tags ordered by key, as a
// cursor naming the last key could outgrow NextToken's 255 characters.
func (s *Server) listTagsForResource(c *call, in *listTagsInput) (any, *apiError) {
	var v violations
	v.arn(in.ResourceARN)
	limit, after, err := page(&v, in.MaxResults, in.NextToken)
	if err != nil {
		return nil, err
	}
	start := 0
	if after != "" {
		n, perr := strconv.Atoi(after)
		if perr != nil || n < 0 {
			return nil, invalidNextToken(*in.NextToken)
		}
		start = n
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fs, err := s.tagged(c.region, *in.ResourceARN)
	if err != nil {
		return nil, err
	}
	keys := slices.Sorted(maps.Keys(fs.Tags))
	start = min(start, len(keys))
	end := min(start+limit, len(keys))
	out := listTagsOutput{Tags: make([]tagJSON, 0, end-start)}
	for _, key := range keys[start:end] {
		out.Tags = append(out.Tags, tagJSON{Key: new(key), Value: new(fs.Tags[key])})
	}
	if end < len(keys) {
		out.NextToken = base64.StdEncoding.EncodeToString([]byte(strconv.Itoa(end)))
	}
	return out, nil
}
