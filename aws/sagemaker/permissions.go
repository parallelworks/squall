package sagemaker

import (
	"encoding/json"
	"strings"

	"github.com/parallelworks/squall/access"
)

// WithPolicy makes the server refuse calls that need an IAM action p lacks,
// as SageMaker refuses them, and records what each call needed. Without it
// every call is allowed.
func WithPolicy(p *access.Policy) Option {
	return func(s *Server) { s.policy = p }
}

// needs returns the IAM actions a call needs: sagemaker: and its operation,
// sagemaker:AddTags for a create that tags what it makes, and iam:PassRole
// for a create whose settings name an execution role.
func needs(name string, c *call) []string {
	perms := []string{"sagemaker:" + name}
	var tags int
	var settings []json.RawMessage
	switch in := c.in.(type) {
	case *createDomainInput:
		tags, settings = len(in.Tags), []json.RawMessage{in.DefaultUserSettings, in.DefaultSpaceSettings}
	case *createUserProfileInput:
		tags, settings = len(in.Tags), []json.RawMessage{in.UserSettings}
	}
	if tags > 0 {
		perms = append(perms, "sagemaker:AddTags")
	}
	for _, raw := range settings {
		var user userSettingsJSON
		if present(raw) && json.Unmarshal(raw, &user) == nil && deref(user.ExecutionRole) != "" {
			c.role = *user.ExecutionRole
			return append(perms, "iam:PassRole")
		}
	}
	return perms
}

// notAuthorized is the error for a call that needs action, which acts on
// target, the resource part of its ARN or a collection.
func (s *Server) notAuthorized(action string, c *call, target string) *apiError {
	resource := "*"
	switch {
	case action == "iam:PassRole":
		resource = c.role
	case strings.Contains(target, "/"):
		resource = s.arn(c.region, target)
	}
	return clientError("AccessDeniedException",
		"User is not authorized to perform: %s on resource: %s because no identity-based policy allows the %s action",
		action, resource, action)
}
