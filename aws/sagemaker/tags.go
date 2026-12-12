package sagemaker

import (
	"iter"
	"maps"
	"math"
	"slices"
	"strings"
)

type listTagsInput struct {
	MaxResults  *int32
	NextToken   *string
	ResourceArn *string
}

type tagOut struct {
	Key   string
	Value string
}

type listTagsOutput struct {
	Tags []tagOut
}

func (s *Server) listTags(_ *call, in *listTagsInput) (any, *apiError) {
	var v violations
	v.str(in.ResourceArn, "resourceArn", arnFormat, true)
	v.between(in.MaxResults, "maxResults", 50, math.MaxInt32)
	v.str(in.NextToken, "nextToken", tokenFormat, false)
	if err := v.err(); err != nil {
		return nil, err
	}
	if token := deref(in.NextToken); token != "" {
		return nil, validationError("Invalid pagination token %s", token)
	}
	arn := *in.ResourceArn
	s.mu.Lock()
	defer s.mu.Unlock()
	tags, ok := s.tagsOf(arn)
	if !ok {
		return nil, validationError("Resource %s does not exist.", arn)
	}
	out := listTagsOutput{Tags: []tagOut{}}
	for _, k := range slices.Sorted(maps.Keys(tags)) {
		out.Tags = append(out.Tags, tagOut{Key: k, Value: tags[k]})
	}
	return out, nil
}

// tagsOf returns the tags of the resource arn names. The caller holds s.mu.
func (s *Server) tagsOf(arn string) (map[string]string, bool) {
	parts := strings.SplitN(arn, ":", 6)
	rs, ok := s.regions[parts[3]]
	if !ok || parts[4] != s.account {
		return nil, false
	}
	for resourceARN, tags := range rs.tagged() {
		if resourceARN == arn {
			return tags, true
		}
	}
	return nil, false
}

// tagged yields the ARN and tags of every resource in rs.
func (rs *regionState) tagged() iter.Seq2[string, map[string]string] {
	return func(yield func(string, map[string]string) bool) {
		for _, d := range rs.domains {
			if !yield(d.DomainARN, d.Tags) {
				return
			}
		}
		for _, p := range rs.profiles {
			if !yield(p.UserProfileARN, p.Tags) {
				return
			}
		}
		for _, sp := range rs.spaces {
			if !yield(sp.SpaceARN, sp.Tags) {
				return
			}
		}
		for _, a := range rs.apps {
			if !yield(a.AppARN, a.Tags) {
				return
			}
		}
		for _, e := range rs.endpoints {
			if !yield(e.EndpointARN, e.Tags) {
				return
			}
		}
		for _, f := range rs.features {
			if !yield(f.FeatureGroupARN, f.Tags) {
				return
			}
		}
		for _, m := range rs.schedules {
			if !yield(m.MonitoringScheduleARN, m.Tags) {
				return
			}
		}
	}
}
