package sagemaker

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

var (
	featureGroupStatuses = []string{"Creating", "Created", "CreateFailed", statusDeleting, "DeleteFailed"}
	offlineStoreStatuses = []string{"Active", "Blocked", "Disabled"}
)

// FeatureGroup is a Feature Store feature group. The API cannot create one;
// [Server.PutFeatureGroup] sets one up.
type FeatureGroup struct {
	// Region is where the feature group is. The server sets it.
	Region           string
	FeatureGroupName string
	// FeatureGroupARN names the feature group in lower case, as SageMaker does.
	FeatureGroupARN string
	// Status is Created unless set. Creating settles in Created as lists see
	// it; DeleteFeatureGroup makes it Deleting, after which it goes away.
	Status        string
	FailureReason string
	// OfflineStoreStatus is Active, Blocked, Disabled or empty for a
	// feature group without an offline store.
	OfflineStoreStatus        string
	OfflineStoreBlockedReason string
	Tags                      map[string]string
	CreationTime              time.Time

	seq     uint64
	wait    int
	failure string
}

func (f *FeatureGroup) clone() FeatureGroup {
	c := *f
	c.Tags = maps.Clone(f.Tags)
	return c
}

type listFeatureGroupsInput struct {
	CreationTimeAfter        *epoch
	CreationTimeBefore       *epoch
	FeatureGroupStatusEquals *string
	MaxResults               *int32
	NameContains             *string
	NextToken                *string
	OfflineStoreStatusEquals *string
	SortBy                   *string
	SortOrder                *string
}

type featureGroupSummaryJSON struct {
	CreationTime       epoch
	FeatureGroupArn    string
	FeatureGroupName   string
	FeatureGroupStatus string
	OfflineStoreStatus *offlineStoreStatusJSON `json:",omitempty"`
}

type offlineStoreStatusJSON struct {
	BlockedReason string `json:",omitempty"`
	Status        string
}

type listFeatureGroupsOutput struct {
	FeatureGroupSummaries []featureGroupSummaryJSON
	NextToken             *string `json:",omitempty"`
}

type deleteFeatureGroupInput struct {
	FeatureGroupName *string
}

// PutFeatureGroup stores f in region as if it had been created, replacing
// a feature group of the same name, or of a name that differs only in case,
// since the two would share an ARN. It returns f as stored.
func (s *Server) PutFeatureGroup(region string, f FeatureGroup) (FeatureGroup, error) {
	if !featureGroupFormat.re.MatchString(f.FeatureGroupName) {
		return FeatureGroup{}, fmt.Errorf("sagemaker: feature group name %q is not valid", f.FeatureGroupName)
	}
	f.Status = cmp.Or(f.Status, "Created")
	if !slices.Contains(featureGroupStatuses, f.Status) {
		return FeatureGroup{}, fmt.Errorf("sagemaker: feature group status %q is not valid", f.Status)
	}
	if f.OfflineStoreStatus != "" && !slices.Contains(offlineStoreStatuses, f.OfflineStoreStatus) {
		return FeatureGroup{}, fmt.Errorf("sagemaker: offline store status %q is not valid", f.OfflineStoreStatus)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f.Region, f.FeatureGroupARN = region, s.arn(region, "feature-group/"+strings.ToLower(f.FeatureGroupName))
	f.CreationTime = cmp.Or(f.CreationTime, now())
	f.Tags = maps.Clone(f.Tags)
	f.seq, f.wait, f.failure = s.next(), s.hold(), ""
	s.region(region).features[strings.ToLower(f.FeatureGroupName)] = &f
	return f.clone(), nil
}

func (s *Server) advanceFeatureGroup(rs *regionState, f *FeatureGroup) {
	if (f.Status == "Creating" || f.Status == statusDeleting) && s.due(&f.wait) {
		rs.settleFeatureGroup(f)
	}
}

// settleFeatureGroup completes f's creation or deletion. The caller holds s.mu.
func (rs *regionState) settleFeatureGroup(f *FeatureGroup) {
	switch f.Status {
	case "Creating":
		f.Status = "Created"
	case statusDeleting:
		if f.failure == "" {
			delete(rs.features, strings.ToLower(f.FeatureGroupName))
			return
		}
		f.Status, f.FailureReason = "DeleteFailed", f.failure
	default:
		return
	}
	f.wait, f.failure = 0, ""
}

func (s *Server) listFeatureGroups(c *call, in *listFeatureGroupsInput) (any, *apiError) {
	var v violations
	v.str(in.NameContains, "nameContains", pattern(``, 1, 64), false)
	v.enum(in.FeatureGroupStatusEquals, "featureGroupStatusEquals", featureGroupStatuses, false)
	v.enum(in.OfflineStoreStatusEquals, "offlineStoreStatusEquals", offlineStoreStatuses, false)
	v.enum(in.SortBy, "sortBy", []string{"Name", "FeatureGroupStatus", "OfflineStoreStatus", "CreationTime"}, false)
	p, err := pagingOf(&v, pageInput{in.MaxResults, in.NextToken, in.SortOrder}, "Descending")
	if err := v.err(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	created := timeRange{in.CreationTimeAfter, in.CreationTimeBefore}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	match := func(f *FeatureGroup) bool {
		return contains(f.FeatureGroupName, in.NameContains) && created.holds(f.CreationTime)
	}
	for _, f := range slices.Collect(maps.Values(rs.features)) {
		if match(f) {
			s.advanceFeatureGroup(rs, f)
		}
	}
	var matched []*FeatureGroup
	for _, f := range rs.features {
		if match(f) && (in.FeatureGroupStatusEquals == nil || f.Status == *in.FeatureGroupStatusEquals) &&
			(in.OfflineStoreStatusEquals == nil || f.OfflineStoreStatus == *in.OfflineStoreStatusEquals) {
			matched = append(matched, f)
		}
	}
	page, next := paginate(matched, func(f *FeatureGroup) sortKey {
		switch deref(in.SortBy) {
		case "Name":
			return sortKey{S: f.FeatureGroupName}
		case "FeatureGroupStatus":
			return sortKey{S: f.Status, Seq: f.seq}
		case "OfflineStoreStatus":
			return sortKey{S: f.OfflineStoreStatus, Seq: f.seq}
		}
		return timeKey(f.CreationTime, f.seq)
	}, p)
	out := listFeatureGroupsOutput{FeatureGroupSummaries: []featureGroupSummaryJSON{}, NextToken: next}
	for _, f := range page {
		sum := featureGroupSummaryJSON{
			CreationTime: epoch(f.CreationTime), FeatureGroupArn: f.FeatureGroupARN,
			FeatureGroupName: f.FeatureGroupName, FeatureGroupStatus: f.Status,
		}
		if f.OfflineStoreStatus != "" {
			sum.OfflineStoreStatus = &offlineStoreStatusJSON{BlockedReason: f.OfflineStoreBlockedReason, Status: f.OfflineStoreStatus}
		}
		out.FeatureGroupSummaries = append(out.FeatureGroupSummaries, sum)
	}
	return out, nil
}

func (s *Server) deleteFeatureGroup(c *call, in *deleteFeatureGroupInput) (any, *apiError) {
	var v violations
	v.str(in.FeatureGroupName, "featureGroupName", featureGroupFormat, true)
	if err := v.err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.lookupRegion(c.region).features[strings.ToLower(*in.FeatureGroupName)]
	if !ok || f.FeatureGroupName != *in.FeatureGroupName {
		return nil, notFound("Resource Not Found: Amazon SageMaker can't find a FeatureGroup with name %s", *in.FeatureGroupName)
	}
	if f.Status != statusDeleting {
		f.Status, f.FailureReason = statusDeleting, ""
		f.wait, f.failure = s.hold(), c.failure
	}
	return struct{}{}, nil
}

// FeatureGroups returns every feature group the server holds, ordered by
// region and creation.
func (s *Server) FeatureGroups() []FeatureGroup {
	s.mu.Lock()
	defer s.mu.Unlock()
	return collect(s, func(rs *regionState) map[string]*FeatureGroup { return rs.features }, func(f *FeatureGroup) uint64 { return f.seq }, (*FeatureGroup).clone)
}
