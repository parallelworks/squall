package core

import "github.com/parallelworks/squall/internal/oci"

// refused answers a call the policy refused, which OCI answers as it does a
// resource that does not exist.
func refused() *oci.Error { return oci.NotFound() }

// referenced refuses to delete a resource another still refers to.
func referenced(kind, id, otherKind, other string) *oci.Error {
	return oci.Conflict("The %s %s references the %s %s. You must remove the reference to proceed with this operation.", kind, id, otherKind, other)
}

// terminating refuses a change to a resource on its way out.
func terminating(kind, id string) *oci.Error {
	return notAvailable(kind, id, "TERMINATING")
}

// notAvailable refuses a change that needs a resource AVAILABLE when it is
// in state.
func notAvailable(kind, id, state string) *oci.Error {
	return oci.IncorrectState("The %s %s is %s.", kind, id, state)
}
