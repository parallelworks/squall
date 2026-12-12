package iam

import (
	"fmt"
	"net/http"

	"github.com/parallelworks/squall/access"
)

// WithPolicy makes the server refuse calls that need a permission p lacks,
// and records what each call needed. Without it every call is allowed.
func WithPolicy(p *access.Policy) Option {
	return func(s *Server) { s.policy = p }
}

const (
	methodCreate    = "iam.projects.serviceAccounts.create"
	methodGet       = "iam.projects.serviceAccounts.get"
	methodList      = "iam.projects.serviceAccounts.list"
	methodDelete    = "iam.projects.serviceAccounts.delete"
	methodUndelete  = "iam.projects.serviceAccounts.undelete"
	methodEnable    = "iam.projects.serviceAccounts.enable"
	methodDisable   = "iam.projects.serviceAccounts.disable"
	methodKeyGet    = "iam.projects.serviceAccounts.keys.get"
	methodKeyList   = "iam.projects.serviceAccounts.keys.list"
	methodKeyDelete = "iam.projects.serviceAccounts.keys.delete"
)

// permissions are from the IAM access control reference.
var permissions = map[string]string{
	methodCreate:    "iam.serviceAccounts.create",
	methodGet:       "iam.serviceAccounts.get",
	methodList:      "iam.serviceAccounts.list",
	methodDelete:    "iam.serviceAccounts.delete",
	methodUndelete:  "iam.serviceAccounts.undelete",
	methodEnable:    "iam.serviceAccounts.enable",
	methodDisable:   "iam.serviceAccounts.disable",
	methodKeyGet:    "iam.serviceAccountKeys.get",
	methodKeyList:   "iam.serviceAccountKeys.list",
	methodKeyDelete: "iam.serviceAccountKeys.delete",
}

// permissionDenied is also the answer for a project the server does not
// hold, and for an account named under projects/- that it does not hold, as
// the API gives no other for something that does not exist.
func permissionDenied(perm string) *apiError {
	return &apiError{
		Status:   http.StatusForbidden,
		Message:  fmt.Sprintf("Permission '%s' denied on resource (or it may not exist).", perm),
		Reason:   "IAM_PERMISSION_DENIED",
		Domain:   "iam.googleapis.com",
		Metadata: map[string]string{"permission": perm},
	}
}
