package fsx

import (
	"cmp"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	lifecycleCreating  = "CREATING"
	lifecycleAvailable = "AVAILABLE"
	lifecycleFailed    = "FAILED"
	lifecycleDeleting  = "DELETING"

	pageSize = 100
)

var lifecycles = []string{
	lifecycleAvailable, lifecycleCreating, lifecycleFailed, lifecycleDeleting,
	"MISCONFIGURED", "UPDATING", "MISCONFIGURED_UNAVAILABLE",
}

// FileSystem is an FSx for Lustre file system.
type FileSystem struct {
	// Region is where the file system is. The server sets it.
	Region       string
	FileSystemID string
	// Lifecycle is CREATING, AVAILABLE, FAILED, DELETING, MISCONFIGURED,
	// MISCONFIGURED_UNAVAILABLE or UPDATING.
	Lifecycle string
	// FailureMessage says why the file system failed, described as its
	// FailureDetails.
	FailureMessage string
	// StorageCapacity is in GiB.
	StorageCapacity int32
	// StorageType is SSD or HDD.
	StorageType string
	// FileSystemTypeVersion is the Lustre version: 2.10, 2.12 or 2.15.
	FileSystemTypeVersion string
	SubnetIDs             []string
	// SecurityGroupIDs are the groups the file system was created with,
	// which describes leave out, as in FSx.
	SecurityGroupIDs []string
	// KMSKeyID is the key a persistent file system was created with, if any.
	KMSKeyID     string
	DNSName      string
	ResourceARN  string
	OwnerID      string
	CreationTime time.Time
	Lustre       LustreConfiguration
	// Tags is nil when the file system has none.
	Tags map[string]string
}

// LustreConfiguration is a file system's Lustre settings.
type LustreConfiguration struct {
	// DeploymentType is SCRATCH_1, SCRATCH_2, PERSISTENT_1 or PERSISTENT_2.
	DeploymentType string
	// PerUnitStorageThroughput is in MB/s/TiB, and 0 for a scratch file system.
	PerUnitStorageThroughput int32
	// DataCompressionType is NONE or LZ4.
	DataCompressionType string
	// DriveCacheType is NONE or READ for HDD storage, and empty for SSD.
	DriveCacheType             string
	MountName                  string
	WeeklyMaintenanceStartTime string
	// ImportPath, ExportPath, ImportedFileChunkSize and AutoImportPolicy
	// link an S3 data repository; ImportPath is empty without one.
	ImportPath            string
	ExportPath            string
	ImportedFileChunkSize int32
	AutoImportPolicy      string
}

func (fs *FileSystem) clone() FileSystem {
	c := *fs
	c.SubnetIDs = slices.Clone(fs.SubnetIDs)
	c.SecurityGroupIDs = slices.Clone(fs.SecurityGroupIDs)
	c.Tags = maps.Clone(fs.Tags)
	return c
}

type fileSystem struct {
	FileSystem
	// wait is how many more describes see the file system in transition.
	wait int
	// failMessage, when set, makes a creating file system settle in FAILED.
	failMessage string
	// token and fingerprint are the create's client request token and what a repeat must match.
	token       string
	fingerprint string
	deleteToken string
}

func (fs *fileSystem) transitional() bool {
	return fs.Lifecycle == lifecycleCreating || fs.Lifecycle == lifecycleDeleting
}

// advance counts a describe of fs, settling it once enough have seen it in
// transition. The caller holds s.mu.
func (s *Server) advance(rs *regionState, fs *fileSystem) {
	if !fs.transitional() || s.settleAfter < 0 {
		return
	}
	if fs.wait > 0 {
		fs.wait--
		return
	}
	rs.settle(fs)
}

// settle completes fs's creation or deletion. The caller holds s.mu.
func (rs *regionState) settle(fs *fileSystem) {
	switch fs.Lifecycle {
	case lifecycleCreating:
		fs.Lifecycle = lifecycleAvailable
		if fs.failMessage != "" {
			fs.Lifecycle, fs.FailureMessage = lifecycleFailed, fs.failMessage
		}
	case lifecycleDeleting:
		rs.remove(fs)
	}
	fs.wait = 0
}

// remove forgets fs and the client request tokens that name it. The caller holds s.mu.
func (rs *regionState) remove(fs *fileSystem) {
	delete(rs.fileSystems, fs.FileSystemID)
	if rs.createTokens[fs.token] == fs.FileSystemID {
		delete(rs.createTokens, fs.token)
	}
	if rs.deleteTokens[fs.deleteToken] == fs.FileSystemID {
		delete(rs.deleteTokens, fs.deleteToken)
	}
}

type fileSystemJSON struct {
	CreationTime          float64      `json:"CreationTime"`
	DNSName               string       `json:"DNSName"`
	FailureDetails        *failureJSON `json:"FailureDetails,omitempty"`
	FileSystemID          string       `json:"FileSystemId"`
	FileSystemType        string       `json:"FileSystemType"`
	FileSystemTypeVersion string       `json:"FileSystemTypeVersion"`
	KMSKeyID              string       `json:"KmsKeyId,omitempty"`
	Lifecycle             string       `json:"Lifecycle"`
	LustreConfiguration   lustreJSON   `json:"LustreConfiguration"`
	OwnerID               string       `json:"OwnerId"`
	ResourceARN           string       `json:"ResourceARN"`
	StorageCapacity       int32        `json:"StorageCapacity"`
	StorageType           string       `json:"StorageType"`
	SubnetIDs             []string     `json:"SubnetIds"`
	Tags                  []tagJSON    `json:"Tags"`
}

type failureJSON struct {
	Message string `json:"Message"`
}

type lustreJSON struct {
	DataCompressionType         string              `json:"DataCompressionType"`
	DataRepositoryConfiguration *dataRepositoryJSON `json:"DataRepositoryConfiguration,omitempty"`
	DeploymentType              string              `json:"DeploymentType"`
	DriveCacheType              string              `json:"DriveCacheType,omitempty"`
	MountName                   string              `json:"MountName"`
	PerUnitStorageThroughput    int32               `json:"PerUnitStorageThroughput,omitzero"`
	WeeklyMaintenanceStartTime  string              `json:"WeeklyMaintenanceStartTime"`
}

type dataRepositoryJSON struct {
	AutoImportPolicy      string `json:"AutoImportPolicy"`
	ExportPath            string `json:"ExportPath"`
	ImportPath            string `json:"ImportPath"`
	ImportedFileChunkSize int32  `json:"ImportedFileChunkSize"`
	Lifecycle             string `json:"Lifecycle"`
}

func render(fs *FileSystem) fileSystemJSON {
	l := fs.Lustre
	out := fileSystemJSON{
		CreationTime:          float64(fs.CreationTime.UnixMilli()) / 1000,
		DNSName:               fs.DNSName,
		FileSystemID:          fs.FileSystemID,
		FileSystemType:        "LUSTRE",
		FileSystemTypeVersion: fs.FileSystemTypeVersion,
		KMSKeyID:              fs.KMSKeyID,
		Lifecycle:             fs.Lifecycle,
		LustreConfiguration: lustreJSON{
			DataCompressionType:        l.DataCompressionType,
			DeploymentType:             l.DeploymentType,
			DriveCacheType:             l.DriveCacheType,
			MountName:                  l.MountName,
			PerUnitStorageThroughput:   l.PerUnitStorageThroughput,
			WeeklyMaintenanceStartTime: l.WeeklyMaintenanceStartTime,
		},
		OwnerID:         fs.OwnerID,
		ResourceARN:     fs.ResourceARN,
		StorageCapacity: fs.StorageCapacity,
		StorageType:     fs.StorageType,
		SubnetIDs:       slices.Clone(fs.SubnetIDs),
		Tags:            tagList(fs.Tags),
	}
	if fs.FailureMessage != "" {
		out.FailureDetails = &failureJSON{Message: fs.FailureMessage}
	}
	if l.ImportPath != "" {
		lifecycle := fs.Lifecycle
		if lifecycle == "MISCONFIGURED_UNAVAILABLE" {
			lifecycle = "MISCONFIGURED"
		}
		out.LustreConfiguration.DataRepositoryConfiguration = &dataRepositoryJSON{
			AutoImportPolicy: l.AutoImportPolicy, ExportPath: l.ExportPath, ImportPath: l.ImportPath,
			ImportedFileChunkSize: l.ImportedFileChunkSize, Lifecycle: lifecycle,
		}
	}
	return out
}

type createOutput struct {
	FileSystem fileSystemJSON `json:"FileSystem"`
}

// createTarget names the file system a create makes: a fresh ID, or the one
// an earlier create with its client request token made.
func (s *Server) createTarget(c *call, in *createInput) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rs, ok := s.regions[c.region]; ok && in.ClientRequestToken != nil {
		if id, ok := rs.createTokens[*in.ClientRequestToken]; ok {
			return c.region + "/" + id
		}
	}
	c.id = s.newID()
	return c.region + "/" + c.id
}

func (s *Server) createFileSystem(c *call, in *createInput) (any, *apiError) {
	if err := in.constraints(); err != nil {
		return nil, err
	}
	fs, err := in.build(time.Now())
	if err != nil {
		return nil, err
	}
	token, fingerprint := deref(in.ClientRequestToken), in.fingerprint()
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.region(c.region)
	if id, ok := rs.createTokens[token]; ok {
		held := rs.fileSystems[id]
		if held.fingerprint != fingerprint {
			return nil, incompatibleParameter("ClientRequestToken",
				"The client request token %s was already used to create file system %s with different parameters.", token, id)
		}
		return createOutput{FileSystem: render(&held.FileSystem)}, nil
	}
	if c.id == "" || s.held(c.id) {
		c.id = s.newID()
	}
	fs.FileSystemID = c.id
	s.complete(c.region, &fs)
	stored := &fileSystem{FileSystem: fs, wait: max(s.settleAfter, 0), failMessage: c.failMessage, token: token, fingerprint: fingerprint}
	rs.fileSystems[fs.FileSystemID] = stored
	if token != "" {
		rs.createTokens[token] = fs.FileSystemID
	}
	return createOutput{FileSystem: render(&stored.FileSystem)}, nil
}

// complete fills in what fs's ID and region determine and it leaves empty. The caller holds s.mu.
func (s *Server) complete(region string, fs *FileSystem) {
	fs.Region = region
	partition, suffix := "aws", "amazonaws.com"
	switch {
	case strings.HasPrefix(region, "cn-"):
		partition, suffix = "aws-cn", "amazonaws.com.cn"
	case strings.HasPrefix(region, "us-gov-"):
		partition = "aws-us-gov"
	}
	fs.OwnerID = cmp.Or(fs.OwnerID, account)
	fs.ResourceARN = cmp.Or(fs.ResourceARN, fmt.Sprintf("arn:%s:fsx:%s:%s:file-system/%s", partition, region, fs.OwnerID, fs.FileSystemID))
	fs.DNSName = cmp.Or(fs.DNSName, fmt.Sprintf("%s.fsx.%s.%s", fs.FileSystemID, region, suffix))
	if fs.Lustre.MountName == "" {
		fs.Lustre.MountName = "fsx"
		if fs.Lustre.DeploymentType != deploymentScratch1 {
			fs.Lustre.MountName = s.mountName()
		}
	}
}

// mountName returns eight letters and digits no other file system's mount name has. The caller holds s.mu.
func (s *Server) mountName() string {
	const names = 36 * 36 * 36 * 36 * 36 * 36 * 36 * 36
	s.mounts++
	// Multiplying by a number prime to 36 walks every name once, in an order that does not look sequential.
	name := strconv.FormatUint(s.mounts*2654435761%names, 36)
	return strings.Repeat("0", 8-len(name)) + name
}

type describeInput struct {
	FileSystemIDs []string `json:"FileSystemIds"`
	MaxResults    *int32   `json:"MaxResults"`
	NextToken     *string  `json:"NextToken"`
}

type describeOutput struct {
	FileSystems []fileSystemJSON `json:"FileSystems"`
	NextToken   string           `json:"NextToken,omitempty"`
}

func (s *Server) describeFileSystems(c *call, in *describeInput) (any, *apiError) {
	var v violations
	v.count(in.FileSystemIDs, "fileSystemIds", 0)
	for i, id := range in.FileSystemIDs {
		v.str(&id, fmt.Sprintf("fileSystemIds.%d.member", i+1), 11, 21, fileSystemIDPattern, fileSystemIDRE)
	}
	limit, after, err := page(&v, in.MaxResults, in.NextToken)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rs := s.regions[c.region]
	if rs == nil {
		rs = &regionState{}
	}
	for _, id := range in.FileSystemIDs {
		if _, ok := rs.fileSystems[id]; !ok {
			return nil, fileSystemNotFound(id)
		}
	}
	named := len(in.FileSystemIDs) > 0
	var ids []string
	for _, id := range slices.Sorted(maps.Keys(rs.fileSystems)) {
		if named && !slices.Contains(in.FileSystemIDs, id) {
			continue
		}
		s.advance(rs, rs.fileSystems[id])
		if _, ok := rs.fileSystems[id]; ok {
			ids = append(ids, id)
		}
	}
	for _, id := range in.FileSystemIDs {
		if _, ok := rs.fileSystems[id]; !ok {
			return nil, fileSystemNotFound(id)
		}
	}
	shown, next := paginate(ids, after, limit)
	out := describeOutput{FileSystems: make([]fileSystemJSON, 0, len(shown)), NextToken: next}
	for _, id := range shown {
		out.FileSystems = append(out.FileSystems, render(&rs.fileSystems[id].FileSystem))
	}
	return out, nil
}

// page checks MaxResults and NextToken, and returns the page size and what the token encodes.
func page(v *violations, maxResults *int32, nextToken *string) (int, string, *apiError) {
	v.between(maxResults, "maxResults", 1, math.MaxInt32)
	v.str(nextToken, "nextToken", 1, 255, markerPattern, markerRE)
	if err := v.err(); err != nil {
		return 0, "", err
	}
	limit := pageSize
	if maxResults != nil {
		limit = min(limit, int(*maxResults))
	}
	if nextToken == nil {
		return limit, "", nil
	}
	after, err := base64.StdEncoding.DecodeString(*nextToken)
	if err != nil || len(after) == 0 {
		return 0, "", invalidNextToken(*nextToken)
	}
	return limit, string(after), nil
}

// paginate returns at most limit of the sorted keys after after, and the
// token for the page that follows, if any. File system IDs are at most 21
// characters, so the token stays well within NextToken's 255.
func paginate(keys []string, after string, limit int) ([]string, string) {
	start := 0
	if after != "" {
		start, _ = slices.BinarySearch(keys, after)
		if start < len(keys) && keys[start] == after {
			start++
		}
	}
	end := min(start+limit, len(keys))
	if end == len(keys) {
		return keys[start:end], ""
	}
	return keys[start:end], base64.StdEncoding.EncodeToString([]byte(keys[end-1]))
}

type deleteInput struct {
	ClientRequestToken  *string            `json:"ClientRequestToken"`
	FileSystemID        *string            `json:"FileSystemId"`
	LustreConfiguration *deleteLustreInput `json:"LustreConfiguration"`
}

type deleteLustreInput struct {
	FinalBackupTags []tagJSON `json:"FinalBackupTags"`
	SkipFinalBackup *bool     `json:"SkipFinalBackup"`
}

type deleteOutput struct {
	FileSystemID string `json:"FileSystemId"`
	Lifecycle    string `json:"Lifecycle"`
}

func (s *Server) deleteFileSystem(c *call, in *deleteInput) (any, *apiError) {
	var v violations
	v.str(in.ClientRequestToken, "clientRequestToken", 1, 63, idempotencyPattern, idempotencyRE)
	if in.FileSystemID == nil {
		v.null("fileSystemId")
	}
	v.str(in.FileSystemID, "fileSystemId", 11, 21, fileSystemIDPattern, fileSystemIDRE)
	if err := v.err(); err != nil {
		return nil, err
	}
	if l := in.LustreConfiguration; l != nil && (l.SkipFinalBackup != nil && !*l.SkipFinalBackup || l.FinalBackupTags != nil) {
		return nil, badRequest("squall: final backups are not supported; leave SkipFinalBackup out or set it to true")
	}
	id, token := *in.FileSystemID, deref(in.ClientRequestToken)
	s.mu.Lock()
	defer s.mu.Unlock()
	rs, ok := s.regions[c.region]
	if !ok || rs.fileSystems[id] == nil {
		return nil, fileSystemNotFound(id)
	}
	fs := rs.fileSystems[id]
	if earlier, ok := rs.deleteTokens[token]; ok {
		if earlier != id {
			return nil, incompatibleParameter("ClientRequestToken", "The client request token %s was already used to delete file system %s.", token, earlier)
		}
		return deleteOutput{FileSystemID: id, Lifecycle: fs.Lifecycle}, nil
	}
	if fs.Lifecycle == lifecycleDeleting {
		return nil, badRequest("File system %s is already being deleted.", id)
	}
	fs.Lifecycle, fs.wait, fs.deleteToken = lifecycleDeleting, max(s.settleAfter, 0), token
	if token != "" {
		rs.deleteTokens[token] = id
	}
	return deleteOutput{FileSystemID: id, Lifecycle: lifecycleDeleting}, nil
}

// FileSystems returns every file system the server holds, ordered by region
// and ID.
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
	rs, ok := s.regions[region]
	if !ok || rs.fileSystems[id] == nil {
		return FileSystem{}, false
	}
	return rs.fileSystems[id].clone(), true
}

// PutFileSystem stores fs in region as if it had been created, replacing a
// file system with the same ID, and returns it as stored. Its ID, if set,
// must have FSx's form, such as fs-0123456789abcdef0. It fills in what fs
// leaves empty: a fresh ID, lifecycle AVAILABLE, 1200 GiB of SSD storage, a
// SCRATCH_1 deployment, FSx's other defaults, and the DNS name, ARN, owner
// and mount name its ID gives it. A replaced file system keeps the
// ClientRequestToken that created it, so a repeated create still gets it,
// and the token of the delete under way only if it is put back as DELETING.
// Its rules are not checked, so a test can set up any state, such as a file
// system that failed or is DELETING, which describes then move along as they
// would a created one.
func (s *Server) PutFileSystem(region string, fs FileSystem) (FileSystem, error) {
	switch {
	case region == "":
		return FileSystem{}, errors.New("fsx: a file system needs a region")
	case fs.FileSystemID != "" && (len(fs.FileSystemID) > 21 || !fileSystemIDRE.MatchString(fs.FileSystemID)):
		return FileSystem{}, fmt.Errorf("fsx: file system ID %q does not match %s, so no call could name it", fs.FileSystemID, fileSystemIDPattern)
	case fs.Lifecycle != "" && !slices.Contains(lifecycles, fs.Lifecycle):
		return FileSystem{}, fmt.Errorf("fsx: unknown lifecycle %q", fs.Lifecycle)
	case fs.Lustre.DeploymentType != "" && !slices.Contains(deploymentTypes, fs.Lustre.DeploymentType):
		return FileSystem{}, fmt.Errorf("fsx: unknown deployment type %q", fs.Lustre.DeploymentType)
	}
	fs = fs.clone()
	fs.Lifecycle = cmp.Or(fs.Lifecycle, lifecycleAvailable)
	fs.StorageCapacity = cmp.Or(fs.StorageCapacity, 1200)
	fs.StorageType = cmp.Or(fs.StorageType, storageSSD)
	fs.Lustre.DeploymentType = cmp.Or(fs.Lustre.DeploymentType, deploymentScratch1)
	fs.Lustre.DataCompressionType = cmp.Or(fs.Lustre.DataCompressionType, "NONE")
	fs.Lustre.WeeklyMaintenanceStartTime = cmp.Or(fs.Lustre.WeeklyMaintenanceStartTime, defaultMaintenance)
	fs.FileSystemTypeVersion = cmp.Or(fs.FileSystemTypeVersion, defaultVersion(fs.Lustre.DeploymentType))
	if fs.CreationTime.IsZero() {
		fs.CreationTime = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if fs.FileSystemID == "" {
		fs.FileSystemID = s.newID()
	}
	s.complete(region, &fs)
	rs := s.region(region)
	stored := &fileSystem{FileSystem: fs, wait: max(s.settleAfter, 0)}
	if old, ok := rs.fileSystems[fs.FileSystemID]; ok {
		stored.token, stored.fingerprint = old.token, old.fingerprint
		switch {
		case fs.Lifecycle == lifecycleDeleting:
			stored.deleteToken = old.deleteToken
		case rs.deleteTokens[old.deleteToken] == fs.FileSystemID:
			delete(rs.deleteTokens, old.deleteToken)
		}
	}
	rs.fileSystems[fs.FileSystemID] = stored
	return stored.clone(), nil
}

// Settle completes every creation and deletion in progress, as enough
// describes would: CREATING file systems become AVAILABLE, or FAILED if a
// fault failed their creation, and DELETING ones are gone.
func (s *Server) Settle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rs := range s.regions {
		for _, fs := range rs.fileSystems {
			if fs.transitional() {
				rs.settle(fs)
			}
		}
	}
}
