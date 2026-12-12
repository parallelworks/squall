package filestore

import (
	"net/netip"
	"testing"
)

func TestAllocate(t *testing.T) {
	prefixes := func(ss ...string) []netip.Prefix {
		var out []netip.Prefix
		for _, s := range ss {
			out = append(out, netip.MustParsePrefix(s))
		}
		return out
	}
	for _, tc := range []struct {
		name        string
		pools, used []netip.Prefix
		bits        int
		want        string
	}{
		{"empty pool", prefixes("10.0.0.0/8"), nil, 29, "10.0.0.0/29"},
		{"past a block", prefixes("10.0.0.0/8"), prefixes("10.0.0.0/29"), 29, "10.0.0.8/29"},
		{"past a larger range, aligned", prefixes("10.0.0.0/8"), prefixes("10.0.0.0/20"), 26, "10.0.16.0/26"},
		{"past a smaller block, aligned", prefixes("10.0.0.0/8"), prefixes("10.0.0.8/29"), 26, "10.0.0.64/26"},
		{"into the next pool", prefixes("10.0.0.0/29", "10.1.0.0/24"), prefixes("10.0.0.0/29"), 29, "10.1.0.0/29"},
		{"a pool smaller than the block", prefixes("10.0.0.0/30", "10.2.0.0/16"), nil, 29, "10.2.0.0/29"},
		{"a full pool at the top", prefixes("255.255.255.0/24"), prefixes("255.255.255.0/24"), 29, ""},
		{"the last block", prefixes("255.255.255.0/24"), prefixes("255.255.255.0/25", "255.255.255.128/26", "255.255.255.192/27", "255.255.255.224/28", "255.255.255.240/29"), 29, "255.255.255.248/29"},
		{"an IPv6 pool", prefixes("fd00::/64"), nil, 29, ""},
	} {
		got, ok := allocate(tc.pools, tc.bits, tc.used)
		if tc.want == "" && ok || tc.want != "" && got.String() != tc.want {
			t.Errorf("%s: allocate = %v, %v; want %q", tc.name, got, ok, tc.want)
		}
	}
}
