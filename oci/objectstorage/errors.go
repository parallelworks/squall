package objectstorage

import (
	"net/http"

	"github.com/parallelworks/squall/internal/oci"
)

func namespaceNotFound(ns string) *oci.Error {
	return oci.Errorf(http.StatusNotFound, "NamespaceNotFound", "You do not have authorization to perform this request, or the requested resource could not be found: the namespace '%s'.", ns)
}

func bucketNotFound(bucket, ns string) *oci.Error {
	return oci.Errorf(http.StatusNotFound, "BucketNotFound", "Either the bucket named '%s' does not exist in the namespace '%s' or you are not authorized to access it", bucket, ns)
}

func objectNotFound(object, bucket, ns string) *oci.Error {
	return oci.Errorf(http.StatusNotFound, "ObjectNotFound", "The object '%s' was not found in the bucket '%s' in the namespace '%s'", object, bucket, ns)
}

func parNotFound(id string) *oci.Error {
	return oci.Errorf(http.StatusNotFound, "NotFound", "The pre-authenticated request '%s' does not exist.", id)
}

// refused answers a call on the namespace or a compartment that the policy
// refused, which OCI answers as it does one that does not exist.
func refused() *oci.Error { return oci.NotFound() }
