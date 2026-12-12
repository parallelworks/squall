package sagemaker

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

var endpointStatuses = []string{"OutOfService", "Creating", "Updating", "SystemUpdating", "RollingBack", statusInService, statusDeleting, statusFailed, "UpdateRollbackFailed"}

// Endpoint is a model hosting endpoint. The API cannot create one;
// [Server.PutEndpoint] sets one up.
type Endpoint struct {
	// Region is where the endpoint is. The server sets it.
	Region       string
	EndpointName string
	// EndpointARN names the endpoint in lower case, as SageMaker does.
	EndpointARN string
	// Status is InService unless set. Creating, Updating, SystemUpdating and
	// RollingBack settle in InService as lists see them; DeleteEndpoint
	// makes it Deleting, after which it goes away.
	Status           string
	FailureReason    string
	Tags             map[string]string
	CreationTime     time.Time
	LastModifiedTime time.Time

	seq     uint64
	wait    int
	failure string
}

func (e *Endpoint) clone() Endpoint {
	c := *e
	c.Tags = maps.Clone(e.Tags)
	return c
}

type listEndpointsInput struct {
	CreationTimeAfter      *epoch
	CreationTimeBefore     *epoch
	LastModifiedTimeAfter  *epoch
	LastModifiedTimeBefore *epoch
	MaxResults             *int32
	NameContains           *string
	NextToken              *string
	SortBy                 *string
	SortOrder              *string
	StatusEquals           *string
}

type endpointSummaryJSON struct {
	CreationTime     epoch
	EndpointArn      string
	EndpointName     string
	EndpointStatus   string
	LastModifiedTime epoch
}

type listEndpointsOutput struct {
	Endpoints []endpointSummaryJSON
	NextToken *string `json:",omitempty"`
}

type deleteEndpointInput struct {
	EndpointName *string
}

// PutEndpoint stores e in region as if it had been created, replacing an
// endpoint of the same name, or of a name that differs only in case, since
// the two would share an ARN. It returns e as stored.
func (s *Server) PutEndpoint(region string, e Endpoint) (Endpoint, error) {
	if !nameFormat.re.MatchString(e.EndpointName) {
		return Endpoint{}, fmt.Errorf("sagemaker: endpoint name %q is not valid", e.EndpointName)
	}
	e.Status = cmp.Or(e.Status, statusInService)
	if !slices.Contains(endpointStatuses, e.Status) {
		return Endpoint{}, fmt.Errorf("sagemaker: endpoint status %q is not valid", e.Status)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e.Region, e.EndpointARN = region, s.arn(region, "endpoint/"+strings.ToLower(e.EndpointName))
	e.CreationTime = cmp.Or(e.CreationTime, now())
	e.LastModifiedTime = cmp.Or(e.LastModifiedTime, e.CreationTime)
	e.Tags = maps.Clone(e.Tags)
	e.seq, e.wait, e.failure = s.next(), s.hold(), ""
	s.region(region).endpoints[strings.ToLower(e.EndpointName)] = &e
	return e.clone(), nil
}

func (s *Server) advanceEndpoint(rs *regionState, e *Endpoint) {
	switch e.Status {
	case "Creating", "Updating", "SystemUpdating", "RollingBack", statusDeleting:
		if s.due(&e.wait) {
			rs.settleEndpoint(e)
		}
	}
}

// settleEndpoint completes e's creation, update or deletion. The caller holds s.mu.
func (rs *regionState) settleEndpoint(e *Endpoint) {
	switch e.Status {
	case "Creating", "Updating", "SystemUpdating", "RollingBack":
		e.Status = statusInService
	case statusDeleting:
		if e.failure == "" {
			delete(rs.endpoints, strings.ToLower(e.EndpointName))
			return
		}
		e.Status, e.FailureReason = statusFailed, e.failure
	default:
		return
	}
	e.wait, e.failure, e.LastModifiedTime = 0, "", now()
}

func (s *Server) listEndpoints(c *call, in *listEndpointsInput) (any, *apiError) {
	var v violations
	v.str(in.NameContains, "nameContains", containsFormat, false)
	v.enum(in.StatusEquals, "statusEquals", endpointStatuses, false)
	v.enum(in.SortBy, "sortBy", []string{"Name", "CreationTime", "Status"}, false)
	p, err := pagingOf(&v, pageInput{in.MaxResults, in.NextToken, in.SortOrder}, "Descending")
	if err := v.err(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	created := timeRange{in.CreationTimeAfter, in.CreationTimeBefore}
	modified := timeRange{in.LastModifiedTimeAfter, in.LastModifiedTimeBefore}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	for _, e := range slices.Collect(maps.Values(rs.endpoints)) {
		if contains(e.EndpointName, in.NameContains) && created.holds(e.CreationTime) {
			s.advanceEndpoint(rs, e)
		}
	}
	var matched []*Endpoint
	for _, e := range rs.endpoints {
		if contains(e.EndpointName, in.NameContains) && created.holds(e.CreationTime) && modified.holds(e.LastModifiedTime) &&
			(in.StatusEquals == nil || e.Status == *in.StatusEquals) {
			matched = append(matched, e)
		}
	}
	page, next := paginate(matched, func(e *Endpoint) sortKey {
		switch deref(in.SortBy) {
		case "Name":
			return sortKey{S: e.EndpointName}
		case "Status":
			return sortKey{S: e.Status, Seq: e.seq}
		}
		return timeKey(e.CreationTime, e.seq)
	}, p)
	out := listEndpointsOutput{Endpoints: []endpointSummaryJSON{}, NextToken: next}
	for _, e := range page {
		out.Endpoints = append(out.Endpoints, endpointSummaryJSON{
			CreationTime: epoch(e.CreationTime), EndpointArn: e.EndpointARN, EndpointName: e.EndpointName,
			EndpointStatus: e.Status, LastModifiedTime: epoch(e.LastModifiedTime),
		})
	}
	return out, nil
}

func (s *Server) deleteEndpoint(c *call, in *deleteEndpointInput) (any, *apiError) {
	var v violations
	v.str(in.EndpointName, "endpointName", nameFormat, true)
	if err := v.err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.lookupRegion(c.region).endpoints[strings.ToLower(*in.EndpointName)]
	if !ok || e.EndpointName != *in.EndpointName {
		return nil, validationError(`Could not find endpoint "%s".`, s.arn(c.region, "endpoint/"+strings.ToLower(*in.EndpointName)))
	}
	if e.Status != statusDeleting {
		e.Status, e.FailureReason = statusDeleting, ""
		e.wait, e.failure, e.LastModifiedTime = s.hold(), c.failure, now()
	}
	return struct{}{}, nil
}

// Endpoints returns every endpoint the server holds, ordered by region and
// creation.
func (s *Server) Endpoints() []Endpoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	return collect(s, func(rs *regionState) map[string]*Endpoint { return rs.endpoints }, func(e *Endpoint) uint64 { return e.seq }, (*Endpoint).clone)
}
