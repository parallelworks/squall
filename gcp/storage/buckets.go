package storage

import (
	"cmp"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxLabels      = 64
	maxLabelLength = 63

	maxRetentionPeriod = 3_155_760_000
	minSoftDelete      = 7 * 24 * 60 * 60
	maxSoftDelete      = 90 * 24 * 60 * 60
)

// Bucket is a bucket, in the API's JSON shape.
type Bucket struct {
	Kind                  string                 `json:"kind"`
	ID                    string                 `json:"id"`
	SelfLink              string                 `json:"selfLink"`
	ProjectNumber         uint64                 `json:"projectNumber,string"`
	Name                  string                 `json:"name"`
	TimeCreated           string                 `json:"timeCreated"`
	Updated               string                 `json:"updated"`
	Metageneration        int64                  `json:"metageneration,string"`
	Location              string                 `json:"location"`
	LocationType          string                 `json:"locationType"`
	StorageClass          string                 `json:"storageClass"`
	Etag                  string                 `json:"etag"`
	Labels                map[string]string      `json:"labels,omitzero"`
	Versioning            *Versioning            `json:"versioning,omitzero"`
	CORS                  json.RawMessage        `json:"cors,omitzero"`
	CustomPlacementConfig *CustomPlacementConfig `json:"customPlacementConfig,omitzero"`
	Encryption            *Encryption            `json:"encryption,omitzero"`
	RPO                   string                 `json:"rpo,omitzero"`
	Generation            int64                  `json:"generation,string"`
	RetentionPolicy       *RetentionPolicy       `json:"retentionPolicy,omitzero"`
	DefaultEventBasedHold bool                   `json:"defaultEventBasedHold,omitzero"`
	ObjectRetention       *BucketObjectRetention `json:"objectRetention,omitzero"`
	SoftDeletePolicy      *SoftDeletePolicy      `json:"softDeletePolicy,omitzero"`
	Billing               *Billing               `json:"billing,omitzero"`
	IamConfiguration      *IamConfiguration      `json:"iamConfiguration,omitzero"`
	SoftDeleteTime        string                 `json:"softDeleteTime,omitzero"`
	HardDeleteTime        string                 `json:"hardDeleteTime,omitzero"`

	// Project is the ID of the project the bucket is in; it is not in the JSON.
	Project string `json:"-"`
}

// Versioning is a bucket's versioning setting.
type Versioning struct {
	Enabled bool `json:"enabled"`
}

// CustomPlacementConfig names the regions of a configurable dual-region.
type CustomPlacementConfig struct {
	DataLocations []string `json:"dataLocations"`
}

// Encryption is a bucket's default encryption.
type Encryption struct {
	DefaultKmsKeyName string `json:"defaultKmsKeyName,omitzero"`
}

// RetentionPolicy is the minimum age an object in a bucket must reach before it can be deleted or replaced.
type RetentionPolicy struct {
	RetentionPeriod int64  `json:"retentionPeriod,string"`
	EffectiveTime   string `json:"effectiveTime"`
	IsLocked        bool   `json:"isLocked,omitzero"`
}

// SoftDeletePolicy is how long a bucket keeps what is deleted from it; zero keeps nothing.
type SoftDeletePolicy struct {
	RetentionDurationSeconds int64  `json:"retentionDurationSeconds,string"`
	EffectiveTime            string `json:"effectiveTime,omitzero"`
}

// BucketObjectRetention says whether objects in a bucket take their own retention, with Mode "Enabled".
type BucketObjectRetention struct {
	Mode string `json:"mode"`
}

// IamConfiguration is a bucket's uniform bucket-level access setting, reported under both of its names, and public access prevention.
type IamConfiguration struct {
	BucketPolicyOnly         UniformBucketLevelAccess `json:"bucketPolicyOnly"`
	UniformBucketLevelAccess UniformBucketLevelAccess `json:"uniformBucketLevelAccess"`
	PublicAccessPrevention   string                   `json:"publicAccessPrevention"`
}

// UniformBucketLevelAccess says whether only IAM governs access to a bucket, and until when that can be turned off.
type UniformBucketLevelAccess struct {
	Enabled    bool   `json:"enabled"`
	LockedTime string `json:"lockedTime,omitzero"`
}

// Billing is a bucket's billing setting.
type Billing struct {
	RequesterPays bool `json:"requesterPays"`
}

type bucket struct {
	Bucket
	// objects holds each name's generations, oldest first; the last is live unless it has TimeDeleted.
	objects map[string][]*Object
	// trash holds soft-deleted generations, in the order they were deleted.
	trash             []*Object
	softDeleteHistory []policyStep
	folders           map[string]*ManagedFolder
	// nextPurge is when the first of trash goes for good.
	nextPurge time.Time
	// hardDelete is when a soft-deleted bucket goes for good.
	hardDelete time.Time
	bindings   []Binding
	// policyGen counts the bucket's IAM policies, for their etags.
	policyGen uint64
}

func (b *bucket) clone() Bucket {
	c := b.Bucket
	c.Labels = maps.Clone(b.Labels)
	if b.Versioning != nil {
		c.Versioning = new(*b.Versioning)
	}
	if b.RetentionPolicy != nil {
		c.RetentionPolicy = new(*b.RetentionPolicy)
	}
	if b.ObjectRetention != nil {
		c.ObjectRetention = new(*b.ObjectRetention)
	}
	if b.SoftDeletePolicy != nil {
		c.SoftDeletePolicy = new(*b.SoftDeletePolicy)
	}
	if b.Billing != nil {
		c.Billing = new(*b.Billing)
	}
	c.CORS = slices.Clone(b.CORS)
	if b.CustomPlacementConfig != nil {
		c.CustomPlacementConfig = &CustomPlacementConfig{DataLocations: slices.Clone(b.CustomPlacementConfig.DataLocations)}
	}
	if b.Encryption != nil {
		c.Encryption = new(*b.Encryption)
	}
	if b.IamConfiguration != nil {
		c.IamConfiguration = new(*b.IamConfiguration)
	}
	return c
}

func (b *bucket) versioned() bool { return b.Versioning != nil && b.Versioning.Enabled }

// softDeleteDuration is how long b keeps what is deleted from it.
func (b *bucket) softDeleteDuration() time.Duration {
	if b.SoftDeletePolicy == nil {
		return 0
	}
	return time.Duration(b.SoftDeletePolicy.RetentionDurationSeconds) * time.Second
}

func (b *bucket) requesterPays() bool { return b.Billing != nil && b.Billing.RequesterPays }

// empty reports whether b holds no objects and no managed folders.
func (b *bucket) empty() bool { return len(b.objects) == 0 && len(b.folders) == 0 }

func (b *bucket) uniformAccess() bool {
	return b.IamConfiguration != nil && b.IamConfiguration.UniformBucketLevelAccess.Enabled
}

// touch records a change to b's metadata. The caller holds s.mu.
func (s *Server) touch(b *bucket) { touchAt(b, s.now()) }

// touchAt records a change to b's metadata made at t.
func touchAt(b *bucket, t time.Time) {
	b.Metageneration++
	b.Updated = t.UTC().Format(timeFormat)
	b.Etag = etag(b.Metageneration)
}

// sameObjectRetention reports whether a body's objectRetention, nil for none, matches have.
func sameObjectRetention(in, have *BucketObjectRetention) bool {
	return in == nil && have == nil || in != nil && have != nil && in.Mode == have.Mode
}

// etag encodes its numbers as tagged varints, so it changes whenever they do.
func etag(numbers ...int64) string {
	var buf []byte
	for i, n := range numbers {
		buf = append(buf, byte(i+1)<<3)
		buf = binary.AppendVarint(buf, n)
	}
	return base64.StdEncoding.EncodeToString(buf)
}

// projectNumber derives a 12-digit project number from a project ID.
func projectNumber(project string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(project))
	return 100_000_000_000 + h.Sum64()%900_000_000_000
}

// validBucketName reports whether name follows the bucket naming rules.
func validBucketName(name string) bool {
	if len(name) < 3 || len(name) > 222 || strings.HasPrefix(name, "goog") || strings.Contains(name, "google") || strings.Contains(name, "g00gle") {
		return false
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return false
	}
	for part := range strings.SplitSeq(name, ".") {
		if part == "" || len(part) > 63 {
			return false
		}
	}
	if len(name) > 63 && !strings.Contains(name, ".") {
		return false
	}
	for _, c := range []byte(name) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	return alnum(name[0]) && alnum(name[len(name)-1])
}

// validLabel reports whether s is a valid label key or, with key false, value.
func validLabel(s string, key bool) bool {
	if utf8.RuneCountInString(s) > maxLabelLength || key && s == "" {
		return false
	}
	for i, c := range s {
		letter := unicode.IsLetter(c) && !unicode.IsUpper(c)
		if !letter && (i == 0 && key || !unicode.IsDigit(c) && c != '_' && c != '-') {
			return false
		}
	}
	return true
}

func validateLabels(labels map[string]string) *apiError {
	if len(labels) > maxLabels {
		return invalid("Too many labels: %d, more than %d.", len(labels), maxLabels)
	}
	for k, v := range labels {
		if !validLabel(k, true) || !validLabel(v, false) {
			return invalid("Invalid argument: label '%s: %s' violates format constraints.", k, v)
		}
	}
	return nil
}

var storageClasses = []string{"STANDARD", "NEARLINE", "COLDLINE", "ARCHIVE", "MULTI_REGIONAL", "REGIONAL", "DURABLE_REDUCED_AVAILABILITY"}

func locationType(location string, custom *CustomPlacementConfig) string {
	switch {
	case custom != nil || slices.Contains([]string{"NAM4", "EUR4", "EUR5", "EUR7", "EUR8", "ASIA1"}, location):
		return "dual-region"
	case slices.Contains([]string{"US", "EU", "ASIA"}, location):
		return "multi-region"
	}
	return "region"
}

func notFoundBucket() *apiError {
	return &apiError{Status: http.StatusNotFound, Reason: "notFound", Message: "The specified bucket does not exist."}
}

func forbidden(permission string) *apiError {
	return &apiError{
		Status: http.StatusForbidden, Reason: "forbidden",
		Message: fmt.Sprintf("The caller does not have %s access to the Google Cloud Storage bucket. Permission '%s' denied on resource (or it may not exist).", permission, permission),
	}
}

// lookup returns the named bucket, or the error a call needing permission fails with. The caller holds s.mu.
func (s *Server) lookup(name, permission string) (*bucket, *apiError) {
	if b, ok := s.buckets[name]; ok {
		s.purgeTrash(b)
		return b, nil
	}
	if s.foreign[name] {
		return nil, forbidden(permission)
	}
	return nil, notFoundBucket()
}

// normalCORS returns cors as stored, nil for none, or an error unless it is an array of objects.
func normalCORS(cors json.RawMessage) (json.RawMessage, *apiError) {
	var rules []map[string]json.RawMessage
	if len(cors) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(cors, &rules); err != nil || slices.ContainsFunc(rules, func(r map[string]json.RawMessage) bool { return r == nil }) {
		return nil, invalid("Invalid argument: cors must be a list of CORS configurations.")
	}
	if len(rules) == 0 {
		return nil, nil
	}
	return slices.Clone(cors), nil
}

// int64Value is an int64 the API takes as a JSON string or number.
type int64Value int64

func (v *int64Value) UnmarshalJSON(data []byte) error {
	text := string(data)
	if text == "null" {
		return nil
	}
	if unquoted, err := strconv.Unquote(text); err == nil {
		text = unquoted
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return fmt.Errorf("invalid value for an int64 field: %s", data)
	}
	*v = int64Value(n)
	return nil
}

type retentionPolicyInput struct {
	RetentionPeriod *int64Value     `json:"retentionPeriod"`
	EffectiveTime   json.RawMessage `json:"effectiveTime"`
	IsLocked        json.RawMessage `json:"isLocked"`
}

type uniformAccessInput struct {
	Enabled    *bool           `json:"enabled"`
	LockedTime json.RawMessage `json:"lockedTime"`
}

type iamConfigurationInput struct {
	BucketPolicyOnly         *uniformAccessInput `json:"bucketPolicyOnly"`
	UniformBucketLevelAccess *uniformAccessInput `json:"uniformBucketLevelAccess"`
	PublicAccessPrevention   string              `json:"publicAccessPrevention"`
}

// uniformAccess returns whether in turns uniform bucket-level access on or off, nil if it does neither; uniformBucketLevelAccess wins over bucketPolicyOnly.
func (in *iamConfigurationInput) uniformAccess() (*bool, *apiError) {
	if in == nil {
		return nil, nil
	}
	if err := checkPublicAccessPrevention(in.PublicAccessPrevention); err != nil {
		return nil, err
	}
	var ubla, bpo *bool
	if in.UniformBucketLevelAccess != nil {
		ubla = in.UniformBucketLevelAccess.Enabled
	}
	if in.BucketPolicyOnly != nil {
		bpo = in.BucketPolicyOnly.Enabled
	}
	return cmp.Or(ubla, bpo), nil
}

// uniformAccessLock is how long after uniform bucket-level access is turned on it can still be turned off.
const uniformAccessLock = 90 * 24 * time.Hour

// iamConfiguration is the setting with uniform bucket-level access turned on or off at t, and public access prevention, inherited if empty.
func iamConfiguration(enabled bool, publicAccess string, t time.Time) *IamConfiguration {
	u := UniformBucketLevelAccess{Enabled: enabled}
	if enabled {
		u.LockedTime = t.Add(uniformAccessLock).UTC().Format(timeFormat)
	}
	return &IamConfiguration{BucketPolicyOnly: u, UniformBucketLevelAccess: u, PublicAccessPrevention: cmp.Or(publicAccess, "inherited")}
}

func publicAccessPrevention(in *iamConfigurationInput) string {
	if in == nil {
		return ""
	}
	return in.PublicAccessPrevention
}

// aclRequested reports whether r sets a predefined ACL.
func aclRequested(r *http.Request) bool {
	return r.URL.Query().Get("predefinedAcl") != "" || r.URL.Query().Get("predefinedDefaultObjectAcl") != ""
}

func checkPublicAccessPrevention(p string) *apiError {
	if p != "" && p != "inherited" && p != "enforced" {
		return invalid("Invalid argument: publicAccessPrevention '%s' is not valid.", p)
	}
	return nil
}

func uniformAccessBucketACL() *apiError {
	return &apiError{
		Status: http.StatusBadRequest, Reason: "badRequest",
		Message: "Cannot use ACLs on a bucket while uniform bucket-level access is enabled.",
	}
}

func uniformAccessObjectACL() *apiError {
	return invalid("Cannot insert legacy ACL for an object when uniform bucket-level access is enabled. Read more at https://cloud.google.com/storage/docs/uniform-bucket-level-access")
}

type softDeletePolicyInput struct {
	RetentionDurationSeconds *int64Value     `json:"retentionDurationSeconds"`
	EffectiveTime            json.RawMessage `json:"effectiveTime"`
}

// bucketOutputOnly holds the Bucket fields the server sets, which a read-modify-write sends back and which are ignored.
type bucketOutputOnly struct {
	Kind           json.RawMessage `json:"kind"`
	ID             json.RawMessage `json:"id"`
	SelfLink       json.RawMessage `json:"selfLink"`
	ProjectNumber  json.RawMessage `json:"projectNumber"`
	TimeCreated    json.RawMessage `json:"timeCreated"`
	Updated        json.RawMessage `json:"updated"`
	Metageneration json.RawMessage `json:"metageneration"`
	Etag           json.RawMessage `json:"etag"`
	LocationType   json.RawMessage `json:"locationType"`
	Generation     json.RawMessage `json:"generation"`
	SoftDeleteTime json.RawMessage `json:"softDeleteTime"`
	HardDeleteTime json.RawMessage `json:"hardDeleteTime"`
	Owner          json.RawMessage `json:"owner"`
	SatisfiesPZS   json.RawMessage `json:"satisfiesPZS"`
	SatisfiesPZI   json.RawMessage `json:"satisfiesPZI"`
}

// bucketInput is what buckets.insert and buckets.patch take.
type bucketInput struct {
	Name                  string                 `json:"name"`
	Location              string                 `json:"location"`
	StorageClass          string                 `json:"storageClass"`
	Labels                map[string]*string     `json:"labels"`
	Versioning            *Versioning            `json:"versioning"`
	CORS                  json.RawMessage        `json:"cors"`
	CustomPlacementConfig *CustomPlacementConfig `json:"customPlacementConfig"`
	Encryption            *Encryption            `json:"encryption"`
	RPO                   string                 `json:"rpo"`
	RetentionPolicy       *retentionPolicyInput  `json:"retentionPolicy"`
	DefaultEventBasedHold *bool                  `json:"defaultEventBasedHold"`
	SoftDeletePolicy      *softDeletePolicyInput `json:"softDeletePolicy"`
	Billing               *Billing               `json:"billing"`
	ObjectRetention       *BucketObjectRetention `json:"objectRetention"`
	IamConfiguration      *iamConfigurationInput `json:"iamConfiguration"`
	bucketOutputOnly
	// Lifecycle is accepted without rules, since the client sends it empty.
	Lifecycle *struct {
		Rule []json.RawMessage `json:"rule"`
	} `json:"lifecycle"`
}

// check rejects what the server does not model.
func (in *bucketInput) check() *apiError {
	if in.Lifecycle != nil && len(in.Lifecycle.Rule) > 0 {
		return invalid("squall: lifecycle rules are not supported")
	}
	return nil
}

func checkACLs(r *http.Request) *apiError {
	for _, p := range []string{"predefinedAcl", "predefinedDefaultObjectAcl"} {
		if v := r.URL.Query().Get(p); v != "" && v != "private" && v != "projectPrivate" {
			return invalid("squall: %s=%s is not supported", p, v)
		}
	}
	return nil
}

func (s *Server) insertBucket(r *http.Request) (any, *apiError) {
	project := r.URL.Query().Get("project")
	if project == "" {
		return nil, required("project")
	}
	if err := checkACLs(r); err != nil {
		return nil, err
	}
	objectRetention, err := boolParam(r, "enableObjectRetention")
	if err != nil {
		return nil, err
	}
	body, err := readBody(r, maxBody)
	if err != nil {
		return nil, err
	}
	var in bucketInput
	if err := unmarshalStrict(body, &in); err != nil {
		return nil, err
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	labels := map[string]string{}
	for k, v := range in.Labels {
		if v != nil {
			labels[k] = *v
		}
	}
	b := Bucket{
		Name: in.Name, Location: in.Location, StorageClass: in.StorageClass, Labels: labels, Versioning: in.Versioning,
		CORS: in.CORS, CustomPlacementConfig: in.CustomPlacementConfig, Encryption: in.Encryption, RPO: in.RPO, Project: project,
		Billing: in.Billing,
	}
	if in.DefaultEventBasedHold != nil {
		b.DefaultEventBasedHold = *in.DefaultEventBasedHold
	}
	uniform, err := in.IamConfiguration.uniformAccess()
	if err != nil {
		return nil, err
	}
	b.IamConfiguration = &IamConfiguration{UniformBucketLevelAccess: UniformBucketLevelAccess{Enabled: isSet(uniform)}, PublicAccessPrevention: publicAccessPrevention(in.IamConfiguration)}
	if isSet(uniform) && aclRequested(r) {
		return nil, uniformAccessBucketACL()
	}
	if objectRetention {
		b.ObjectRetention = &BucketObjectRetention{Mode: "Enabled"}
	}
	if in.ObjectRetention != nil && !sameObjectRetention(in.ObjectRetention, b.ObjectRetention) {
		return nil, invalid("squall: objectRetention is set by the enableObjectRetention parameter, which this body does not match")
	}
	if p := in.RetentionPolicy; p != nil {
		if p.RetentionPeriod == nil {
			return nil, badRetentionPeriod()
		}
		b.RetentionPolicy = &RetentionPolicy{RetentionPeriod: int64(*p.RetentionPeriod)}
	}
	if p := in.SoftDeletePolicy; p != nil {
		if p.RetentionDurationSeconds == nil {
			return nil, badSoftDelete()
		}
		b.SoftDeletePolicy = &SoftDeletePolicy{RetentionDurationSeconds: int64(*p.RetentionDurationSeconds)}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, err := s.store(b)
	if err != nil {
		return nil, err
	}
	return stored.clone(), nil
}

// store validates b, fills in what it leaves empty and stores it as a new bucket. The caller holds s.mu.
func (s *Server) store(b Bucket) (*bucket, *apiError) {
	if b.Name == "" {
		return nil, required("resource.name")
	}
	if !validBucketName(b.Name) {
		return nil, invalid("Invalid bucket name: '%s'", b.Name)
	}
	if err := validateLabels(b.Labels); err != nil {
		return nil, err
	}
	b.StorageClass = strings.ToUpper(cmp.Or(b.StorageClass, "STANDARD"))
	if !slices.Contains(storageClasses, b.StorageClass) {
		return nil, invalid("Invalid argument: storage class '%s' is not valid.", b.StorageClass)
	}
	cors, err := normalCORS(b.CORS)
	if err != nil {
		return nil, err
	}
	b.CORS = cors
	if c := b.CustomPlacementConfig; c != nil && len(c.DataLocations) != 2 {
		return nil, invalid("Invalid argument: a custom dual-region takes exactly two data locations.")
	}
	if p := b.RetentionPolicy; p != nil && !validRetentionPeriod(p.RetentionPeriod) {
		return nil, badRetentionPeriod()
	}
	if p := b.SoftDeletePolicy; p != nil && !validSoftDelete(p.RetentionDurationSeconds) {
		return nil, badSoftDelete()
	}
	if o := b.ObjectRetention; o != nil && o.Mode != "Enabled" {
		return nil, invalid("Invalid value for: %s is not a valid value", o.Mode)
	}
	if s.foreign[b.Name] {
		return nil, &apiError{
			Status: http.StatusConflict, Reason: "conflict",
			Message: "Sorry, that name is not available. Please try a different one.",
		}
	}
	if _, ok := s.buckets[b.Name]; ok {
		return nil, &apiError{
			Status: http.StatusConflict, Reason: "conflict",
			Message: "You already own this bucket. Please select another name.",
		}
	}
	t, now := s.timestamp()
	b.Kind, b.ID, b.SelfLink = "storage#bucket", b.Name, apiBase+"b/"+b.Name
	b.ProjectNumber = projectNumber(b.Project)
	b.TimeCreated, b.Updated, b.Metageneration, b.Etag = now, now, 1, etag(1)
	b.Generation = s.nextGeneration(t)
	b.SoftDeleteTime, b.HardDeleteTime = "", ""
	if b.RetentionPolicy != nil {
		b.RetentionPolicy.EffectiveTime = cmp.Or(b.RetentionPolicy.EffectiveTime, now)
	}
	if b.SoftDeletePolicy == nil {
		b.SoftDeletePolicy = &SoftDeletePolicy{RetentionDurationSeconds: minSoftDelete}
	}
	b.SoftDeletePolicy.EffectiveTime = ""
	if b.SoftDeletePolicy.RetentionDurationSeconds > 0 {
		b.SoftDeletePolicy.EffectiveTime = now
	}
	if c := b.IamConfiguration; c != nil {
		if err := checkPublicAccessPrevention(c.PublicAccessPrevention); err != nil {
			return nil, err
		}
		b.IamConfiguration = iamConfiguration(c.UniformBucketLevelAccess.Enabled || c.BucketPolicyOnly.Enabled, c.PublicAccessPrevention, t)
	} else {
		b.IamConfiguration = iamConfiguration(false, "", t)
	}
	b.Location = strings.ToUpper(cmp.Or(b.Location, "US"))
	b.LocationType = locationType(b.Location, b.CustomPlacementConfig)
	if len(b.Labels) == 0 {
		b.Labels = nil
	}
	stored := &bucket{Bucket: b, objects: map[string][]*Object{}, policyGen: 1}
	stored.Bucket = stored.clone()
	stored.bindings = defaultBindings(b.Project, stored.uniformAccess())
	recordSoftDelete(stored, t)
	s.buckets[b.Name] = stored
	return stored, nil
}

func (s *Server) getBucket(r *http.Request) (any, *apiError) {
	soft, gen, hasGen, err := softDeletedGeneration(r)
	if err != nil {
		return nil, err
	}
	if hasGen && !soft {
		return nil, required("softDeleted")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if soft {
		b := s.softDeletedBucket(r.PathValue("bucket"), gen)
		if b == nil {
			return nil, notFoundBucket()
		}
		return b.clone(), nil
	}
	b, err := s.lookup(r.PathValue("bucket"), "storage.buckets.get")
	if err != nil {
		return nil, err
	}
	if err := checkMatch(r, "ifMetagenerationMatch", "ifMetagenerationNotMatch", b.Metageneration); err != nil {
		return nil, err
	}
	return b.clone(), nil
}

func (s *Server) patchBucket(r *http.Request) (any, *apiError) {
	if err := checkACLs(r); err != nil {
		return nil, err
	}
	body, err := readBody(r, maxBody)
	if err != nil {
		return nil, err
	}
	var in bucketInput
	if err := unmarshalStrict(body, &in); err != nil {
		return nil, err
	}
	if err := in.check(); err != nil {
		return nil, err
	}
	cors, err := normalCORS(in.CORS)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, invalid("Invalid JSON payload received: %v", err)
	}
	cleared := func(field string) bool { return string(fields[field]) == "null" }
	if cleared("softDeletePolicy") {
		return nil, invalid("squall: softDeletePolicy cannot be null; a retentionDurationSeconds of 0 turns soft delete off")
	}
	if cleared("iamConfiguration") {
		return nil, invalid("squall: iamConfiguration cannot be null")
	}
	uniform, err := in.IamConfiguration.uniformAccess()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.lookup(r.PathValue("bucket"), "storage.buckets.update")
	if err != nil {
		return nil, err
	}
	if err := checkMatch(r, "ifMetagenerationMatch", "ifMetagenerationNotMatch", b.Metageneration); err != nil {
		return nil, err
	}
	if in.Name != "" && in.Name != b.Name || in.Location != "" && !strings.EqualFold(in.Location, b.Location) ||
		in.CustomPlacementConfig != nil && (b.CustomPlacementConfig == nil || !slices.Equal(in.CustomPlacementConfig.DataLocations, b.CustomPlacementConfig.DataLocations)) {
		return nil, invalid("squall: name, location and customPlacementConfig are set on insert and cannot change")
	}
	if (in.ObjectRetention != nil || cleared("objectRetention")) && !sameObjectRetention(in.ObjectRetention, b.ObjectRetention) {
		return nil, invalid("squall: object retention can be turned on for an existing bucket only in the console, and never off")
	}
	labels := maps.Clone(b.Labels)
	if labels == nil || cleared("labels") {
		labels = map[string]string{}
	}
	for k, v := range in.Labels {
		if v == nil {
			delete(labels, k)
		} else {
			labels[k] = *v
		}
	}
	if err := validateLabels(labels); err != nil {
		return nil, err
	}
	class := b.StorageClass
	if in.StorageClass != "" {
		class = strings.ToUpper(in.StorageClass)
		if !slices.Contains(storageClasses, class) {
			return nil, invalid("Invalid argument: storage class '%s' is not valid.", class)
		}
	}
	changed := s.now()
	retention, err := nextRetentionPolicy(b, in.RetentionPolicy, cleared("retentionPolicy"), changed)
	if err != nil {
		return nil, err
	}
	softDelete, err := nextSoftDeletePolicy(b, in.SoftDeletePolicy, changed)
	if err != nil {
		return nil, err
	}
	iam, err := nextIamConfiguration(b, uniform, publicAccessPrevention(in.IamConfiguration), changed)
	if err != nil {
		return nil, err
	}
	if iam.UniformBucketLevelAccess.Enabled && aclRequested(r) {
		return nil, uniformAccessBucketACL()
	}
	if len(labels) == 0 {
		labels = nil
	}
	b.Labels, b.StorageClass, b.RetentionPolicy, b.SoftDeletePolicy, b.IamConfiguration = labels, class, retention, softDelete, iam
	recordSoftDelete(b, changed)
	if in.DefaultEventBasedHold != nil {
		b.DefaultEventBasedHold = *in.DefaultEventBasedHold
	} else if cleared("defaultEventBasedHold") {
		b.DefaultEventBasedHold = false
	}
	if in.Billing != nil {
		b.Billing = new(*in.Billing)
	} else if cleared("billing") {
		b.Billing = nil
	}
	if in.Versioning != nil {
		b.Versioning = new(*in.Versioning)
	} else if cleared("versioning") {
		b.Versioning = nil
	}
	if in.CORS != nil {
		b.CORS = cors
	}
	if in.Encryption != nil {
		b.Encryption = new(*in.Encryption)
	} else if cleared("encryption") {
		b.Encryption = nil
	}
	if in.RPO != "" || cleared("rpo") {
		b.RPO = in.RPO
	}
	touchAt(b, changed)
	return b.clone(), nil
}

// nextIamConfiguration is b's iamConfiguration once uniform, if not nil, turns uniform bucket-level access on or off at t, and publicAccess, if set, replaces its public access prevention.
func nextIamConfiguration(b *bucket, uniform *bool, publicAccess string, t time.Time) (*IamConfiguration, *apiError) {
	next := new(*b.IamConfiguration)
	next.PublicAccessPrevention = cmp.Or(publicAccess, next.PublicAccessPrevention)
	if uniform == nil || *uniform == b.uniformAccess() {
		return next, nil
	}
	if !*uniform {
		if len(b.folders) > 0 {
			return nil, &apiError{
				Status: http.StatusConflict, Reason: "conflict",
				Message: "Uniform bucket-level access cannot be disabled while the bucket contains managed folders.",
			}
		}
		if locked, err := time.Parse(time.RFC3339, b.IamConfiguration.UniformBucketLevelAccess.LockedTime); err == nil && !t.Before(locked) {
			return nil, invalid("Uniform bucket-level access cannot be disabled after it has been enabled for 90 days.")
		}
		if conditional(b.bindings) {
			return nil, invalid("Uniform bucket-level access cannot be disabled while the bucket's IAM policy has conditions.")
		}
	}
	return iamConfiguration(*uniform, next.PublicAccessPrevention, t), nil
}

func (s *Server) deleteBucket(r *http.Request) (any, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name := r.PathValue("bucket")
	b, err := s.lookup(name, "storage.buckets.delete")
	if err != nil {
		return nil, err
	}
	if err := checkMatch(r, "ifMetagenerationMatch", "ifMetagenerationNotMatch", b.Metageneration); err != nil {
		return nil, err
	}
	if !b.empty() {
		return nil, &apiError{Status: http.StatusConflict, Reason: "conflict", Message: "The bucket you tried to delete is not empty."}
	}
	delete(s.buckets, name)
	s.softDeleteBucket(b)
	return nil, nil
}

type bucketList struct {
	Kind          string   `json:"kind"`
	Items         []Bucket `json:"items,omitzero"`
	NextPageToken string   `json:"nextPageToken,omitzero"`
}

func (s *Server) listBuckets(r *http.Request) (any, *apiError) {
	project := r.URL.Query().Get("project")
	if project == "" {
		return nil, required("project")
	}
	if _, err := boolParam(r, "returnPartialSuccess"); err != nil {
		return nil, err
	}
	soft, err := boolParam(r, "softDeleted")
	if err != nil {
		return nil, err
	}
	prefix := r.URL.Query().Get("prefix")
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []Bucket
	key := func(b Bucket) string { return b.Name }
	if soft {
		s.purgeBuckets()
		for _, b := range s.softDeletedBuckets() {
			if b.Project == project && strings.HasPrefix(b.Name, prefix) {
				all = append(all, b)
			}
		}
		key = func(b Bucket) string { return fmt.Sprintf("%s\x00%020d", b.Name, b.Generation) }
	} else {
		for _, name := range slices.Sorted(maps.Keys(s.buckets)) {
			if b := s.buckets[name]; b.Project == project && strings.HasPrefix(name, prefix) {
				all = append(all, b.clone())
			}
		}
	}
	items, next, err := page(r, all, key, "maxResults")
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].Project = ""
	}
	return bucketList{Kind: "storage#buckets", Items: items, NextPageToken: next}, nil
}

// Buckets returns every bucket the caller has, ordered by name.
func (s *Server) Buckets() []Bucket {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Bucket, 0, len(s.buckets))
	for _, name := range slices.Sorted(maps.Keys(s.buckets)) {
		out = append(out, s.buckets[name].clone())
	}
	return out
}

// LookupBucket returns the named bucket, if the caller has it.
func (s *Server) LookupBucket(name string) (Bucket, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[name]
	if !ok {
		return Bucket{}, false
	}
	return b.clone(), true
}

// PutBucket creates b in its Project from the fields buckets.insert takes (a locked RetentionPolicy too) and returns it.
func (s *Server) PutBucket(b Bucket) (Bucket, error) {
	if b.Project == "" {
		return Bucket{}, errors.New("squall: a bucket needs a project")
	}
	in := Bucket{
		Name: b.Name, Location: b.Location, StorageClass: b.StorageClass, Labels: b.Labels, Versioning: b.Versioning,
		CORS: b.CORS, CustomPlacementConfig: b.CustomPlacementConfig, Encryption: b.Encryption, RPO: b.RPO, Project: b.Project,
		RetentionPolicy: b.RetentionPolicy, DefaultEventBasedHold: b.DefaultEventBasedHold, ObjectRetention: b.ObjectRetention,
		SoftDeletePolicy: b.SoftDeletePolicy, Billing: b.Billing, IamConfiguration: b.IamConfiguration,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, err := s.store((&bucket{Bucket: in}).clone())
	if err != nil {
		return Bucket{}, err
	}
	return stored.clone(), nil
}

// PutForeignBucket holds name for someone the caller cannot reach, so inserting it conflicts and calls on it are forbidden.
func (s *Server) PutForeignBucket(name string) error {
	if !validBucketName(name) {
		return invalid("Invalid bucket name: '%s'", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.buckets[name]; ok {
		return fmt.Errorf("squall: the caller has bucket %s", name)
	}
	s.foreign[name] = true
	return nil
}

// timestamp reads the server's clock, and formats it as the API does.
func (s *Server) timestamp() (time.Time, string) {
	t := s.now().UTC()
	return t, t.Format(timeFormat)
}

// nextGeneration returns a generation number above every earlier one, from t where it can. The caller holds s.mu.
func (s *Server) nextGeneration(t time.Time) int64 {
	s.lastGeneration = max(s.lastGeneration+1, t.UnixMicro())
	return s.lastGeneration
}
