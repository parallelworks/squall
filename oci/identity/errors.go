package identity

import "github.com/parallelworks/squall/internal/oci"

// refused answers a call the policy refused, which OCI answers as it does a
// resource that does not exist.
func refused() *oci.Error { return oci.NotFound() }
