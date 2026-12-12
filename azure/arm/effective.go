package arm

import (
	"slices"
	"strings"

	"github.com/parallelworks/squall/access"
)

// Permission is what one role assignment allows, as Azure lists a caller's
// effective permissions at a scope.
type Permission struct {
	Actions, NotActions, DataActions, NotDataActions []string
}

// WithPermissions sets what a list of the caller's effective permissions
// answers: one entry for each role assignment, in the order given. It does
// not change what calls the server allows, which [WithPolicy] decides. Without
// it, the list answers one entry made from the policy's grants, or, without a
// policy, one that allows every action and data action.
func WithPermissions(perms ...Permission) Option {
	return func(s *Server) {
		s.permissions = make([]Permission, 0, len(perms))
		for _, p := range perms {
			s.permissions = append(s.permissions, Permission{
				Actions: slices.Clone(p.Actions), NotActions: slices.Clone(p.NotActions),
				DataActions: slices.Clone(p.DataActions), NotDataActions: slices.Clone(p.NotDataActions),
			})
		}
	}
}

const permissionsPath = "/providers/Microsoft.Authorization/permissions"

func (s *Server) registerPermissionRoutes() {
	const action = "Microsoft.Authorization/permissions/read"
	s.add("GET", sub+permissionsPath, action, false, s.listPermissions)
	s.add("GET", rg+permissionsPath, action, false, s.listPermissions)
	// The SDK writes an empty parent resource path as an empty segment.
	for _, resource := range []string{"/{ns}/{type}/{name}", "/{ns}//{type}/{name}", "/{ns}/{parentType}/{parent}/{type}/{name}"} {
		s.add("GET", rg+"/providers"+resource+permissionsPath, action, false, s.listPermissions)
	}
}

// blobDataActions are the data actions the server checks.
var blobDataActions = []string{
	blobAction + "read", blobAction + "write", blobAction + "add/action", blobAction + "delete",
	blobAction + "deleteBlobVersion/action", blobAction + "tags/read",
}

// policyPermission is what the policy p allows, as one role assignment's
// permissions: each grant under the blob data actions' prefix, or that
// covers a blob data action the server checks, among the data actions, and
// each grant not under that prefix among the actions, so * and
// Microsoft.Storage/* are in both, as the policy grants data actions with
// them.
func policyPermission(p *access.Policy) Permission {
	if p == nil {
		return Permission{Actions: []string{"*"}, DataActions: []string{"*"}}
	}
	var out Permission
	for _, g := range p.Permissions() {
		data := len(g) >= len(blobAction) && strings.EqualFold(g[:len(blobAction)], blobAction)
		if data || slices.ContainsFunc(blobDataActions, access.Allow(g).Grants) {
			out.DataActions = append(out.DataActions, g)
		}
		if !data {
			out.Actions = append(out.Actions, g)
		}
	}
	return out
}

// listPermissions answers the caller's effective permissions at the scope
// the call names, a page of [WithPageSize] at a time.
func (s *Server) listPermissions(c *call) (*reply, *apiError) {
	if c.val("rg") != "" {
		s.mu.Lock()
		err := s.readableGroup(c)
		s.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	perms := s.permissions
	if perms == nil {
		perms = []Permission{policyPermission(s.policy)}
	}
	return pageFixed(s, c, perms, func(p Permission) any {
		list := func(v []string) []string { return append([]string{}, v...) }
		return map[string]any{
			"actions": list(p.Actions), "notActions": list(p.NotActions),
			"dataActions": list(p.DataActions), "notDataActions": list(p.NotDataActions),
		}
	})
}
