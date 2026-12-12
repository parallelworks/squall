package efs

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	stateCreating  = "creating"
	stateAvailable = "available"
	stateDeleting  = "deleting"
	stateError     = "error"

	performanceGeneralPurpose = "generalPurpose"
	performanceMaxIO          = "maxIO"

	throughputBursting    = "bursting"
	throughputProvisioned = "provisioned"
	throughputElastic     = "elastic"

	maxCreationToken = 64
	// meteredSize is what EFS reports for an empty file system.
	meteredSize = 6144
)

// FileSystem is an EFS file system.
type FileSystem struct {
	// Region is where the file system is. The server sets it.
	Region        string
	FileSystemID  string
	CreationToken string
	CreationTime  time.Time
	// LifeCycleState is creating, available, deleting or error.
	LifeCycleState string
	// PerformanceMode is generalPurpose or maxIO.
	PerformanceMode string
	// ThroughputMode is bursting, provisioned or elastic.
	ThroughputMode string
	// ProvisionedThroughputInMibps is set in provisioned throughput mode only.
	ProvisionedThroughputInMibps float64
	Encrypted                    bool
	// KmsKeyID is the key of an encrypted file system.
	KmsKeyID string
	Backup   bool
	// Tags is nil while the file system has none.
	Tags map[string]string

	// wait counts the describes still to see the file system in transition.
	wait int
	// failure, when set, makes a file system that is creating settle in the
	// error state.
	failure string
}

func (fs *FileSystem) clone() FileSystem {
	c := *fs
	c.Tags = maps.Clone(fs.Tags)
	return c
}

func transitional(state string) bool { return state == stateCreating || state == stateDeleting }

type tagInput struct {
	Key   *string `json:"Key"`
	Value *string `json:"Value"`
}

type createFileSystemInput struct {
	CreationToken                *string    `json:"CreationToken"`
	PerformanceMode              *string    `json:"PerformanceMode"`
	Encrypted                    *bool      `json:"Encrypted"`
	KmsKeyID                     *string    `json:"KmsKeyId"`
	ThroughputMode               *string    `json:"ThroughputMode"`
	ProvisionedThroughputInMibps *float64   `json:"ProvisionedThroughputInMibps"`
	AvailabilityZoneName         *string    `json:"AvailabilityZoneName"`
	Backup                       *bool      `json:"Backup"`
	Tags                         []tagInput `json:"Tags"`
}

type tagJSON struct {
	Key   string `json:"Key"`
	Value string `json:"Value"`
}

type sizeJSON struct {
	Value           int64 `json:"Value"`
	ValueInIA       int64 `json:"ValueInIA"`
	ValueInStandard int64 `json:"ValueInStandard"`
	ValueInArchive  int64 `json:"ValueInArchive"`
}

type protectionJSON struct {
	ReplicationOverwriteProtection string `json:"ReplicationOverwriteProtection"`
}

type fileSystemJSON struct {
	OwnerID                      string         `json:"OwnerId"`
	CreationToken                string         `json:"CreationToken"`
	FileSystemID                 string         `json:"FileSystemId"`
	FileSystemArn                string         `json:"FileSystemArn"`
	CreationTime                 float64        `json:"CreationTime"`
	LifeCycleState               string         `json:"LifeCycleState"`
	Name                         string         `json:"Name,omitzero"`
	NumberOfMountTargets         int            `json:"NumberOfMountTargets"`
	SizeInBytes                  sizeJSON       `json:"SizeInBytes"`
	PerformanceMode              string         `json:"PerformanceMode"`
	Encrypted                    bool           `json:"Encrypted"`
	KmsKeyID                     string         `json:"KmsKeyId,omitzero"`
	ThroughputMode               string         `json:"ThroughputMode"`
	ProvisionedThroughputInMibps float64        `json:"ProvisionedThroughputInMibps,omitzero"`
	Tags                         []tagJSON      `json:"Tags"`
	FileSystemProtection         protectionJSON `json:"FileSystemProtection"`
}

type describeFileSystemsOutput struct {
	Marker      string           `json:"Marker,omitzero"`
	FileSystems []fileSystemJSON `json:"FileSystems"`
	NextMarker  string           `json:"NextMarker,omitzero"`
}

func (s *Server) arn(region, id string) string {
	return "arn:aws:elasticfilesystem:" + region + ":" + s.account + ":file-system/" + id
}

// parseARN reads an EFS ARN's resource type and ID. The ID is "" when the
// ARN is of another partition, region or account, since no resource there
// exists.
func (s *Server) parseARN(region, arn string) (kind, id string, err *apiError) {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[2] != "elasticfilesystem" {
		return "", "", badRequest("%s is not an EFS ARN", arn)
	}
	kind, id, _ = strings.Cut(parts[5], "/")
	if kind != "file-system" && kind != "access-point" || id == "" || strings.Contains(id, "/") {
		return "", "", badRequest("%s is not a file system or access point ARN", arn)
	}
	if parts[1] != "aws" || parts[3] != region || parts[4] != s.account {
		return kind, "", nil
	}
	return kind, id, nil
}

// fileSystemID returns the ID of the file system v names by ID or ARN.
func (s *Server) fileSystemID(region, v string) (string, *apiError) {
	if !strings.HasPrefix(v, "arn:") {
		return v, nil
	}
	kind, id, err := s.parseARN(region, v)
	if err != nil {
		return "", err
	}
	if kind != "file-system" {
		return "", badRequest("%s is not a file system ARN", v)
	}
	return id, nil
}

// lookupFileSystem returns the file system v names by ID or ARN. The caller holds s.mu.
func (s *Server) lookupFileSystem(rs *regionState, region, v string) (*FileSystem, *apiError) {
	id, err := s.fileSystemID(region, v)
	if err != nil {
		return nil, err
	}
	fs, ok := rs.fileSystems[id]
	if !ok {
		return nil, fileSystemNotFound(v)
	}
	return fs, nil
}

// fileSystemTarget names the file system in the path, by ID.
func (s *Server) fileSystemTarget(c *call) string {
	if id, err := s.fileSystemID(c.region, c.id); err == nil && id != "" {
		return c.region + "/" + id
	}
	return c.region + "/" + c.id
}

func (s *Server) render(fs *FileSystem, mountTargets map[string]int) fileSystemJSON {
	tags := []tagJSON{}
	for _, k := range slices.Sorted(maps.Keys(fs.Tags)) {
		tags = append(tags, tagJSON{k, fs.Tags[k]})
	}
	return fileSystemJSON{
		OwnerID: s.account, CreationToken: fs.CreationToken, FileSystemID: fs.FileSystemID,
		FileSystemArn: s.arn(fs.Region, fs.FileSystemID), CreationTime: float64(fs.CreationTime.UnixMilli()) / 1000,
		LifeCycleState: fs.LifeCycleState, Name: fs.Tags["Name"], NumberOfMountTargets: mountTargets[fs.FileSystemID],
		SizeInBytes:     sizeJSON{Value: meteredSize, ValueInStandard: meteredSize},
		PerformanceMode: fs.PerformanceMode, Encrypted: fs.Encrypted, KmsKeyID: fs.KmsKeyID,
		ThroughputMode: fs.ThroughputMode, ProvisionedThroughputInMibps: fs.ProvisionedThroughputInMibps,
		Tags: tags, FileSystemProtection: protectionJSON{"ENABLED"},
	}
}

// mountTargetCounts counts each file system's mount targets. The caller holds s.mu.
func (rs *regionState) mountTargetCounts() map[string]int {
	counts := map[string]int{}
	for _, mt := range rs.mountTargets {
		counts[mt.FileSystemID]++
	}
	return counts
}

func (s *Server) createFileSystemTarget(c *call) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	if in := c.in.(*createFileSystemInput); in.CreationToken != nil {
		if id, ok := rs.tokens[*in.CreationToken]; ok {
			return c.region + "/" + id
		}
	}
	c.newID = unusedID(s, "fs", rs.fileSystems)
	return c.region + "/" + c.newID
}

// checkFileSystem checks a new file system's modes and encryption as EFS
// does, filling in the default modes.
func checkFileSystem(fs *FileSystem) error {
	if fs.PerformanceMode == "" {
		fs.PerformanceMode = performanceGeneralPurpose
	}
	if fs.ThroughputMode == "" {
		fs.ThroughputMode = throughputBursting
	}
	switch {
	case fs.PerformanceMode != performanceGeneralPurpose && fs.PerformanceMode != performanceMaxIO:
		return fmt.Errorf("invalid PerformanceMode %q", fs.PerformanceMode)
	case !slices.Contains([]string{throughputBursting, throughputProvisioned, throughputElastic}, fs.ThroughputMode):
		return fmt.Errorf("invalid ThroughputMode %q", fs.ThroughputMode)
	case fs.ThroughputMode == throughputProvisioned && fs.ProvisionedThroughputInMibps < 1:
		return errors.New("ProvisionedThroughputInMibps of at least 1 is required in provisioned throughput mode")
	case fs.ThroughputMode != throughputProvisioned && fs.ProvisionedThroughputInMibps != 0:
		return fmt.Errorf("ProvisionedThroughputInMibps is only allowed in provisioned throughput mode, not %s", fs.ThroughputMode)
	case fs.PerformanceMode == performanceMaxIO && fs.ThroughputMode == throughputElastic:
		return errors.New("maxIO performance mode is not supported with elastic throughput mode")
	case fs.KmsKeyID != "" && !fs.Encrypted:
		return errors.New("KmsKeyId requires Encrypted to be true")
	}
	return nil
}

func validToken(token string) bool {
	if token == "" || len(token) > maxCreationToken {
		return false
	}
	for i := range len(token) {
		if token[i] < 0x20 || token[i] > 0x7e {
			return false
		}
	}
	return true
}

func (s *Server) createFileSystem(c *call) (int, any, *apiError) {
	in := c.in.(*createFileSystemInput)
	if in.CreationToken == nil || !validToken(*in.CreationToken) {
		return 0, nil, badRequest("CreationToken must be 1 to %d ASCII characters", maxCreationToken)
	}
	token := *in.CreationToken
	fs, invalid := s.newFileSystem(c, in)

	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.lookupRegion(c.region).tokens[token]; ok {
		return 0, nil, fileSystemAlreadyExists(token, id)
	}
	if invalid != nil {
		return 0, nil, invalid
	}
	rs := s.region(c.region)
	fs.FileSystemID = c.newID
	if _, taken := rs.fileSystems[fs.FileSystemID]; fs.FileSystemID == "" || taken {
		fs.FileSystemID = unusedID(s, "fs", rs.fileSystems)
	}
	s.store(rs, fs)
	return http.StatusCreated, s.render(fs, nil), nil
}

// newFileSystem returns the file system a create with a valid token makes,
// or why the rest of the request is invalid.
func (s *Server) newFileSystem(c *call, in *createFileSystemInput) (*FileSystem, *apiError) {
	if in.AvailabilityZoneName != nil {
		return nil, badRequest("squall: One Zone file systems are not supported")
	}
	tags, err := tagMap(in.Tags)
	if err != nil {
		return nil, err
	}
	fs := &FileSystem{
		Region: c.region, CreationToken: *in.CreationToken, CreationTime: time.Now(), LifeCycleState: stateCreating,
		Tags: tags, failure: c.failure, wait: max(s.settleAfter, 0),
	}
	if in.PerformanceMode != nil {
		fs.PerformanceMode = *in.PerformanceMode
	}
	if in.ThroughputMode != nil {
		fs.ThroughputMode = *in.ThroughputMode
	}
	if in.ProvisionedThroughputInMibps != nil {
		fs.ProvisionedThroughputInMibps = *in.ProvisionedThroughputInMibps
	}
	if in.Encrypted != nil {
		fs.Encrypted = *in.Encrypted
	}
	if in.KmsKeyID != nil {
		fs.KmsKeyID = *in.KmsKeyID
	}
	if in.Backup != nil {
		fs.Backup = *in.Backup
	}
	if err := checkFileSystem(fs); err != nil {
		return nil, badRequest("%v", err)
	}
	return fs, nil
}

// store adds fs to rs, filling in the default key of an encrypted file system. The caller holds s.mu.
func (s *Server) store(rs *regionState, fs *FileSystem) {
	if fs.Encrypted && fs.KmsKeyID == "" {
		fs.KmsKeyID = "arn:aws:kms:" + fs.Region + ":" + s.account + ":alias/aws/elasticfilesystem"
	}
	rs.fileSystems[fs.FileSystemID] = fs
	rs.tokens[fs.CreationToken] = fs.FileSystemID
}

func (s *Server) describeFileSystemsTarget(c *call) string {
	if !c.query.Has("FileSystemId") {
		return c.region + "/file-systems"
	}
	c.id = c.query.Get("FileSystemId")
	return s.fileSystemTarget(c)
}

func (s *Server) describeFileSystems(c *call) (int, any, *apiError) {
	limit, err := pageSize(c.query, "MaxItems")
	if err != nil {
		return 0, nil, err
	}
	start, err := pageStart(c.query, "Marker")
	if err != nil {
		return 0, nil, err
	}
	if c.query.Has("FileSystemId") && c.query.Has("CreationToken") {
		return 0, nil, badRequest("squall: DescribeFileSystems takes a FileSystemId or a CreationToken, not both")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	var matched []*FileSystem
	switch {
	case c.query.Has("FileSystemId"):
		v := c.query.Get("FileSystemId")
		fs, err := s.lookupFileSystem(rs, c.region, v)
		if err != nil {
			return 0, nil, err
		}
		if !s.advanceFileSystem(rs, fs) {
			return 0, nil, fileSystemNotFound(v)
		}
		matched = append(matched, fs)
	case c.query.Has("CreationToken"):
		if fs, ok := rs.fileSystems[rs.tokens[c.query.Get("CreationToken")]]; ok && s.advanceFileSystem(rs, fs) {
			matched = append(matched, fs)
		}
	default:
		for _, id := range slices.Sorted(maps.Keys(rs.fileSystems)) {
			if fs := rs.fileSystems[id]; s.advanceFileSystem(rs, fs) {
				matched = append(matched, fs)
			}
		}
	}
	got, next := page(matched, func(fs *FileSystem) string { return fs.FileSystemID }, start, limit)
	counts := rs.mountTargetCounts()
	out := describeFileSystemsOutput{Marker: c.query.Get("Marker"), FileSystems: []fileSystemJSON{}, NextMarker: next}
	for _, fs := range got {
		out.FileSystems = append(out.FileSystems, s.render(fs, counts))
	}
	return http.StatusOK, out, nil
}

func (s *Server) deleteFileSystem(c *call) (int, any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.lookupRegion(c.region)
	fs, err := s.lookupFileSystem(rs, c.region, c.id)
	if err != nil {
		return 0, nil, err
	}
	if rs.mountTargetCounts()[fs.FileSystemID] > 0 {
		return 0, nil, fileSystemInUse(fs.FileSystemID)
	}
	if fs.LifeCycleState != stateDeleting {
		fs.LifeCycleState, fs.wait = stateDeleting, max(s.settleAfter, 0)
	}
	return http.StatusNoContent, nil, nil
}

// advanceFileSystem counts a describe of fs, settling it once enough have
// seen it in transition, and reports whether it still exists. The caller
// holds s.mu.
func (s *Server) advanceFileSystem(rs *regionState, fs *FileSystem) bool {
	if !transitional(fs.LifeCycleState) || s.settleAfter < 0 {
		return true
	}
	if fs.wait > 0 {
		fs.wait--
		return true
	}
	return rs.settleFileSystem(fs)
}

// settleFileSystem completes fs's creation or deletion and reports whether
// it still exists. The caller holds s.mu.
func (rs *regionState) settleFileSystem(fs *FileSystem) bool {
	fs.wait = 0
	switch fs.LifeCycleState {
	case stateCreating:
		fs.LifeCycleState = stateAvailable
		if fs.failure != "" {
			fs.LifeCycleState = stateError
		}
	case stateDeleting:
		delete(rs.fileSystems, fs.FileSystemID)
		if rs.tokens[fs.CreationToken] == fs.FileSystemID {
			delete(rs.tokens, fs.CreationToken)
		}
		return false
	}
	return true
}

// FileSystems returns every file system, ordered by region and ID.
func (s *Server) FileSystems() []FileSystem {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []FileSystem
	for _, region := range slices.Sorted(maps.Keys(s.regions)) {
		rs := s.regions[region]
		for _, id := range slices.Sorted(maps.Keys(rs.fileSystems)) {
			out = append(out, rs.fileSystems[id].clone())
		}
	}
	return out
}

// LookupFileSystem returns the file system with id in region.
func (s *Server) LookupFileSystem(region, id string) (FileSystem, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fs, ok := s.lookupRegion(region).fileSystems[id]
	if !ok {
		return FileSystem{}, false
	}
	return fs.clone(), true
}

// PutFileSystem adds fs to region as though a create had made it, in the
// state it names, available by default; a file system that is creating or
// deleting settles as a created or deleted one does. It takes a fresh ID
// and creation token when fs has none, defaults its modes as
// CreateFileSystem does, and returns it as stored. It fails when the ID or
// creation token is taken or fs is not one CreateFileSystem would make.
func (s *Server) PutFileSystem(region string, fs FileSystem) (FileSystem, error) {
	fs.Region, fs.wait, fs.failure = region, 0, ""
	fs.Tags = maps.Clone(fs.Tags)
	if fs.LifeCycleState == "" {
		fs.LifeCycleState = stateAvailable
	}
	if !slices.Contains([]string{stateCreating, stateAvailable, stateDeleting, stateError}, fs.LifeCycleState) {
		return FileSystem{}, fmt.Errorf("efs: invalid lifecycle state %q", fs.LifeCycleState)
	}
	if transitional(fs.LifeCycleState) {
		fs.wait = max(s.settleAfter, 0)
	}
	if fs.CreationTime.IsZero() {
		fs.CreationTime = time.Now()
	}
	if err := checkFileSystem(&fs); err != nil {
		return FileSystem{}, fmt.Errorf("efs: %w", err)
	}
	if err := checkTags(fs.Tags); err != nil {
		return FileSystem{}, fmt.Errorf("efs: %s", err.Message)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.lookupRegion(region)
	if fs.FileSystemID == "" {
		fs.FileSystemID = unusedID(s, "fs", held.fileSystems)
	}
	if _, ok := held.fileSystems[fs.FileSystemID]; ok {
		return FileSystem{}, fmt.Errorf("efs: file system %s already exists in %s", fs.FileSystemID, region)
	}
	if fs.CreationToken == "" {
		fs.CreationToken = "squall-" + fs.FileSystemID
	}
	if !validToken(fs.CreationToken) {
		return FileSystem{}, fmt.Errorf("efs: invalid creation token %q", fs.CreationToken)
	}
	if id, ok := held.tokens[fs.CreationToken]; ok {
		return FileSystem{}, fmt.Errorf("efs: file system %s already holds creation token %q", id, fs.CreationToken)
	}
	stored := &fs
	s.store(s.region(region), stored)
	return stored.clone(), nil
}

// Settle completes every creation and deletion in progress, as enough
// describes would: file systems and mount targets that are creating become
// available, or end in error, and those that are deleting are gone.
func (s *Server) Settle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rs := range s.regions {
		for _, mt := range rs.mountTargets {
			rs.settleMountTarget(mt)
		}
		for _, fs := range rs.fileSystems {
			rs.settleFileSystem(fs)
		}
	}
}
