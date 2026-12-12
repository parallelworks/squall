package sagemaker

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

const firstUID = 200001

// UserProfile is a user profile in a domain.
type UserProfile struct {
	// Region is where the profile's domain is. The server sets it.
	Region          string
	DomainID        string
	UserProfileName string
	UserProfileARN  string
	// Status is Pending, InService, Failed, Deleting or Delete_Failed.
	Status        string
	FailureReason string
	// ExecutionRole and SecurityGroups are those of UserSettings.
	ExecutionRole  string
	SecurityGroups []string
	// UserSettings is the JSON object the create sent, which describes
	// return as sent.
	UserSettings json.RawMessage
	// HomeEFSFileSystemUID is the profile's user ID on the domain's home
	// file system, empty when the domain has none.
	HomeEFSFileSystemUID       string
	SingleSignOnUserIdentifier string
	SingleSignOnUserValue      string
	Tags                       map[string]string
	CreationTime               time.Time
	LastModifiedTime           time.Time

	seq     uint64
	wait    int
	failure string
}

func (p *UserProfile) clone() UserProfile {
	c := *p
	c.SecurityGroups = slices.Clone(p.SecurityGroups)
	c.UserSettings = bytes.Clone(p.UserSettings)
	c.Tags = maps.Clone(p.Tags)
	return c
}

func profileKey(domainID, name string) string { return domainID + "/" + name }

type createUserProfileInput struct {
	DomainId                   *string
	UserProfileName            *string
	SingleSignOnUserIdentifier *string
	SingleSignOnUserValue      *string
	Tags                       []tagJSON
	UserSettings               json.RawMessage
}

type createUserProfileOutput struct {
	UserProfileArn string
}

type profileInput struct {
	DomainId        *string
	UserProfileName *string
}

type describeUserProfileOutput struct {
	CreationTime               epoch
	DomainId                   string
	FailureReason              string `json:",omitempty"`
	HomeEfsFileSystemUid       string `json:",omitempty"`
	LastModifiedTime           epoch
	SingleSignOnUserIdentifier string `json:",omitempty"`
	SingleSignOnUserValue      string `json:",omitempty"`
	Status                     string
	UserProfileArn             string
	UserProfileName            string
	UserSettings               json.RawMessage `json:",omitempty"`
}

type listUserProfilesInput struct {
	DomainIdEquals          *string
	MaxResults              *int32
	NextToken               *string
	SortBy                  *string
	SortOrder               *string
	UserProfileNameContains *string
}

type userProfileDetailsJSON struct {
	CreationTime     epoch
	DomainId         string
	LastModifiedTime epoch
	Status           string
	UserProfileName  string
}

type listUserProfilesOutput struct {
	NextToken    *string `json:",omitempty"`
	UserProfiles []userProfileDetailsJSON
}

func checkProfile(v *violations, in *profileInput) {
	v.str(in.DomainId, "domainId", domainIDFormat, true)
	v.str(in.UserProfileName, "userProfileName", nameFormat, true)
}

func (s *Server) createUserProfile(c *call, in *createUserProfileInput) (any, *apiError) {
	var v violations
	checkProfile(&v, &profileInput{in.DomainId, in.UserProfileName})
	v.enum(in.SingleSignOnUserIdentifier, "singleSignOnUserIdentifier", []string{"UserName"}, false)
	v.str(in.SingleSignOnUserValue, "singleSignOnUserValue", pattern(``, 0, 256), false)
	var user userSettingsJSON
	if err := settingsOf(in.UserSettings, "UserSettings", &user); err != nil {
		return nil, err
	}
	v.str(user.ExecutionRole, "userSettings.executionRole", roleFormat, false)
	v.list(user.SecurityGroups, "userSettings.securityGroups", networkIDFormat, 0, 5)
	tags := tagsOf(&v, in.Tags)
	if err := v.err(); err != nil {
		return nil, err
	}
	if err := duplicateTags(in.Tags, tags); err != nil {
		return nil, err
	}
	if err := s.checkRole(deref(user.ExecutionRole)); err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	d, ok := rs.domains[*in.DomainId]
	if !ok {
		return nil, notFound("Domain %s does not exist.", s.arn(c.region, "domain/"+*in.DomainId))
	}
	if d.Status != statusInService {
		return nil, validationError("Domain %s is in %s status; user profiles can be created only while it is InService.", d.DomainID, d.Status)
	}
	sso := in.SingleSignOnUserIdentifier != nil || in.SingleSignOnUserValue != nil
	switch {
	case d.AuthMode == "SSO" && (in.SingleSignOnUserIdentifier == nil || in.SingleSignOnUserValue == nil):
		return nil, validationError("A user profile in a domain that uses SSO needs a SingleSignOnUserIdentifier and SingleSignOnUserValue.")
	case d.AuthMode != "SSO" && sso:
		return nil, validationError("SingleSignOnUserIdentifier and SingleSignOnUserValue apply only to domains that use SSO.")
	}
	key := profileKey(d.DomainID, *in.UserProfileName)
	if _, ok := rs.profiles[key]; ok {
		return nil, inUse("Resource Already Exists: UserProfile with name %s already exists. Choose a different name.", *in.UserProfileName)
	}
	t := now()
	p := &UserProfile{
		Region: c.region, DomainID: d.DomainID, UserProfileName: *in.UserProfileName,
		UserProfileARN: s.arn(c.region, "user-profile/"+key), Status: statusPending,
		ExecutionRole: deref(user.ExecutionRole), SecurityGroups: slices.Clone(user.SecurityGroups),
		UserSettings: compact(in.UserSettings), SingleSignOnUserIdentifier: deref(in.SingleSignOnUserIdentifier),
		SingleSignOnUserValue: deref(in.SingleSignOnUserValue), Tags: tags, CreationTime: t, LastModifiedTime: t,
		seq: s.next(), wait: s.hold(), failure: c.failure,
	}
	if d.HomeEFSFileSystemID != "" {
		p.HomeEFSFileSystemUID = strconv.Itoa(firstUID + d.uids)
		d.uids++
	}
	rs.profiles[key] = p
	return createUserProfileOutput{UserProfileArn: p.UserProfileARN}, nil
}

// domainOf returns the domain with id in region, or a ResourceNotFound
// error, without counting a look at it. The caller holds s.mu.
func (s *Server) domainOf(rs *regionState, region, id string) (*Domain, *apiError) {
	d, ok := rs.domains[id]
	if !ok {
		return nil, notFound("Domain %s does not exist.", s.arn(region, "domain/"+id))
	}
	return d, nil
}

func (s *Server) advanceProfile(rs *regionState, p *UserProfile) {
	if (p.Status == statusPending || p.Status == statusDeleting) && s.due(&p.wait) {
		rs.settleProfile(p)
	}
}

// settleProfile completes p's creation or deletion. The caller holds s.mu.
func (rs *regionState) settleProfile(p *UserProfile) {
	switch p.Status {
	case statusPending:
		p.Status = statusInService
		if p.failure != "" {
			p.Status, p.FailureReason = statusFailed, p.failure
		}
	case statusDeleting:
		if p.failure == "" {
			delete(rs.profiles, profileKey(p.DomainID, p.UserProfileName))
			return
		}
		p.Status, p.FailureReason = statusDeleteFailed, p.failure
	default:
		return
	}
	p.wait, p.failure, p.LastModifiedTime = 0, "", now()
}

func (s *Server) describeUserProfile(c *call, in *profileInput) (any, *apiError) {
	var v violations
	checkProfile(&v, in)
	if err := v.err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	if _, err := s.domainOf(rs, c.region, *in.DomainId); err != nil {
		return nil, err
	}
	key := profileKey(*in.DomainId, *in.UserProfileName)
	p, ok := rs.profiles[key]
	if ok {
		s.advanceProfile(rs, p)
		_, ok = rs.profiles[key]
	}
	if !ok {
		return nil, notFound("User profile %s does not exist.", s.arn(c.region, "user-profile/"+key))
	}
	return describeUserProfileOutput{
		CreationTime: epoch(p.CreationTime), DomainId: p.DomainID, FailureReason: p.FailureReason,
		HomeEfsFileSystemUid: p.HomeEFSFileSystemUID, LastModifiedTime: epoch(p.LastModifiedTime),
		SingleSignOnUserIdentifier: p.SingleSignOnUserIdentifier, SingleSignOnUserValue: p.SingleSignOnUserValue,
		Status: p.Status, UserProfileArn: p.UserProfileARN, UserProfileName: p.UserProfileName,
		UserSettings: bytes.Clone(p.UserSettings),
	}, nil
}

// studioSortKey orders a domain's user profiles or spaces by CreationTime or LastModifiedTime.
func studioSortKey(sortBy string, created, modified time.Time, seq uint64) sortKey {
	if sortBy == "LastModifiedTime" {
		return timeKey(modified, seq)
	}
	return timeKey(created, seq)
}

// contains reports whether name contains part, ignoring case; an absent part matches every name.
func contains(name string, part *string) bool {
	return part == nil || strings.Contains(strings.ToLower(name), strings.ToLower(*part))
}

func (s *Server) listUserProfiles(c *call, in *listUserProfilesInput) (any, *apiError) {
	var v violations
	v.str(in.DomainIdEquals, "domainIdEquals", domainIDFormat, false)
	v.str(in.UserProfileNameContains, "userProfileNameContains", nameFormat, false)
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
	match := func(up *UserProfile) bool {
		return (in.DomainIdEquals == nil || up.DomainID == *in.DomainIdEquals) && contains(up.UserProfileName, in.UserProfileNameContains)
	}
	for _, up := range slices.Collect(maps.Values(rs.profiles)) {
		if match(up) {
			s.advanceProfile(rs, up)
		}
	}
	var matched []*UserProfile
	for _, up := range rs.profiles {
		if match(up) {
			matched = append(matched, up)
		}
	}
	sortBy := deref(in.SortBy)
	page, next := paginate(matched, func(up *UserProfile) sortKey {
		return studioSortKey(sortBy, up.CreationTime, up.LastModifiedTime, up.seq)
	}, p)
	out := listUserProfilesOutput{NextToken: next, UserProfiles: []userProfileDetailsJSON{}}
	for _, up := range page {
		out.UserProfiles = append(out.UserProfiles, userProfileDetailsJSON{
			CreationTime: epoch(up.CreationTime), DomainId: up.DomainID, LastModifiedTime: epoch(up.LastModifiedTime),
			Status: up.Status, UserProfileName: up.UserProfileName,
		})
	}
	return out, nil
}

func (s *Server) deleteUserProfile(c *call, in *profileInput) (any, *apiError) {
	var v violations
	checkProfile(&v, in)
	if err := v.err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	if _, err := s.domainOf(rs, c.region, *in.DomainId); err != nil {
		return nil, err
	}
	key := profileKey(*in.DomainId, *in.UserProfileName)
	p, ok := rs.profiles[key]
	if !ok {
		return nil, notFound("User profile %s does not exist.", s.arn(c.region, "user-profile/"+key))
	}
	if p.Status == statusDeleting {
		return struct{}{}, nil
	}
	var held []string
	if slices.ContainsFunc(slices.Collect(maps.Values(rs.apps)), func(a *App) bool {
		return a.DomainID == p.DomainID && a.UserProfileName == p.UserProfileName && a.live()
	}) {
		held = append(held, "apps")
	}
	if slices.ContainsFunc(slices.Collect(maps.Values(rs.spaces)), func(sp *Space) bool {
		return sp.DomainID == p.DomainID && sp.OwnerUserProfileName == p.UserProfileName
	}) {
		held = append(held, "spaces")
	}
	if len(held) > 0 {
		return nil, inUse("User profile %s still has %s. Delete them before deleting the user profile.", p.UserProfileName, strings.Join(held, ", "))
	}
	p.Status, p.FailureReason = statusDeleting, ""
	p.wait, p.failure, p.LastModifiedTime = s.hold(), c.failure, now()
	return struct{}{}, nil
}

// UserProfiles returns every user profile the server holds, ordered by
// region and creation.
func (s *Server) UserProfiles() []UserProfile {
	s.mu.Lock()
	defer s.mu.Unlock()
	return collect(s, func(rs *regionState) map[string]*UserProfile { return rs.profiles }, func(p *UserProfile) uint64 { return p.seq }, (*UserProfile).clone)
}

// LookupUserProfile returns the user profile name in the domain with
// domainID in region.
func (s *Server) LookupUserProfile(region, domainID, name string) (UserProfile, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.lookupRegion(region).profiles[profileKey(domainID, name)]
	if !ok {
		return UserProfile{}, false
	}
	return p.clone(), true
}
