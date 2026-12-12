package oci

import (
	"fmt"
	"strings"
)

// DefaultRegion is the region a stand-in serves unless told otherwise.
const DefaultRegion = "us-ashburn-1"

// DefaultADPrefix is the tenancy prefix of the default availability domain
// names.
const DefaultADPrefix = "Sqll"

var regionKeys = map[string]string{
	"us-ashburn-1":   "iad",
	"us-phoenix-1":   "phx",
	"us-sanjose-1":   "sjc",
	"us-chicago-1":   "ord",
	"ca-toronto-1":   "yyz",
	"ca-montreal-1":  "yul",
	"uk-london-1":    "lhr",
	"eu-frankfurt-1": "fra",
	"eu-amsterdam-1": "ams",
	"eu-zurich-1":    "zrh",
	"ap-tokyo-1":     "nrt",
	"ap-osaka-1":     "kix",
	"ap-sydney-1":    "syd",
	"ap-mumbai-1":    "bom",
	"sa-saopaulo-1":  "gru",
}

// RegionKey is the short key OCIDs of region's resources carry, such as iad
// for us-ashburn-1, or the region's name for a region it does not know.
func RegionKey(region string) string {
	if k, ok := regionKeys[region]; ok {
		return k
	}
	return region
}

// ID returns the n-th OCID of resource type kind that service makes in the
// region with key regionKey, or a global one when regionKey is empty.
func ID(kind string, service uint16, regionKey string, n uint64) string {
	return fmt.Sprintf("ocid1.%s.oc1.%s.aaaaaaaasq%04x%012x", kind, regionKey, service, n)
}

// ADName is the name of region's n-th availability domain in a tenancy with
// prefix, such as Sqll:US-ASHBURN-AD-1 or Sqll:EU-FRANKFURT-1-AD-1, as OCI
// names them.
func ADName(prefix, region string, n int) string {
	name := strings.ToUpper(region)
	switch region {
	case "us-ashburn-1":
		name = "US-ASHBURN"
	case "us-phoenix-1":
		name = "PHX"
	}
	return fmt.Sprintf("%s:%s-AD-%d", prefix, name, n)
}

// DefaultADs are the availability domains a region has unless told
// otherwise: three, with the default prefix.
func DefaultADs(region string) []string {
	return []string{ADName(DefaultADPrefix, region, 1), ADName(DefaultADPrefix, region, 2), ADName(DefaultADPrefix, region, 3)}
}
