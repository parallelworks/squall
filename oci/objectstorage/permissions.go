package objectstorage

// permissions are the OCI permissions each call needs, by fault method name,
// as OCI's policy reference lists them for Object Storage.
var permissions = map[string][]string{
	"objectstorage.namespaces.get":                  {"OBJECTSTORAGE_NAMESPACE_READ"},
	"objectstorage.buckets.create":                  {"BUCKET_CREATE"},
	"objectstorage.buckets.get":                     {"BUCKET_READ"},
	"objectstorage.buckets.list":                    {"BUCKET_INSPECT"},
	"objectstorage.buckets.update":                  {"BUCKET_UPDATE"},
	"objectstorage.buckets.delete":                  {"BUCKET_DELETE"},
	"objectstorage.objects.put":                     {"OBJECT_CREATE"},
	"objectstorage.objects.get":                     {"OBJECT_READ"},
	"objectstorage.objects.head":                    {"OBJECT_READ"},
	"objectstorage.objects.list":                    {"OBJECT_INSPECT"},
	"objectstorage.objects.delete":                  {"OBJECT_DELETE"},
	"objectstorage.preauthenticatedRequests.create": {"PAR_MANAGE"},
	"objectstorage.preauthenticatedRequests.get":    {"PAR_MANAGE"},
	"objectstorage.preauthenticatedRequests.list":   {"PAR_MANAGE"},
	"objectstorage.preauthenticatedRequests.delete": {"PAR_MANAGE"},
}

func need(method string, extra ...string) []string {
	return append(append([]string(nil), permissions[method]...), extra...)
}
