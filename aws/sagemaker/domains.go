package sagemaker

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	statusPending      = "Pending"
	statusInService    = "InService"
	statusDeleting     = "Deleting"
	statusFailed       = "Failed"
	statusDeleteFailed = "Delete_Failed"
	statusUpdating     = "Updating"
	statusUpdateFailed = "Update_Failed"

	retain = "Retain"
)

var (
	studioStatuses = []string{statusDeleting, statusFailed, statusInService, statusPending, statusUpdating, statusUpdateFailed, statusDeleteFailed}
	authModes      = []string{"SSO", "IAM"}
)

// Domain is a SageMaker Studio domain.
type Domain struct {
	// Region is where the domain is. The server sets it.
	Region     string
	DomainID   string
	DomainARN  string
	DomainName string
	// Status is Pending, InService, Failed, Deleting or Delete_Failed.
	Status        string
	FailureReason string
	// AuthMode is IAM or SSO.
	AuthMode string
	// AppNetworkAccessType is PublicInternetOnly unless the create set VpcOnly.
	AppNetworkAccessType       string
	AppSecurityGroupManagement string
	VPCID                      string
	SubnetIDs                  []string
	// ExecutionRole and SecurityGroups are those of DefaultUserSettings.
	ExecutionRole  string
	SecurityGroups []string
	// DomainSecurityGroupIDs are DomainSettings' SecurityGroupIds.
	DomainSecurityGroupIDs []string
	// SpaceExecutionRole is DefaultSpaceSettings' execution role, if set.
	SpaceExecutionRole string
	// DefaultUserSettings, DomainSettings and DefaultSpaceSettings are the
	// JSON objects the create sent, which describes return as sent.
	DefaultUserSettings  json.RawMessage
	DomainSettings       json.RawMessage
	DefaultSpaceSettings json.RawMessage
	// HomeEFSFileSystemID is the domain's home file system, empty when the
	// create set HomeEfsFileSystemCreation to Disabled.
	HomeEFSFileSystemID       string
	HomeEFSFileSystemCreation string
	HomeEFSFileSystemKMSKeyID string
	KMSKeyID                  string
	// SecurityGroupIDForDomainBoundary is the security group SageMaker makes
	// for traffic between the domain's apps.
	SecurityGroupIDForDomainBoundary string
	// TagPropagation is DISABLED unless the create set ENABLED.
	TagPropagation string
	URL            string
	// RetentionPolicy is the HomeEfsFileSystem retention of the
	// DeleteDomain call that is deleting the domain, Retain unless it set
	// Delete.
	RetentionPolicy  string
	Tags             map[string]string
	CreationTime     time.Time
	LastModifiedTime time.Time

	seq     uint64
	wait    int
	failure string
	uids    int
}

func (d *Domain) clone() Domain {
	c := *d
	c.SubnetIDs = slices.Clone(d.SubnetIDs)
	c.SecurityGroups = slices.Clone(d.SecurityGroups)
	c.DomainSecurityGroupIDs = slices.Clone(d.DomainSecurityGroupIDs)
	c.DefaultUserSettings = bytes.Clone(d.DefaultUserSettings)
	c.DomainSettings = bytes.Clone(d.DomainSettings)
	c.DefaultSpaceSettings = bytes.Clone(d.DefaultSpaceSettings)
	c.Tags = maps.Clone(d.Tags)
	return c
}

// RetainedFileSystem is the home EFS file system of a deleted domain, which
// SageMaker leaves in the account unless DeleteDomain's RetentionPolicy says
// to delete it.
type RetainedFileSystem struct {
	Region       string
	DomainID     string
	FileSystemID string
}

type tagJSON struct {
	Key   *string `json:"Key"`
	Value *string `json:"Value"`
}

// userSettingsJSON is the part of a UserSettings object the server reads.
type userSettingsJSON struct {
	ExecutionRole  *string  `json:"ExecutionRole"`
	SecurityGroups []string `json:"SecurityGroups"`
}

type domainSettingsJSON struct {
	SecurityGroupIds []string `json:"SecurityGroupIds"`
}

type createDomainInput struct {
	AppNetworkAccessType       *string
	AppSecurityGroupManagement *string
	AuthMode                   *string
	DefaultSpaceSettings       json.RawMessage
	DefaultUserSettings        json.RawMessage
	DomainName                 *string
	DomainSettings             json.RawMessage
	HomeEfsFileSystemCreation  *string
	HomeEfsFileSystemKmsKeyId  *string
	KmsKeyId                   *string
	SubnetIds                  []string
	TagPropagation             *string
	Tags                       []tagJSON
	VpcId                      *string
}

type createDomainOutput struct {
	DomainArn string
	DomainId  string
	Url       string
}

type describeDomainInput struct {
	DomainId *string
}

type describeDomainOutput struct {
	AppNetworkAccessType             string          `json:",omitempty"`
	AppSecurityGroupManagement       string          `json:",omitempty"`
	AuthMode                         string          `json:",omitempty"`
	CreationTime                     epoch           `json:",omitzero"`
	DefaultSpaceSettings             json.RawMessage `json:",omitempty"`
	DefaultUserSettings              json.RawMessage `json:",omitempty"`
	DomainArn                        string          `json:",omitempty"`
	DomainId                         string          `json:",omitempty"`
	DomainName                       string          `json:",omitempty"`
	DomainSettings                   json.RawMessage `json:",omitempty"`
	FailureReason                    string          `json:",omitempty"`
	HomeEfsFileSystemCreation        string          `json:",omitempty"`
	HomeEfsFileSystemId              string          `json:",omitempty"`
	HomeEfsFileSystemKmsKeyId        string          `json:",omitempty"`
	KmsKeyId                         string          `json:",omitempty"`
	LastModifiedTime                 epoch           `json:",omitzero"`
	SecurityGroupIdForDomainBoundary string          `json:",omitempty"`
	Status                           string          `json:",omitempty"`
	SubnetIds                        []string        `json:",omitempty"`
	TagPropagation                   string          `json:",omitempty"`
	Url                              string          `json:",omitempty"`
	VpcId                            string          `json:",omitempty"`
}

type listDomainsInput struct {
	MaxResults *int32
	NextToken  *string
}

type domainDetailsJSON struct {
	CreationTime     epoch
	DomainArn        string
	DomainId         string
	DomainName       string
	LastModifiedTime epoch
	Status           string
	Url              string
}

type listDomainsOutput struct {
	Domains   []domainDetailsJSON
	NextToken *string `json:",omitempty"`
}

type deleteDomainInput struct {
	DomainId        *string
	RetentionPolicy *struct {
		HomeEfsFileSystem *string
	}
}

// present reports whether raw holds a value other than null.
func present(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

// settingsOf reads the members the server checks from a settings object, which must be a JSON object when present.
func settingsOf(raw json.RawMessage, path string, into any) *apiError {
	if !present(raw) {
		return nil
	}
	if bytes.TrimSpace(raw)[0] != '{' {
		return serializationError("squall: %s must be a JSON object", path)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return serializationError("squall: could not read %s: %v", path, err)
	}
	return nil
}

func tagsOf(v *violations, tags []tagJSON) map[string]string {
	if len(tags) > 50 {
		*v = append(*v, "Value at 'tags' failed to satisfy constraint: Member must have length less than or equal to 50")
	}
	var out map[string]string
	for i, t := range tags {
		path := fmt.Sprintf("tags.%d.member.", i+1)
		v.str(t.Key, path+"key", tagKeyFormat, true)
		v.str(t.Value, path+"value", tagValueFormat, true)
		if t.Key == nil || t.Value == nil {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[*t.Key] = *t.Value
	}
	return out
}

func duplicateTags(tags []tagJSON, kept map[string]string) *apiError {
	if len(kept) < len(tags) {
		return validationError("Tag keys must be unique per resource.")
	}
	return nil
}

func (s *Server) checkRole(role string) *apiError {
	if role == "" || s.assumable == nil || s.assumable(role) {
		return nil
	}
	return validationError(`The execution role ARN "%s" is invalid. Please ensure that the role exists and that its trust relationship policy `+
		`allows the action "sts:AssumeRole" for the service principal "sagemaker.amazonaws.com".`, role)
}

func (s *Server) createDomain(c *call, in *createDomainInput) (any, *apiError) {
	var v violations
	v.str(in.DomainName, "domainName", nameFormat, true)
	v.enum(in.AuthMode, "authMode", authModes, true)
	if !present(in.DefaultUserSettings) {
		v.add(nil, "defaultUserSettings", "not be null")
	}
	v.enum(in.AppNetworkAccessType, "appNetworkAccessType", []string{"PublicInternetOnly", "VpcOnly"}, false)
	v.enum(in.AppSecurityGroupManagement, "appSecurityGroupManagement", []string{"Service", "Customer"}, false)
	v.enum(in.HomeEfsFileSystemCreation, "homeEfsFileSystemCreation", []string{"Enabled", "Disabled"}, false)
	v.enum(in.TagPropagation, "tagPropagation", []string{"ENABLED", "DISABLED"}, false)
	v.str(in.KmsKeyId, "kmsKeyId", kmsKeyFormat, false)
	v.str(in.HomeEfsFileSystemKmsKeyId, "homeEfsFileSystemKmsKeyId", kmsKeyFormat, false)
	v.list(in.SubnetIds, "subnetIds", networkIDFormat, 1, 16)
	v.str(in.VpcId, "vpcId", networkIDFormat, false)
	var user userSettingsJSON
	if err := settingsOf(in.DefaultUserSettings, "DefaultUserSettings", &user); err != nil {
		return nil, err
	}
	v.str(user.ExecutionRole, "defaultUserSettings.executionRole", roleFormat, false)
	v.list(user.SecurityGroups, "defaultUserSettings.securityGroups", networkIDFormat, 0, 5)
	var domain domainSettingsJSON
	if err := settingsOf(in.DomainSettings, "DomainSettings", &domain); err != nil {
		return nil, err
	}
	v.list(domain.SecurityGroupIds, "domainSettings.securityGroupIds", networkIDFormat, 0, 3)
	var space userSettingsJSON
	if err := settingsOf(in.DefaultSpaceSettings, "DefaultSpaceSettings", &space); err != nil {
		return nil, err
	}
	v.str(space.ExecutionRole, "defaultSpaceSettings.executionRole", roleFormat, false)
	v.list(space.SecurityGroups, "defaultSpaceSettings.securityGroups", networkIDFormat, 0, 5)
	tags := tagsOf(&v, in.Tags)
	if err := v.err(); err != nil {
		return nil, err
	}
	if err := duplicateTags(in.Tags, tags); err != nil {
		return nil, err
	}
	if in.VpcId == nil || len(in.SubnetIds) == 0 {
		return nil, validationError("A domain needs a VpcId and SubnetIds.")
	}
	if user.ExecutionRole == nil {
		return nil, validationError("DefaultUserSettings must have an ExecutionRole.")
	}
	for _, role := range []*string{user.ExecutionRole, space.ExecutionRole} {
		if err := s.checkRole(deref(role)); err != nil {
			return nil, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.region(c.region)
	if s.domainLimit > 0 && len(rs.domains) >= s.domainLimit {
		return nil, limitExceeded("Maximum number of domains allowed per account per region", "Domains", s.domainLimit, len(rs.domains))
	}
	t := now()
	d := &Domain{
		Region: c.region, DomainID: c.id, DomainARN: s.arn(c.region, "domain/"+c.id), DomainName: *in.DomainName,
		Status: statusPending, AuthMode: *in.AuthMode, AppNetworkAccessType: "PublicInternetOnly",
		AppSecurityGroupManagement: deref(in.AppSecurityGroupManagement), VPCID: *in.VpcId, SubnetIDs: slices.Clone(in.SubnetIds),
		ExecutionRole: *user.ExecutionRole, SecurityGroups: slices.Clone(user.SecurityGroups),
		DomainSecurityGroupIDs: slices.Clone(domain.SecurityGroupIds), SpaceExecutionRole: deref(space.ExecutionRole),
		DefaultUserSettings: compact(in.DefaultUserSettings), DomainSettings: compact(in.DomainSettings),
		DefaultSpaceSettings:      compact(in.DefaultSpaceSettings),
		HomeEFSFileSystemCreation: deref(in.HomeEfsFileSystemCreation), HomeEFSFileSystemKMSKeyID: deref(in.HomeEfsFileSystemKmsKeyId),
		KMSKeyID: deref(in.KmsKeyId), TagPropagation: "DISABLED",
		URL:  "https://" + c.id + ".studio." + c.region + ".sagemaker.aws",
		Tags: tags, CreationTime: t, LastModifiedTime: t,
		seq: s.next(), wait: s.hold(), failure: c.failure,
	}
	if in.AppNetworkAccessType != nil {
		d.AppNetworkAccessType = *in.AppNetworkAccessType
	}
	if in.TagPropagation != nil {
		d.TagPropagation = *in.TagPropagation
	}
	if d.HomeEFSFileSystemCreation != "Disabled" {
		d.HomeEFSFileSystemID = s.newID("fs", 17)
	}
	d.SecurityGroupIDForDomainBoundary = s.newID("sg", 17)
	rs.domains[d.DomainID] = d
	return createDomainOutput{DomainArn: d.DomainARN, DomainId: d.DomainID, Url: d.URL}, nil
}

func compact(raw json.RawMessage) json.RawMessage {
	if !present(raw) {
		return nil
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return bytes.Clone(raw)
	}
	return b.Bytes()
}

// lookDomain returns the domain with id in region after counting a look at
// it, or a ResourceNotFound error. The caller holds s.mu.
func (s *Server) lookDomain(region, id string) (*Domain, *apiError) {
	rs := s.lookupRegion(region)
	d, ok := rs.domains[id]
	if ok {
		s.advanceDomain(rs, d)
		_, ok = rs.domains[id]
	}
	if !ok {
		return nil, notFound("Domain %s does not exist.", s.arn(region, "domain/"+id))
	}
	return d, nil
}

func (s *Server) advanceDomain(rs *regionState, d *Domain) {
	if (d.Status == statusPending || d.Status == statusDeleting) && s.due(&d.wait) {
		s.settleDomain(rs, d)
	}
}

// settleDomain completes d's creation or deletion. The caller holds s.mu.
func (s *Server) settleDomain(rs *regionState, d *Domain) {
	switch d.Status {
	case statusPending:
		d.Status = statusInService
		if d.failure != "" {
			d.Status, d.FailureReason = statusFailed, d.failure
		}
	case statusDeleting:
		if d.failure != "" {
			d.Status, d.FailureReason = statusDeleteFailed, d.failure
			break
		}
		for key, a := range rs.apps {
			if a.DomainID == d.DomainID {
				delete(rs.apps, key)
			}
		}
		delete(rs.domains, d.DomainID)
		if d.HomeEFSFileSystemID != "" && d.RetentionPolicy == retain {
			s.retained = append(s.retained, RetainedFileSystem{Region: d.Region, DomainID: d.DomainID, FileSystemID: d.HomeEFSFileSystemID})
		}
	default:
		return
	}
	d.wait, d.failure, d.LastModifiedTime = 0, "", now()
}

func (s *Server) describeDomain(c *call, in *describeDomainInput) (any, *apiError) {
	var v violations
	v.str(in.DomainId, "domainId", domainIDFormat, true)
	if err := v.err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.lookDomain(c.region, *in.DomainId)
	if err != nil {
		return nil, err
	}
	return describeDomainOutput{
		AppNetworkAccessType: d.AppNetworkAccessType, AppSecurityGroupManagement: d.AppSecurityGroupManagement,
		AuthMode: d.AuthMode, CreationTime: epoch(d.CreationTime), DefaultSpaceSettings: bytes.Clone(d.DefaultSpaceSettings),
		DefaultUserSettings: bytes.Clone(d.DefaultUserSettings), DomainArn: d.DomainARN, DomainId: d.DomainID,
		DomainName: d.DomainName, DomainSettings: bytes.Clone(d.DomainSettings), FailureReason: d.FailureReason,
		HomeEfsFileSystemCreation: d.HomeEFSFileSystemCreation, HomeEfsFileSystemId: d.HomeEFSFileSystemID,
		HomeEfsFileSystemKmsKeyId: d.HomeEFSFileSystemKMSKeyID, KmsKeyId: d.KMSKeyID,
		LastModifiedTime: epoch(d.LastModifiedTime), SecurityGroupIdForDomainBoundary: d.SecurityGroupIDForDomainBoundary,
		Status: d.Status, SubnetIds: slices.Clone(d.SubnetIDs), TagPropagation: d.TagPropagation, Url: d.URL, VpcId: d.VPCID,
	}, nil
}

func (s *Server) listDomains(c *call, in *listDomainsInput) (any, *apiError) {
	var v violations
	p, err := pagingOf(&v, pageInput{MaxResults: in.MaxResults, NextToken: in.NextToken}, "Ascending")
	if err := v.err(); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	for _, d := range slices.Collect(maps.Values(rs.domains)) {
		s.advanceDomain(rs, d)
	}
	page, next := paginate(slices.Collect(maps.Values(rs.domains)), func(d *Domain) sortKey { return timeKey(d.CreationTime, d.seq) }, p)
	out := listDomainsOutput{Domains: []domainDetailsJSON{}, NextToken: next}
	for _, d := range page {
		out.Domains = append(out.Domains, domainDetailsJSON{
			CreationTime: epoch(d.CreationTime), DomainArn: d.DomainARN, DomainId: d.DomainID, DomainName: d.DomainName,
			LastModifiedTime: epoch(d.LastModifiedTime), Status: d.Status, Url: d.URL,
		})
	}
	return out, nil
}

func (s *Server) deleteDomain(c *call, in *deleteDomainInput) (any, *apiError) {
	var v violations
	v.str(in.DomainId, "domainId", domainIDFormat, true)
	retention := retain
	if in.RetentionPolicy != nil {
		v.enum(in.RetentionPolicy.HomeEfsFileSystem, "retentionPolicy.homeEfsFileSystem", []string{retain, "Delete"}, false)
		if in.RetentionPolicy.HomeEfsFileSystem != nil {
			retention = *in.RetentionPolicy.HomeEfsFileSystem
		}
	}
	if err := v.err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	d, ok := rs.domains[*in.DomainId]
	if !ok {
		return nil, notFound("Domain %s does not exist.", s.arn(c.region, "domain/"+*in.DomainId))
	}
	if d.Status == statusDeleting {
		return struct{}{}, nil
	}
	var held []string
	if slices.ContainsFunc(slices.Collect(maps.Values(rs.profiles)), func(p *UserProfile) bool { return p.DomainID == d.DomainID }) {
		held = append(held, "user profiles")
	}
	if slices.ContainsFunc(slices.Collect(maps.Values(rs.spaces)), func(sp *Space) bool { return sp.DomainID == d.DomainID }) {
		held = append(held, "spaces")
	}
	if slices.ContainsFunc(slices.Collect(maps.Values(rs.apps)), func(a *App) bool { return a.DomainID == d.DomainID && a.live() }) {
		held = append(held, "apps")
	}
	if len(held) > 0 {
		return nil, inUse("Domain %s still has %s. Delete them before deleting the domain.", d.DomainID, strings.Join(held, ", "))
	}
	d.Status, d.FailureReason, d.RetentionPolicy = statusDeleting, "", retention
	d.wait, d.failure, d.LastModifiedTime = s.hold(), c.failure, now()
	return struct{}{}, nil
}

// Domains returns every domain the server holds, ordered by region and
// creation.
func (s *Server) Domains() []Domain {
	s.mu.Lock()
	defer s.mu.Unlock()
	return collect(s, func(rs *regionState) map[string]*Domain { return rs.domains }, func(d *Domain) uint64 { return d.seq }, (*Domain).clone)
}

// LookupDomain returns the domain with id in region.
func (s *Server) LookupDomain(region, id string) (Domain, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.lookupRegion(region).domains[id]
	if !ok {
		return Domain{}, false
	}
	return d.clone(), true
}

// RetainedFileSystems returns the home file systems of deleted domains that
// SageMaker left in the account, in the order their domains went.
func (s *Server) RetainedFileSystems() []RetainedFileSystem {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.retained)
}

// collect returns a copy of every resource of one kind, ordered by region
// and then by seq. The caller holds s.mu.
func collect[T any](s *Server, of func(*regionState) map[string]*T, seq func(*T) uint64, clone func(*T) T) []T {
	var out []T
	for _, region := range slices.Sorted(maps.Keys(s.regions)) {
		items := slices.Collect(maps.Values(of(s.regions[region])))
		slices.SortFunc(items, func(a, b *T) int { return cmp.Compare(seq(a), seq(b)) })
		for _, item := range items {
			out = append(out, clone(item))
		}
	}
	return out
}
