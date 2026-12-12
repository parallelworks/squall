package filestore

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/parallelworks/squall/access"
)

// WithPolicy refuses calls that need a permission p lacks and records what each needed; without it every call is allowed.
func WithPolicy(p *access.Policy) Option {
	return func(s *Server) { s.policy = p }
}

// basePermissions are from the Filestore IAM permissions reference.
var basePermissions = map[string][]string{
	methodCreate: {"file.instances.create"},
	methodList:   {"file.instances.list"},
	methodGet:    {"file.instances.get"},
	methodDelete: {"file.instances.delete"},

	methodOpList:   {"file.operations.list"},
	methodOpGet:    {"file.operations.get"},
	methodOpDelete: {"file.operations.delete"},
	methodOpCancel: {"file.operations.cancel"},
}

// iamResource is the parent for create and list, where the reference checks them.
func iamResource(method, path string) string {
	switch method {
	case methodCreate, methodList:
		return strings.TrimSuffix(path, "/instances")
	case methodOpList:
		return strings.TrimSuffix(path, "/operations")
	}
	return path
}

func permissionDenied(missing []string, resource string) *apiError {
	perm, _, _ := strings.Cut(missing[0], "|")
	full := "//" + service + "/" + resource
	return &apiError{
		Status:   http.StatusForbidden,
		Message:  fmt.Sprintf("Permission '%s' denied on resource '%s' (or it may not exist).", perm, full),
		Reason:   "IAM_PERMISSION_DENIED",
		Domain:   "iam.googleapis.com",
		Metadata: map[string]string{"permission": perm, "resource": full},
	}
}
