package sagemaker

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

// ErrNotFound is returned by the server's methods for a resource it does not hold.
var ErrNotFound = errors.New("sagemaker: resource not found")

var (
	appTypes     = []string{"JupyterServer", "KernelGateway", "DetailedProfiler", "TensorBoard", "CodeEditor", "JupyterLab", "RStudioServerPro", "RSessionGateway", "Canvas"}
	sharingTypes = []string{"Private", "Shared"}
)

// Space is a space in a domain. The API cannot create one; [Server.PutSpace]
// sets one up.
type Space struct {
	// Region is where the space's domain is. The server sets it.
	Region           string
	DomainID         string
	SpaceName        string
	SpaceARN         string
	SpaceDisplayName string
	// Status is InService unless set. Pending and Updating settle in
	// InService as lists see them; Deleting is DeleteSpace's.
	Status        string
	FailureReason string
	// OwnerUserProfileName is the profile that owns a private space.
	OwnerUserProfileName string
	// SharingType is Private, Shared or empty.
	SharingType string
	// AppType is the type of app the space runs, if set.
	AppType          string
	Tags             map[string]string
	CreationTime     time.Time
	LastModifiedTime time.Time

	seq     uint64
	wait    int
	failure string
}

func (sp *Space) clone() Space {
	c := *sp
	c.Tags = maps.Clone(sp.Tags)
	return c
}

type listSpacesInput struct {
	DomainIdEquals    *string
	MaxResults        *int32
	NextToken         *string
	SortBy            *string
	SortOrder         *string
	SpaceNameContains *string
}

type spaceDetailsJSON struct {
	CreationTime             epoch
	DomainId                 string
	LastModifiedTime         epoch
	OwnershipSettingsSummary *struct {
		OwnerUserProfileName string
	} `json:",omitempty"`
	SpaceDisplayName     string `json:",omitempty"`
	SpaceName            string
	SpaceSettingsSummary *struct {
		AppType string
	} `json:",omitempty"`
	SpaceSharingSettingsSummary *struct {
		SharingType string
	} `json:",omitempty"`
	Status string
}

type listSpacesOutput struct {
	NextToken *string `json:",omitempty"`
	Spaces    []spaceDetailsJSON
}

type deleteSpaceInput struct {
	DomainId  *string
	SpaceName *string
}

// PutSpace stores sp in region as if it had been created, replacing a space
// of the same name in its domain, and returns it as stored. Its domain must
// exist and not be deleting, and its owner, if set, must be a user profile
// of the domain.
func (s *Server) PutSpace(region string, sp Space) (Space, error) {
	if !nameFormat.re.MatchString(sp.SpaceName) {
		return Space{}, fmt.Errorf("sagemaker: space name %q is not valid", sp.SpaceName)
	}
	sp.Status = cmp.Or(sp.Status, statusInService)
	if !slices.Contains(studioStatuses, sp.Status) {
		return Space{}, fmt.Errorf("sagemaker: space status %q is not valid", sp.Status)
	}
	if sp.SharingType != "" && !slices.Contains(sharingTypes, sp.SharingType) {
		return Space{}, fmt.Errorf("sagemaker: sharing type %q is not valid", sp.SharingType)
	}
	if sp.AppType != "" && !slices.Contains(appTypes, sp.AppType) {
		return Space{}, fmt.Errorf("sagemaker: app type %q is not valid", sp.AppType)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(region)
	if err := s.liveDomain(rs, region, sp.DomainID); err != nil {
		return Space{}, err
	}
	if sp.OwnerUserProfileName != "" {
		if _, ok := rs.profiles[profileKey(sp.DomainID, sp.OwnerUserProfileName)]; !ok {
			return Space{}, fmt.Errorf("user profile %s in domain %s: %w", sp.OwnerUserProfileName, sp.DomainID, ErrNotFound)
		}
	}
	key := profileKey(sp.DomainID, sp.SpaceName)
	sp.Region, sp.SpaceARN = region, s.arn(region, "space/"+key)
	sp.CreationTime = cmp.Or(sp.CreationTime, now())
	sp.LastModifiedTime = cmp.Or(sp.LastModifiedTime, sp.CreationTime)
	sp.Tags = maps.Clone(sp.Tags)
	sp.seq, sp.wait, sp.failure = s.next(), s.hold(), ""
	rs.spaces[key] = &sp
	return sp.clone(), nil
}

// liveDomain checks that a domain a seeded resource belongs to exists and is not deleting. The caller holds s.mu.
func (s *Server) liveDomain(rs *regionState, region, id string) error {
	d, ok := rs.domains[id]
	if !ok {
		return fmt.Errorf("domain %s in %s: %w", id, region, ErrNotFound)
	}
	if d.Status == statusDeleting {
		return fmt.Errorf("sagemaker: domain %s in %s is deleting", id, region)
	}
	return nil
}

func (s *Server) advanceSpace(rs *regionState, sp *Space) {
	if (sp.Status == statusPending || sp.Status == statusUpdating || sp.Status == statusDeleting) && s.due(&sp.wait) {
		rs.settleSpace(sp)
	}
}

// settleSpace completes sp's creation, update or deletion. The caller holds s.mu.
func (rs *regionState) settleSpace(sp *Space) {
	switch sp.Status {
	case statusPending, statusUpdating:
		sp.Status = statusInService
	case statusDeleting:
		if sp.failure == "" {
			delete(rs.spaces, profileKey(sp.DomainID, sp.SpaceName))
			return
		}
		sp.Status, sp.FailureReason = statusDeleteFailed, sp.failure
	default:
		return
	}
	sp.wait, sp.failure, sp.LastModifiedTime = 0, "", now()
}

func (s *Server) listSpaces(c *call, in *listSpacesInput) (any, *apiError) {
	var v violations
	v.str(in.DomainIdEquals, "domainIdEquals", domainIDFormat, false)
	v.str(in.SpaceNameContains, "spaceNameContains", nameFormat, false)
	v.enum(in.SortBy, "sortBy", []string{"CreationTime", "LastModifiedTime"}, false)
	p, err := pagingOf(&v, pageInput{in.MaxResults, in.NextToken, in.SortOrder}, "Ascending")
	if err := v.err(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	match := func(sp *Space) bool {
		return (in.DomainIdEquals == nil || sp.DomainID == *in.DomainIdEquals) && contains(sp.SpaceName, in.SpaceNameContains)
	}
	for _, sp := range slices.Collect(maps.Values(rs.spaces)) {
		if match(sp) {
			s.advanceSpace(rs, sp)
		}
	}
	var matched []*Space
	for _, sp := range rs.spaces {
		if match(sp) {
			matched = append(matched, sp)
		}
	}
	sortBy := deref(in.SortBy)
	page, next := paginate(matched, func(sp *Space) sortKey {
		return studioSortKey(sortBy, sp.CreationTime, sp.LastModifiedTime, sp.seq)
	}, p)
	out := listSpacesOutput{NextToken: next, Spaces: []spaceDetailsJSON{}}
	for _, sp := range page {
		d := spaceDetailsJSON{
			CreationTime: epoch(sp.CreationTime), DomainId: sp.DomainID, LastModifiedTime: epoch(sp.LastModifiedTime),
			SpaceDisplayName: sp.SpaceDisplayName, SpaceName: sp.SpaceName, Status: sp.Status,
		}
		if sp.OwnerUserProfileName != "" {
			d.OwnershipSettingsSummary = &struct{ OwnerUserProfileName string }{sp.OwnerUserProfileName}
		}
		if sp.AppType != "" {
			d.SpaceSettingsSummary = &struct{ AppType string }{sp.AppType}
		}
		if sp.SharingType != "" {
			d.SpaceSharingSettingsSummary = &struct{ SharingType string }{sp.SharingType}
		}
		out.Spaces = append(out.Spaces, d)
	}
	return out, nil
}

func (s *Server) deleteSpace(c *call, in *deleteSpaceInput) (any, *apiError) {
	var v violations
	v.str(in.DomainId, "domainId", domainIDFormat, true)
	v.str(in.SpaceName, "spaceName", nameFormat, true)
	if err := v.err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	if _, err := s.domainOf(rs, c.region, *in.DomainId); err != nil {
		return nil, err
	}
	key := profileKey(*in.DomainId, *in.SpaceName)
	sp, ok := rs.spaces[key]
	if !ok {
		return nil, notFound("Space %s does not exist.", s.arn(c.region, "space/"+key))
	}
	if sp.Status == statusDeleting {
		return struct{}{}, nil
	}
	if slices.ContainsFunc(slices.Collect(maps.Values(rs.apps)), func(a *App) bool {
		return a.DomainID == sp.DomainID && a.SpaceName == sp.SpaceName && a.live()
	}) {
		return nil, inUse("Space %s still has apps. Delete them before deleting the space.", sp.SpaceName)
	}
	sp.Status, sp.FailureReason = statusDeleting, ""
	sp.wait, sp.failure, sp.LastModifiedTime = s.hold(), c.failure, now()
	return struct{}{}, nil
}

// Spaces returns every space the server holds, ordered by region and
// creation.
func (s *Server) Spaces() []Space {
	s.mu.Lock()
	defer s.mu.Unlock()
	return collect(s, func(rs *regionState) map[string]*Space { return rs.spaces }, func(sp *Space) uint64 { return sp.seq }, (*Space).clone)
}
