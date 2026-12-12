package efs

import (
	"fmt"
	"net/http"

	"github.com/parallelworks/squall/access"
)

// WithPolicy makes the server refuse calls that need an IAM action p lacks,
// as EFS refuses them, and records what each call needed. Without it every
// call is allowed.
func WithPolicy(p *access.Policy) Option {
	return func(s *Server) { s.policy = p }
}

// needs returns the IAM actions a call to op needs, from the EFS API reference.
func needs(op string, c *call) []string {
	perms := []string{"elasticfilesystem:" + op}
	switch op {
	case "CreateFileSystem":
		if len(c.in.(*createFileSystemInput).Tags) > 0 {
			perms = append(perms, "elasticfilesystem:TagResource")
		}
	case "CreateMountTarget":
		perms = append(perms, "ec2:DescribeSubnets", "ec2:DescribeNetworkInterfaces", "ec2:CreateNetworkInterface")
	case "DeleteMountTarget":
		perms = append(perms, "ec2:DeleteNetworkInterface")
	}
	return perms
}

func accessDenied(action string) *apiError {
	return &apiError{
		Status:  http.StatusForbidden,
		Code:    "AccessDeniedException",
		Message: fmt.Sprintf("User is not authorized to perform: %s because no identity-based policy allows the %s action", action, action),
	}
}
