package filestore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Enum names, indexed by their numbers in the API; "" marks a number the API does not use.
var (
	states       = []string{stateUnspecified, StateCreating, StateReady, StateRepairing, StateDeleting, "", StateError, StateRestoring, StateSuspended, StateSuspending, StateResuming, "", StateReverting, StatePromoting}
	tiers        = []string{"TIER_UNSPECIFIED", "STANDARD", "PREMIUM", "BASIC_HDD", "BASIC_SSD", "HIGH_SCALE_SSD", "ENTERPRISE", "ZONAL", "REGIONAL"}
	protocols    = []string{"FILE_PROTOCOL_UNSPECIFIED", "NFS_V3", "NFS_V4_1"}
	addressModes = []string{"ADDRESS_MODE_UNSPECIFIED", modeIPv4}
	connectModes = []string{"CONNECT_MODE_UNSPECIFIED", directPeering, privateServiceAccess, "PRIVATE_SERVICE_CONNECT"}
	accessModes  = []string{"ACCESS_MODE_UNSPECIFIED", "READ_ONLY", readWrite}
	squashModes  = []string{"SQUASH_MODE_UNSPECIFIED", noRootSquash, rootSquash}
)

const (
	modeIPv4             = "MODE_IPV4"
	directPeering        = "DIRECT_PEERING"
	privateServiceAccess = "PRIVATE_SERVICE_ACCESS"
	readWrite            = "READ_WRITE"
	noRootSquash         = "NO_ROOT_SQUASH"
	rootSquash           = "ROOT_SQUASH"
)

// readEnum takes a name or a number, as the client sends numbers; unspecified reads as "", as proto3 JSON omits it.
func readEnum(b []byte, names []string, into *string) error {
	if string(b) == "null" {
		*into = ""
		return nil
	}
	var name string
	if json.Unmarshal(b, &name) == nil {
		if name == "" || !slices.Contains(names, name) {
			return fmt.Errorf("invalid value %s, want one of %v", b, known(names))
		}
	} else {
		n, err := strconv.Atoi(string(b))
		if err != nil || n < 0 || n >= len(names) || names[n] == "" {
			return fmt.Errorf("invalid value %s, want one of %v", b, known(names))
		}
		name = names[n]
	}
	if name == names[0] {
		name = ""
	}
	*into = name
	return nil
}

func known(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == "" })
}

type (
	stateValue       string
	tierValue        string
	protocolValue    string
	addressModeValue string
	connectModeValue string
	accessModeValue  string
	squashModeValue  string
)

func (v *stateValue) UnmarshalJSON(b []byte) error { return readEnum(b, states, (*string)(v)) }

func (v *tierValue) UnmarshalJSON(b []byte) error { return readEnum(b, tiers, (*string)(v)) }

func (v *protocolValue) UnmarshalJSON(b []byte) error { return readEnum(b, protocols, (*string)(v)) }

func (v *addressModeValue) UnmarshalJSON(b []byte) error {
	return readEnum(b, addressModes, (*string)(v))
}

func (v *connectModeValue) UnmarshalJSON(b []byte) error {
	return readEnum(b, connectModes, (*string)(v))
}

func (v *accessModeValue) UnmarshalJSON(b []byte) error {
	return readEnum(b, accessModes, (*string)(v))
}

func (v *squashModeValue) UnmarshalJSON(b []byte) error {
	return readEnum(b, squashModes, (*string)(v))
}

// int64Value reads proto3 JSON, which spells an int64 as a string or a number.
type int64Value int64

func (n *int64Value) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*n = 0
		return nil
	}
	v, err := parseInt(b)
	if err != nil {
		return err
	}
	*n = int64Value(v)
	return nil
}

// jsonNumber is a JSON number, which protojson takes for an integer, quoted or not, when its value is whole.
var jsonNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]{1,3})?$`)

// parseInt reads an int64 as protojson does, so 1e3 and "1024.0" are whole and +1024 is not a number.
func parseInt(b []byte) (int64, error) {
	s := string(b)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	if len(s) > 64 || !jsonNumber.MatchString(s) {
		return 0, fmt.Errorf("invalid integer %s", b)
	}
	if !strings.ContainsAny(s, ".eE") {
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid integer %s", b)
		}
		return v, nil
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || !r.IsInt() || !r.Num().IsInt64() {
		return 0, fmt.Errorf("invalid integer %s", b)
	}
	return r.Num().Int64(), nil
}

// FileShareConfig is an instance's file share.
type FileShareConfig struct {
	Name             string             `json:"name"`
	CapacityGb       int64              `json:"capacityGb,string"`
	NfsExportOptions []NfsExportOptions `json:"nfsExportOptions,omitempty"`
}

// NfsExportOptions grants clients at a set of addresses access to a file share.
type NfsExportOptions struct {
	IPRanges   []string `json:"ipRanges,omitempty"`
	AccessMode string   `json:"accessMode,omitzero"`
	SquashMode string   `json:"squashMode,omitzero"`
	AnonUID    int64    `json:"anonUid,string,omitzero"`
	AnonGID    int64    `json:"anonGid,string,omitzero"`
}

// NetworkConfig is the VPC network an instance is reached on.
type NetworkConfig struct {
	Network         string   `json:"network"`
	Modes           []string `json:"modes,omitempty"`
	ReservedIPRange string   `json:"reservedIpRange,omitzero"`
	IPAddresses     []string `json:"ipAddresses,omitempty"`
	ConnectMode     string   `json:"connectMode,omitzero"`
}

// instanceInput is a request's instance: the fields the stand-in models, those it refuses, and output-only ones it ignores.
type instanceInput struct {
	Description string            `json:"description"`
	Tier        tierValue         `json:"tier"`
	Labels      map[string]string `json:"labels"`
	FileShares  []fileShareInput  `json:"fileShares"`
	Networks    []networkInput    `json:"networks"`
	KmsKeyName  string            `json:"kmsKeyName"`
	Protocol    protocolValue     `json:"protocol"`
	Etag        string            `json:"etag"`

	Replication               json.RawMessage `json:"replication"`
	Tags                      json.RawMessage `json:"tags"`
	PerformanceConfig         json.RawMessage `json:"performanceConfig"`
	DeletionProtectionEnabled json.RawMessage `json:"deletionProtectionEnabled"`
	DeletionProtectionReason  json.RawMessage `json:"deletionProtectionReason"`
	DirectoryServices         json.RawMessage `json:"directoryServices"`

	Name                       string          `json:"name"`
	State                      stateValue      `json:"state"`
	StatusMessage              string          `json:"statusMessage"`
	CreateTime                 *time.Time      `json:"createTime"`
	SatisfiesPzs               *bool           `json:"satisfiesPzs"`
	SatisfiesPzi               bool            `json:"satisfiesPzi"`
	SuspensionReasons          json.RawMessage `json:"suspensionReasons"`
	CustomPerformanceSupported bool            `json:"customPerformanceSupported"`
	PerformanceLimits          json.RawMessage `json:"performanceLimits"`
	MinCapacityGb              int64Value      `json:"minCapacityGb"`
	MaxCapacityGb              int64Value      `json:"maxCapacityGb"`
	CapacityStepSizeGb         int64Value      `json:"capacityStepSizeGb"`
}

type fileShareInput struct {
	Name                 string               `json:"name"`
	CapacityGb           int64Value           `json:"capacityGb"`
	NfsExportOptions     []exportOptionsInput `json:"nfsExportOptions"`
	SourceBackup         json.RawMessage      `json:"sourceBackup"`
	SourceBackupdrBackup json.RawMessage      `json:"sourceBackupdrBackup"`
}

type exportOptionsInput struct {
	IPRanges   []string        `json:"ipRanges"`
	AccessMode accessModeValue `json:"accessMode"`
	SquashMode squashModeValue `json:"squashMode"`
	AnonUID    int64Value      `json:"anonUid"`
	AnonGID    int64Value      `json:"anonGid"`
	Network    json.RawMessage `json:"network"`
}

type networkInput struct {
	Network         string             `json:"network"`
	Modes           []addressModeValue `json:"modes"`
	ReservedIPRange string             `json:"reservedIpRange"`
	IPAddresses     []string           `json:"ipAddresses"`
	ConnectMode     connectModeValue   `json:"connectMode"`
	PscConfig       json.RawMessage    `json:"pscConfig"`
}

// unmodeled names the first field set that the stand-in does not model, or "".
func (in *instanceInput) unmodeled() string {
	fields := map[string][]json.RawMessage{
		"replication":               {in.Replication},
		"tags":                      {in.Tags},
		"performanceConfig":         {in.PerformanceConfig},
		"deletionProtectionEnabled": {in.DeletionProtectionEnabled},
		"deletionProtectionReason":  {in.DeletionProtectionReason},
		"directoryServices":         {in.DirectoryServices},
	}
	for _, fs := range in.FileShares {
		fields["fileShares.sourceBackup"] = append(fields["fileShares.sourceBackup"], fs.SourceBackup)
		fields["fileShares.sourceBackupdrBackup"] = append(fields["fileShares.sourceBackupdrBackup"], fs.SourceBackupdrBackup)
		for _, o := range fs.NfsExportOptions {
			fields["fileShares.nfsExportOptions.network"] = append(fields["fileShares.nfsExportOptions.network"], o.Network)
		}
	}
	for _, n := range in.Networks {
		fields["networks.pscConfig"] = append(fields["networks.pscConfig"], n.PscConfig)
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if slices.ContainsFunc(fields[name], func(v json.RawMessage) bool { return !zeroJSON(v) }) {
			return name
		}
	}
	return ""
}

// zeroJSON reports whether v is absent or the zero value of its JSON type, which protojson takes as unset.
func zeroJSON(v json.RawMessage) bool {
	switch string(bytes.TrimSpace(v)) {
	case "", "null", "false", `""`, "0", "{}", "[]":
		return true
	}
	return false
}

// instance is the Instance a request asks for, before the server checks it and fills its defaults.
func (in *instanceInput) instance() *Instance {
	out := &Instance{
		Description: in.Description,
		Tier:        string(in.Tier),
		Labels:      in.Labels,
		KmsKeyName:  in.KmsKeyName,
		Protocol:    string(in.Protocol),
	}
	for _, fs := range in.FileShares {
		share := FileShareConfig{Name: fs.Name, CapacityGb: int64(fs.CapacityGb)}
		for _, o := range fs.NfsExportOptions {
			share.NfsExportOptions = append(share.NfsExportOptions, NfsExportOptions{
				IPRanges: o.IPRanges, AccessMode: string(o.AccessMode), SquashMode: string(o.SquashMode),
				AnonUID: int64(o.AnonUID), AnonGID: int64(o.AnonGID),
			})
		}
		out.FileShares = append(out.FileShares, share)
	}
	for _, n := range in.Networks {
		nc := NetworkConfig{Network: n.Network, ReservedIPRange: n.ReservedIPRange, ConnectMode: string(n.ConnectMode)}
		for _, m := range n.Modes {
			nc.Modes = append(nc.Modes, string(m))
		}
		out.Networks = append(out.Networks, nc)
	}
	return out
}

// tierRule is what the instance creation guide documents for a tier.
type tierRule struct {
	zonal bool
	basic bool
	// sizes are the capacity ranges in GiB: from, to, and the step between.
	sizes [][3]int64
	// custom, when set, is the capacity below which an instance needs performanceConfig.
	custom    int64
	shareName int
	// bits is the prefix length of the block of addresses an instance takes.
	bits int
}

const maxBasic = 65_433 // 63.9 TiB

var tierRules = map[string]tierRule{
	"BASIC_HDD":      {zonal: true, basic: true, sizes: [][3]int64{{1024, maxBasic, 1}}, shareName: 16, bits: 29},
	"BASIC_SSD":      {zonal: true, basic: true, sizes: [][3]int64{{2560, maxBasic, 1}}, shareName: 16, bits: 29},
	"HIGH_SCALE_SSD": {zonal: true, sizes: [][3]int64{{10_240, 102_400, 2560}}, shareName: 32, bits: 24},
	"ENTERPRISE":     {sizes: [][3]int64{{1024, 10_240, 256}}, shareName: 32, bits: 26},
	"ZONAL":          {zonal: true, sizes: [][3]int64{{100, 10_239, 1}, {10_240, 102_400, 2560}}, custom: 1024, shareName: 32, bits: 26},
	"REGIONAL":       {sizes: [][3]int64{{100, 10_239, 1}, {10_240, 102_400, 2560}}, custom: 1024, shareName: 32, bits: 26},
}

func init() {
	tierRules["STANDARD"] = tierRules["BASIC_HDD"]
	tierRules["PREMIUM"] = tierRules["BASIC_SSD"]
}

func (t tierRule) checkCapacity(tier string, capacity int64) *apiError {
	fits := slices.ContainsFunc(t.sizes, func(r [3]int64) bool {
		return capacity >= r[0] && capacity <= r[1] && (capacity-r[0])%r[2] == 0
	})
	if !fits {
		var want []string
		for _, r := range t.sizes {
			want = append(want, fmt.Sprintf("%d to %d GiB in steps of %d GiB", r[0], r[1], r[2]))
		}
		return invalid("Invalid capacity_gb %d for tier %s: it must be %s.", capacity, tier, strings.Join(want, ", or "))
	}
	if capacity < t.custom {
		return invalid("A %s instance of %d GiB, below %d GiB, needs performance_config, which the stand-in does not model.", tier, capacity, t.custom)
	}
	return nil
}

// checkLocation rules out a zonal tier in a region and a regional tier in a zone.
func (t tierRule) checkLocation(tier, location string) *apiError {
	switch parts := strings.Count(location, "-") + 1; {
	case t.zonal && parts == 2:
		return invalid("Invalid location %q: %s instances are created in a zone.", location, tier)
	case !t.zonal && parts == 3:
		return invalid("Invalid location %q: %s instances are created in a region.", location, tier)
	}
	return nil
}

var shareNamePattern = regexp.MustCompile(`^[A-Za-z]([A-Za-z0-9_]*[A-Za-z0-9])?$`)

const (
	maxExportOptions = 10
	maxExportRanges  = 64
)

func (t tierRule) checkShare(tier string, fs *FileShareConfig) *apiError {
	if !shareNamePattern.MatchString(fs.Name) || len(fs.Name) > t.shareName {
		return invalid("Invalid file share name %q: it must have 1 to %d letters, digits and underscores, start with a letter and end with a letter or digit.", fs.Name, t.shareName)
	}
	if fs.CapacityGb == 0 {
		return invalid("file_shares.capacity_gb is required.")
	}
	if err := t.checkCapacity(tier, fs.CapacityGb); err != nil {
		return err
	}
	if len(fs.NfsExportOptions) > maxExportOptions {
		return invalid("A file share takes at most %d nfs_export_options, not %d.", maxExportOptions, len(fs.NfsExportOptions))
	}
	var seen []netip.Prefix
	admin := len(fs.NfsExportOptions) == 0
	for i := range fs.NfsExportOptions {
		o := &fs.NfsExportOptions[i]
		if len(o.IPRanges) == 0 {
			return invalid("nfs_export_options.ip_ranges is required.")
		}
		o.AccessMode = defaultTo(o.AccessMode, readWrite)
		o.SquashMode = defaultTo(o.SquashMode, noRootSquash)
		if !slices.Contains(accessModes[1:], o.AccessMode) || !slices.Contains(squashModes[1:], o.SquashMode) {
			return invalid("Invalid nfs_export_options: access mode %q or squash mode %q is not one the API has.", o.AccessMode, o.SquashMode)
		}
		if o.SquashMode != rootSquash && (o.AnonUID != 0 || o.AnonGID != 0) {
			return invalid("nfs_export_options.anon_uid and anon_gid may only be set with squash_mode ROOT_SQUASH.")
		}
		admin = admin || o.AccessMode == readWrite && o.SquashMode == noRootSquash
		for _, r := range o.IPRanges {
			p, ok := parseRange(r)
			if !ok {
				return invalid("Invalid nfs_export_options.ip_ranges %q: it must be an IPv4 address or CIDR range.", r)
			}
			if i := slices.IndexFunc(seen, p.Overlaps); t.basic && i >= 0 {
				return invalid("Invalid nfs_export_options.ip_ranges: %s overlaps %s, which a %s instance does not allow.", p, seen[i], tier)
			}
			seen = append(seen, p)
		}
	}
	if len(seen) > maxExportRanges {
		return invalid("A file share takes at most %d IP ranges across its nfs_export_options, not %d.", maxExportRanges, len(seen))
	}
	if !admin {
		return invalid("At least one of nfs_export_options must grant READ_WRITE access with NO_ROOT_SQUASH.")
	}
	return nil
}

// parseRange reads an IPv4 address or CIDR range.
func parseRange(r string) (netip.Prefix, bool) {
	if p, err := netip.ParsePrefix(r); err == nil {
		return p.Masked(), p.Addr().Is4()
	}
	a, err := netip.ParseAddr(r)
	if err != nil || !a.Is4() {
		return netip.Prefix{}, false
	}
	return netip.PrefixFrom(a, 32), true
}

func defaultTo(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

const (
	maxLabels      = 64
	maxLabelLength = 63
	maxDescription = 2048
)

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

func checkLabels(labels map[string]string) *apiError {
	if len(labels) > maxLabels {
		return invalid("Too many labels: %d, more than %d.", len(labels), maxLabels)
	}
	for k, v := range labels {
		if !validLabel(k, true) || !validLabel(v, false) {
			return invalid("Invalid label '%s: %s': keys and values have at most 63 lowercase letters, digits, underscores and hyphens, and keys start with a letter.", k, v)
		}
	}
	return nil
}

var enumPaths = []struct {
	path  []string
	names []string
}{
	{[]string{"state"}, states},
	{[]string{"tier"}, tiers},
	{[]string{"protocol"}, protocols},
	{[]string{"fileShares", "nfsExportOptions", "accessMode"}, accessModes},
	{[]string{"fileShares", "nfsExportOptions", "squashMode"}, squashModes},
	{[]string{"networks", "modes"}, addressModes},
	{[]string{"networks", "connectMode"}, connectModes},
}

func numberEnums(v map[string]any) {
	for _, e := range enumPaths {
		numberAt(v, e.path, e.names)
	}
}

func numberAt(v any, path []string, names []string) {
	switch v := v.(type) {
	case []any:
		for i, item := range v {
			if name, ok := item.(string); ok && len(path) == 0 {
				v[i] = enumNumber(names, name)
				continue
			}
			numberAt(item, path, names)
		}
	case map[string]any:
		if len(path) == 0 {
			return
		}
		if name, ok := v[path[0]].(string); ok && len(path) == 1 {
			v[path[0]] = enumNumber(names, name)
			return
		}
		numberAt(v[path[0]], path[1:], names)
	}
}

func enumNumber(names []string, name string) int {
	n := slices.Index(names, name)
	if n < 0 || name == "" {
		panic("squall: stored an unknown enum value " + name)
	}
	return n
}
