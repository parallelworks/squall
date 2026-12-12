package sagemaker

import (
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

// tagsOf returns the tags of the resource arn names, found by the ARN's
// resource type and the key its resource part gives. The caller holds s.mu.
func (s *Server) tagsOf(arn string) (map[string]string, bool) {
	parts := strings.SplitN(arn, ":", 6)
	if parts[4] != s.account {
		return nil, false
	}
	rs := s.lookupRegion(parts[3])
	kind, key, _ := strings.Cut(parts[5], "/")
	var resourceARN string
	var tags map[string]string
	switch kind {
	case "domain":
		if d, ok := rs.domains[key]; ok {
			resourceARN, tags = d.DomainARN, d.Tags
		}
	case "user-profile":
		if p, ok := rs.profiles[key]; ok {
			resourceARN, tags = p.UserProfileARN, p.Tags
		}
	case "space":
		if sp, ok := rs.spaces[key]; ok {
			resourceARN, tags = sp.SpaceARN, sp.Tags
		}
	case "app":
		if a, ok := rs.appOf(key); ok {
			resourceARN, tags = a.AppARN, a.Tags
		}
	case "endpoint":
		if e, ok := rs.endpoints[key]; ok {
			resourceARN, tags = e.EndpointARN, e.Tags
		}
	case "feature-group":
		if f, ok := rs.features[key]; ok {
			resourceARN, tags = f.FeatureGroupARN, f.Tags
		}
	case "monitoring-schedule":
		if m, ok := rs.schedules[key]; ok {
			resourceARN, tags = m.MonitoringScheduleARN, m.Tags
		}
	}
	return tags, resourceARN != "" && resourceARN == arn
}

// appOf returns the app an ARN's "{domain}/{owner}/{app type}/{name}" names.
// The ARN does not say whether the owner is a user profile or a space, and
// writes the app type in lower case.
func (rs *regionState) appOf(path string) (*App, bool) {
	parts := strings.Split(path, "/")
	if len(parts) != 4 {
		return nil, false
	}
	i := slices.IndexFunc(appTypes, func(t string) bool { return strings.EqualFold(t, parts[2]) })
	if i < 0 {
		return nil, false
	}
	if a, ok := rs.apps[appKey(parts[0], parts[1], "", appTypes[i], parts[3])]; ok {
		return a, true
	}
	a, ok := rs.apps[appKey(parts[0], "", parts[1], appTypes[i], parts[3])]
	return a, ok
}
