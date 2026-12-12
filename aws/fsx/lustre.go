package fsx

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	deploymentScratch1    = "SCRATCH_1"
	deploymentPersistent1 = "PERSISTENT_1"
	deploymentPersistent2 = "PERSISTENT_2"

	storageSSD = "SSD"
	storageHDD = "HDD"

	defaultMaintenance = "1:00:00"
	defaultChunkSize   = 1024
)

var (
	fileSystemTypes    = []string{"WINDOWS", "LUSTRE", "ONTAP", "OPENZFS"}
	storageTypes       = []string{storageSSD, storageHDD, "INTELLIGENT_TIERING"}
	deploymentTypes    = []string{deploymentScratch1, "SCRATCH_2", deploymentPersistent1, deploymentPersistent2}
	compressionTypes   = []string{"NONE", "LZ4"}
	driveCacheTypes    = []string{"NONE", "READ"}
	autoImportPolicies = []string{"NONE", "NEW", "NEW_CHANGED", "NEW_CHANGED_DELETED"}
	lustreVersions     = []string{"2.10", "2.12", "2.15"}

	throughputs = map[string][]int32{
		deploymentPersistent1 + "/" + storageSSD: {50, 100, 200},
		deploymentPersistent1 + "/" + storageHDD: {12, 40},
		deploymentPersistent2 + "/" + storageSSD: {125, 250, 500, 1000},
	}

	subnetPattern        = `^(subnet-[0-9a-f]{8,})$`
	securityGroupPattern = `^(sg-[0-9a-f]{8,})$`
	fileSystemIDPattern  = `^(fs-[0-9a-f]{8,})$`
	versionPattern       = `^[0-9](.[0-9]*)*$`
	kmsKeyPattern        = `^.{1,2048}$`
	archivePathPattern   = `^[^\x00\x{85}\x{2028}\x{2029}\r\n]{3,4357}$`
	weeklyTimePattern    = `^[1-7]:([01]\d|2[0-3]):?([0-5]\d)$`
	tagPattern           = `^([\p{L}\p{Z}\p{N}_.:/=+\-@]*)$`
	markerPattern        = `^(?:[A-Za-z0-9+\/]{4})*(?:[A-Za-z0-9+\/]{2}==|[A-Za-z0-9+\/]{3}=)?$`
	// The A-z range is the API reference's, which also lets through [, \, ], ^ and the backquote.
	idempotencyPattern = `[A-za-z0-9_.-]{0,63}$`
	arnPattern         = `^arn:(?=[^:]+:fsx:[^:]+:\d{12}:)((|(?=[a-z0-9-.]{1,63})(?!\d{1,3}(\.\d{1,3}){3})(?![^:]*-{2})(?![^:]*-\.)(?![^:]*\.-)[a-z0-9].*(?<!-)):){4}(?!/).{0,1024}$`

	subnetRE        = regexp.MustCompile(subnetPattern)
	securityGroupRE = regexp.MustCompile(securityGroupPattern)
	fileSystemIDRE  = regexp.MustCompile(fileSystemIDPattern)
	versionRE       = regexp.MustCompile(versionPattern)
	weeklyTimeRE    = regexp.MustCompile(weeklyTimePattern)
	tagRE           = regexp.MustCompile(tagPattern)
	markerRE        = regexp.MustCompile(markerPattern)
	idempotencyRE   = regexp.MustCompile(`^` + idempotencyPattern)
	// Go's expressions repeat at most 1000 times, so these leave the lengths to the length checks.
	kmsKeyRE      = regexp.MustCompile(`^.*$`)
	archivePathRE = regexp.MustCompile(`^[^\x00\x{85}\x{2028}\x{2029}\r\n]*$`)
)

type tagJSON struct {
	Key   *string `json:"Key"`
	Value *string `json:"Value"`
}

type createInput struct {
	ClientRequestToken    *string      `json:"ClientRequestToken"`
	FileSystemType        *string      `json:"FileSystemType"`
	FileSystemTypeVersion *string      `json:"FileSystemTypeVersion"`
	KmsKeyID              *string      `json:"KmsKeyId"`
	LustreConfiguration   *lustreInput `json:"LustreConfiguration"`
	SecurityGroupIDs      []string     `json:"SecurityGroupIds"`
	StorageCapacity       *int32       `json:"StorageCapacity"`
	StorageType           *string      `json:"StorageType"`
	SubnetIDs             []string     `json:"SubnetIds"`
	Tags                  []tagJSON    `json:"Tags"`
}

type lustreInput struct {
	AutoImportPolicy           *string `json:"AutoImportPolicy"`
	DataCompressionType        *string `json:"DataCompressionType"`
	DeploymentType             *string `json:"DeploymentType"`
	DriveCacheType             *string `json:"DriveCacheType"`
	ExportPath                 *string `json:"ExportPath"`
	ImportPath                 *string `json:"ImportPath"`
	ImportedFileChunkSize      *int32  `json:"ImportedFileChunkSize"`
	PerUnitStorageThroughput   *int32  `json:"PerUnitStorageThroughput"`
	WeeklyMaintenanceStartTime *string `json:"WeeklyMaintenanceStartTime"`
}

// constraints checks the request's members against the API reference.
func (in *createInput) constraints() *apiError {
	var v violations
	v.str(in.ClientRequestToken, "clientRequestToken", 1, 63, idempotencyPattern, idempotencyRE)
	if in.FileSystemType == nil {
		v.null("fileSystemType")
	}
	v.enum(in.FileSystemType, "fileSystemType", fileSystemTypes)
	if in.SubnetIDs == nil {
		v.null("subnetIds")
	}
	v.count(in.SubnetIDs, "subnetIds", 0)
	for i, id := range in.SubnetIDs {
		v.str(&id, fmt.Sprintf("subnetIds.%d.member", i+1), 15, 24, subnetPattern, subnetRE)
	}
	v.count(in.SecurityGroupIDs, "securityGroupIds", 0)
	for i, id := range in.SecurityGroupIDs {
		v.str(&id, fmt.Sprintf("securityGroupIds.%d.member", i+1), 11, 20, securityGroupPattern, securityGroupRE)
	}
	v.between(in.StorageCapacity, "storageCapacity", 0, math.MaxInt32)
	v.enum(in.StorageType, "storageType", storageTypes)
	v.str(in.FileSystemTypeVersion, "fileSystemTypeVersion", 1, 20, versionPattern, versionRE)
	v.str(in.KmsKeyID, "kmsKeyId", 1, 2048, kmsKeyPattern, kmsKeyRE)
	v.tags(in.Tags, "tags")
	if l := in.LustreConfiguration; l != nil {
		const p = "lustreConfiguration."
		v.enum(l.DeploymentType, p+"deploymentType", deploymentTypes)
		v.between(l.PerUnitStorageThroughput, p+"perUnitStorageThroughput", 12, 1000)
		v.enum(l.DataCompressionType, p+"dataCompressionType", compressionTypes)
		v.enum(l.DriveCacheType, p+"driveCacheType", driveCacheTypes)
		v.str(l.ImportPath, p+"importPath", 3, 4357, archivePathPattern, archivePathRE)
		v.str(l.ExportPath, p+"exportPath", 3, 4357, archivePathPattern, archivePathRE)
		v.between(l.ImportedFileChunkSize, p+"importedFileChunkSize", 1, 512000)
		v.enum(l.AutoImportPolicy, p+"autoImportPolicy", autoImportPolicies)
		v.str(l.WeeklyMaintenanceStartTime, p+"weeklyMaintenanceStartTime", 7, 7, weeklyTimePattern, weeklyTimeRE)
	}
	return v.err()
}

// build applies FSx's rules for Lustre file systems and returns the file
// system the request makes, without what its ID determines.
func (in *createInput) build(now time.Time) (FileSystem, *apiError) {
	if *in.FileSystemType != "LUSTRE" {
		return FileSystem{}, badRequest("squall: only LUSTRE file systems are supported, not %s", *in.FileSystemType)
	}
	if len(in.SubnetIDs) != 1 {
		return FileSystem{}, badRequest("A Lustre file system takes exactly one subnet ID; the request has %d.", len(in.SubnetIDs))
	}
	l := cmp.Or(in.LustreConfiguration, &lustreInput{})
	deployment := cmp.Or(deref(l.DeploymentType), deploymentScratch1)
	storage := cmp.Or(deref(in.StorageType), storageSSD)
	persistent := strings.HasPrefix(deployment, "PERSISTENT")
	switch {
	case storage != storageSSD && storage != storageHDD:
		return FileSystem{}, badRequest("squall: the %s storage type is not supported", storage)
	case storage == storageHDD && deployment != deploymentPersistent1:
		return FileSystem{}, badRequest("HDD storage is supported only for the PERSISTENT_1 deployment type.")
	case storage == storageHDD && l.DriveCacheType == nil:
		return FileSystem{}, badRequest("DriveCacheType is required for HDD storage.")
	case storage == storageSSD && l.DriveCacheType != nil:
		return FileSystem{}, badRequest("DriveCacheType is supported only for HDD storage.")
	case !persistent && l.PerUnitStorageThroughput != nil:
		return FileSystem{}, badRequest("PerUnitStorageThroughput is not supported for the %s deployment type.", deployment)
	case persistent && l.PerUnitStorageThroughput == nil:
		return FileSystem{}, badRequest("PerUnitStorageThroughput is required for the %s deployment type.", deployment)
	case !persistent && in.KmsKeyID != nil:
		return FileSystem{}, badRequest("KmsKeyId is supported only for the PERSISTENT_1 and PERSISTENT_2 deployment types.")
	case in.StorageCapacity == nil:
		return FileSystem{}, badRequest("StorageCapacity is required for a Lustre file system.")
	}
	var throughput int32
	if persistent {
		throughput = *l.PerUnitStorageThroughput
		if allowed := throughputs[deployment+"/"+storage]; !slices.Contains(allowed, throughput) {
			return FileSystem{}, clientError("InvalidPerUnitStorageThroughput",
				"PerUnitStorageThroughput %d is not valid for %s %s storage; valid values are %s.", throughput, deployment, storage, joinInts(allowed))
		}
	}
	if ok, want := capacityValid(deployment, storage, throughput, *in.StorageCapacity); !ok {
		return FileSystem{}, badRequest("Storage capacity %d GiB is not valid for a %s %s file system; it must be %s.", *in.StorageCapacity, deployment, storage, want)
	}
	version := deref(in.FileSystemTypeVersion)
	switch {
	case version == "":
		version = defaultVersion(deployment)
	case !slices.Contains(lustreVersions, version):
		return FileSystem{}, badRequest("Lustre version %s is not supported; valid versions are 2.10, 2.12 and 2.15.", version)
	case version == "2.10" && deployment == deploymentPersistent2:
		return FileSystem{}, badRequest("Lustre version 2.10 is not supported for the PERSISTENT_2 deployment type.")
	}
	tags, err := tagMap(in.Tags)
	if err != nil {
		return FileSystem{}, err
	}
	fs := FileSystem{
		Lifecycle:             lifecycleCreating,
		StorageCapacity:       *in.StorageCapacity,
		StorageType:           storage,
		FileSystemTypeVersion: version,
		SubnetIDs:             slices.Clone(in.SubnetIDs),
		SecurityGroupIDs:      slices.Clone(in.SecurityGroupIDs),
		KMSKeyID:              deref(in.KmsKeyID),
		CreationTime:          now,
		Lustre: LustreConfiguration{
			DeploymentType:             deployment,
			PerUnitStorageThroughput:   throughput,
			DataCompressionType:        cmp.Or(deref(l.DataCompressionType), "NONE"),
			DriveCacheType:             deref(l.DriveCacheType),
			WeeklyMaintenanceStartTime: cmp.Or(deref(l.WeeklyMaintenanceStartTime), defaultMaintenance),
		},
		Tags: tags,
	}
	if err := l.dataRepository(&fs.Lustre, deployment, now); err != nil {
		return FileSystem{}, err
	}
	return fs, nil
}

// dataRepository checks and records the S3 data repository the request links, if any.
func (l *lustreInput) dataRepository(out *LustreConfiguration, deployment string, now time.Time) *apiError {
	if l.ImportPath == nil && l.ExportPath == nil && l.ImportedFileChunkSize == nil && l.AutoImportPolicy == nil {
		return nil
	}
	if deployment == deploymentPersistent2 {
		return badRequest("ImportPath, ExportPath, ImportedFileChunkSize and AutoImportPolicy are not supported for the PERSISTENT_2 deployment type; " +
			"link a data repository with a data repository association instead.")
	}
	if l.ImportPath == nil {
		return badRequest("ExportPath, ImportedFileChunkSize and AutoImportPolicy require an ImportPath.")
	}
	bucket, ok := s3Bucket(*l.ImportPath)
	if !ok {
		return clientError("InvalidImportPath", "The import path %s is not an Amazon S3 path, such as s3://bucket/prefix.", *l.ImportPath)
	}
	out.ImportPath = *l.ImportPath
	out.ExportPath = "s3://" + bucket + "/FSxLustre" + now.UTC().Format("20060102T150405Z")
	if l.ExportPath != nil {
		if b, ok := s3Bucket(*l.ExportPath); !ok || b != bucket {
			return clientError("InvalidExportPath", "The export path %s must be in the import path's Amazon S3 bucket, %s.", *l.ExportPath, bucket)
		}
		out.ExportPath = *l.ExportPath
	}
	out.ImportedFileChunkSize = defaultChunkSize
	if l.ImportedFileChunkSize != nil {
		out.ImportedFileChunkSize = *l.ImportedFileChunkSize
	}
	out.AutoImportPolicy = cmp.Or(deref(l.AutoImportPolicy), "NONE")
	return nil
}

func s3Bucket(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "s3://")
	bucket, _, _ := strings.Cut(rest, "/")
	return bucket, ok && bucket != ""
}

// capacityValid reports whether gib is a storage capacity the deployment
// and storage type take, and if not, what they take.
func capacityValid(deployment, storage string, throughput, gib int32) (bool, string) {
	switch {
	case storage == storageHDD && throughput == 12:
		return gib > 0 && gib%6000 == 0, "a multiple of 6000 GiB"
	case storage == storageHDD:
		return gib > 0 && gib%1800 == 0, "a multiple of 1800 GiB"
	case deployment == deploymentScratch1:
		return gib == 1200 || gib == 2400 || gib > 0 && gib%3600 == 0, "1200 GiB, 2400 GiB or a multiple of 3600 GiB"
	}
	return gib == 1200 || gib > 0 && gib%2400 == 0, "1200 GiB, 2400 GiB or a multiple of 2400 GiB"
}

func defaultVersion(deployment string) string {
	if deployment == deploymentPersistent2 {
		return "2.12"
	}
	return "2.10"
}

func joinInts(values []int32) string {
	s := make([]string, len(values))
	for i, n := range values {
		s[i] = strconv.Itoa(int(n))
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

// fingerprint is what a repeat of the request with the same client request
// token must match: every member but the token, with tags and security
// groups in any order.
func (in *createInput) fingerprint() string {
	c := *in
	c.ClientRequestToken = nil
	c.SecurityGroupIDs = slices.Sorted(slices.Values(in.SecurityGroupIDs))
	c.Tags = slices.SortedFunc(slices.Values(in.Tags), func(a, b tagJSON) int { return strings.Compare(deref(a.Key), deref(b.Key)) })
	b, _ := json.Marshal(c)
	return string(b)
}
