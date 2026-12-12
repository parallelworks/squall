package storage

import (
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"slices"
	"strings"
)

// IamPolicy is a bucket's IAM policy, in the API's JSON shape.
type IamPolicy struct {
	Kind string `json:"kind"`
	// ResourceID is projects/_/buckets/{bucket}.
	ResourceID string `json:"resourceId"`
	// Version is 3 when a binding has a condition, and 1 otherwise.
	Version  int       `json:"version"`
	Bindings []Binding `json:"bindings,omitzero"`
	Etag     string    `json:"etag"`
}

// Binding grants a role to members, under an optional condition.
type Binding struct {
	Role      string   `json:"role"`
	Members   []string `json:"members"`
	Condition *Expr    `json:"condition,omitzero"`
}

// Expr is a binding's condition, in Common Expression Language.
type Expr struct {
	Title       string `json:"title,omitzero"`
	Description string `json:"description,omitzero"`
	Expression  string `json:"expression"`
	Location    string `json:"location,omitzero"`
}

func (b Binding) clone() Binding {
	b.Members = slices.Clone(b.Members)
	if b.Condition != nil {
		b.Condition = new(*b.Condition)
	}
	return b
}

func conditional(bindings []Binding) bool {
	return slices.ContainsFunc(bindings, func(b Binding) bool { return b.Condition != nil })
}

// defaultBindings are what Cloud Storage grants the project's convenience values on a new bucket.
func defaultBindings(project string, uniform bool) []Binding {
	owners := []string{"projectEditor:" + project, "projectOwner:" + project}
	viewers := []string{"projectViewer:" + project}
	bindings := []Binding{
		{Role: "roles/storage.legacyBucketOwner", Members: owners},
		{Role: "roles/storage.legacyBucketReader", Members: viewers},
	}
	if uniform {
		bindings = append(bindings,
			Binding{Role: "roles/storage.legacyObjectOwner", Members: slices.Clone(owners)},
			Binding{Role: "roles/storage.legacyObjectReader", Members: slices.Clone(viewers)})
	}
	return bindings
}

// policyEtag encodes a policy's generation as Cloud Storage's etags do, "CAE=" for the first.
func policyEtag(gen uint64) string {
	return base64.StdEncoding.EncodeToString(binary.AppendUvarint([]byte{0x08}, gen))
}

func (b *bucket) policy() IamPolicy {
	p := IamPolicy{Kind: "storage#policy", ResourceID: "projects/_/buckets/" + b.Name, Version: 1, Etag: policyEtag(b.policyGen)}
	for _, binding := range b.bindings {
		if binding.Condition != nil {
			p.Version = 3
		}
		p.Bindings = append(p.Bindings, binding.clone())
	}
	return p
}

func checkPolicyVersion(field string, v int64) *apiError {
	if v != 0 && v != 1 && v != 3 {
		return invalid("Invalid value for %s: %d. Valid values are 0, 1 and 3.", field, v)
	}
	return nil
}

func (s *Server) getBucketPolicy(r *http.Request) (any, *apiError) {
	version, _, err := int64Param(r, "optionsRequestedPolicyVersion")
	if err != nil {
		return nil, err
	}
	if err := checkPolicyVersion("optionsRequestedPolicyVersion", version); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.lookup(r.PathValue("bucket"), "storage.buckets.getIamPolicy")
	if err != nil {
		return nil, err
	}
	if conditional(b.bindings) && version < 3 {
		return nil, invalid("The IAM policy of bucket %s has conditions, which need optionsRequestedPolicyVersion 3.", b.Name)
	}
	return b.policy(), nil
}

// WithServiceAccountLookup makes setIamPolicy refuse a serviceAccount:
// member whose email exists does not report, with 400 invalid "Service
// account {email} does not exist.", as Cloud Storage refuses one IAM does not
// know yet. Without it every service account exists. exists is called without
// the server's lock held.
func WithServiceAccountLookup(exists func(email string) bool) Option {
	return func(s *Server) { s.serviceAccounts = exists }
}

// unknownServiceAccount returns the first serviceAccount: member of bindings
// that s.serviceAccounts does not know, asking once for each, or "".
func (s *Server) unknownServiceAccount(bindings []Binding) string {
	if s.serviceAccounts == nil {
		return ""
	}
	var asked []string
	for _, b := range bindings {
		for _, m := range b.Members {
			email, ok := strings.CutPrefix(m, "serviceAccount:")
			if !ok || slices.Contains(asked, email) {
				continue
			}
			if !s.serviceAccounts(email) {
				return email
			}
			asked = append(asked, email)
		}
	}
	return ""
}

func (s *Server) setBucketPolicy(r *http.Request) (any, *apiError) {
	body, err := readBody(r, maxBody)
	if err != nil {
		return nil, err
	}
	var in IamPolicy
	if err := unmarshalStrict(body, &in); err != nil {
		return nil, err
	}
	if err := checkPolicy(in); err != nil {
		return nil, err
	}
	unknown := s.unknownServiceAccount(in.Bindings)
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.lookup(r.PathValue("bucket"), "storage.buckets.setIamPolicy")
	if err != nil {
		return nil, err
	}
	if unknown != "" {
		return nil, invalid("Service account %s does not exist.", unknown)
	}
	return setPolicy(b, in)
}

// setPolicy replaces b's bindings with p's, which checkPolicy accepted, as setIamPolicy does. The caller holds s.mu.
func setPolicy(b *bucket, p IamPolicy) (IamPolicy, *apiError) {
	if p.Etag != "" && p.Etag != policyEtag(b.policyGen) {
		return IamPolicy{}, conditionNotMet()
	}
	if conditional(p.Bindings) && !b.uniformAccess() {
		return IamPolicy{}, invalid("IAM conditions can be set only on a bucket with uniform bucket-level access enabled.")
	}
	if b.IamConfiguration.PublicAccessPrevention == "enforced" && addsPublicMember(b.bindings, p.Bindings) {
		return IamPolicy{}, &apiError{
			Status: http.StatusPreconditionFailed, Reason: "conditionNotMet",
			Message: "Public access prevention is enforced on bucket " + b.Name + ", so allUsers and allAuthenticatedUsers cannot be added to its IAM policy.",
		}
	}
	b.bindings = nil
	for _, binding := range p.Bindings {
		b.bindings = append(b.bindings, binding.clone())
	}
	b.policyGen++
	return b.policy(), nil
}

func checkPolicy(p IamPolicy) *apiError {
	if err := checkPolicyVersion("policy.version", int64(p.Version)); err != nil {
		return err
	}
	if conditional(p.Bindings) && p.Version != 3 {
		return invalid("Invalid value for policy.version: %d. A policy with conditions must be version 3.", p.Version)
	}
	for _, binding := range p.Bindings {
		if !validBucketRole(binding.Role) {
			return invalid("Role %s is not supported for this resource.", binding.Role)
		}
		if len(binding.Members) == 0 {
			return invalid("The binding for role %s has no members.", binding.Role)
		}
		for _, m := range binding.Members {
			if !validMember(m) {
				return invalid("Invalid member %q: policy members must be of the form \"<type>:<value>\".", m)
			}
		}
		if binding.Condition != nil && binding.Condition.Expression == "" {
			return invalid("The condition of the binding for role %s has no expression.", binding.Role)
		}
	}
	return nil
}

// validBucketRole reports whether role is a Cloud Storage role or a custom role of a project or organization.
func validBucketRole(role string) bool {
	if name, ok := strings.CutPrefix(role, "roles/storage."); ok {
		return name != "" && !strings.ContainsAny(name, "/.")
	}
	for _, kind := range []string{"projects/", "organizations/"} {
		if rest, ok := strings.CutPrefix(role, kind); ok {
			owner, name, found := strings.Cut(rest, "/roles/")
			return found && owner != "" && !strings.Contains(owner, "/") && name != "" && !strings.Contains(name, "/")
		}
	}
	return false
}

func validMember(m string) bool {
	if m == "allUsers" || m == "allAuthenticatedUsers" {
		return true
	}
	kind, value, ok := strings.Cut(m, ":")
	if !ok || value == "" {
		return false
	}
	switch kind {
	case "user", "serviceAccount", "group":
		return strings.Contains(value, "@")
	case "domain", "projectOwner", "projectEditor", "projectViewer", "principal", "principalSet":
		return true
	case "deleted":
		kind, value, ok := strings.Cut(value, ":")
		return ok && (kind == "user" || kind == "serviceAccount" || kind == "group") && strings.Contains(value, "@")
	}
	return false
}

// addsPublicMember reports whether next grants allUsers or allAuthenticatedUsers a role that have does not.
func addsPublicMember(have, next []Binding) bool {
	granted := func(role, member string) bool {
		return slices.ContainsFunc(have, func(b Binding) bool { return b.Role == role && slices.Contains(b.Members, member) })
	}
	for _, b := range next {
		for _, m := range b.Members {
			if (m == "allUsers" || m == "allAuthenticatedUsers") && !granted(b.Role, m) {
				return true
			}
		}
	}
	return false
}

// bucketPermission reports whether perm is storage.{buckets,objects,managedFolders}.{capability}.
func bucketPermission(perm string) bool {
	parts := strings.Split(perm, ".")
	return len(parts) == 3 && parts[0] == "storage" && slices.Contains([]string{"buckets", "objects", "managedFolders"}, parts[1]) &&
		parts[2] != "" && !strings.ContainsFunc(parts[2], func(c rune) bool { return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') })
}

func (s *Server) testBucketPermissions(r *http.Request) (any, *apiError) {
	perms := r.URL.Query()["permissions"]
	if len(perms) == 0 {
		return nil, required("permissions")
	}
	for _, perm := range perms {
		if perm == "storage.buckets.list" || perm == "storage.buckets.create" {
			return nil, invalid("Permission %s applies to projects, not buckets.", perm)
		}
		if !bucketPermission(perm) {
			return nil, invalid("Invalid permission: %s. Permissions are of the form storage.{buckets,objects,managedFolders}.{capability}.", perm)
		}
	}
	name := r.PathValue("bucket")
	s.mu.Lock()
	_, held := s.buckets[name]
	foreign := s.foreign[name]
	s.mu.Unlock()
	if !held && !foreign {
		return nil, notFoundBucket()
	}
	out := struct {
		Kind        string   `json:"kind"`
		Permissions []string `json:"permissions,omitzero"`
	}{Kind: "storage#testIamPermissionsResponse"}
	for _, perm := range perms {
		if held && s.policy.Grants(perm) && !slices.Contains(out.Permissions, perm) {
			out.Permissions = append(out.Permissions, perm)
		}
	}
	return out, nil
}

// BucketPolicy returns the IAM policy of the named bucket, if the caller has it.
func (s *Server) BucketPolicy(name string) (IamPolicy, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[name]
	if !ok {
		return IamPolicy{}, false
	}
	return b.policy(), true
}

// PutBucketPolicy replaces the named bucket's IAM policy with p's bindings,
// checked as setIamPolicy checks them, p's Etag and Version included, but
// without looking service accounts up, and returns the policy set.
func (s *Server) PutBucketPolicy(name string, p IamPolicy) (IamPolicy, error) {
	if err := checkPolicy(p); err != nil {
		return IamPolicy{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[name]
	if !ok {
		return IamPolicy{}, notFoundBucket()
	}
	set, err := setPolicy(b, p)
	if err != nil {
		return IamPolicy{}, err
	}
	return set, nil
}
