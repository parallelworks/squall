package iam

import (
	"net/http"

	"github.com/parallelworks/squall/access"
)

// WithPolicy makes the server refuse calls that need an IAM action p lacks,
// as IAM refuses them, and records what each call needed. Without it every
// call is allowed. It does not decide what SimulatePrincipalPolicy answers;
// [WithPrincipal] and [WithPrincipalPolicy] do.
func WithPolicy(p *access.Policy) Option {
	return func(s *Server) { s.policy = p }
}

// needs returns the IAM actions a call to action needs: the action itself,
// and iam:TagRole when CreateRole tags the role it creates.
func needs(action string, p *params) []string {
	perms := []string{"iam:" + action}
	if action == "CreateRole" && len(p.indexes("Tags.member")) > 0 {
		perms = append(perms, "iam:TagRole")
	}
	return perms
}

func (s *Server) accessDenied(perm, action, resource string) *apiError {
	arn := "*"
	switch {
	case resource == "":
	case action == "SimulatePrincipalPolicy":
		arn = resource
	default:
		arn = "arn:aws:iam::" + s.account + ":role/" + resource
		if r, ok := s.LookupRole(resource); ok {
			arn = r.ARN
		}
	}
	return newError(http.StatusForbidden, "AccessDenied",
		"User is not authorized to perform: %s on resource: %s because no identity-based policy allows the %s action", perm, arn, perm)
}
