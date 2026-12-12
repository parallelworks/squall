package filestorage

import (
	"net/netip"

	"github.com/parallelworks/squall/internal/oci"
)

// refused answers a call the policy refused, which OCI answers as it does a
// resource that does not exist.
func refused() *oci.Error { return oci.NotFound() }

// validSource reports whether s is an IPv4 CIDR block or address, as an
// export option's source takes.
func validSource(s string) bool {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Addr().Is4()
	}
	a, err := netip.ParseAddr(s)
	return err == nil && a.Is4()
}
