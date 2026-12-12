package iam

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	minSessionDuration     = 3600
	maxSessionDuration     = 43200
	defaultSessionDuration = 3600
	maxTrustPolicySize     = 2048
)

// Role is an IAM role.
type Role struct {
	Name string
	// ID is the role's unique ID, AROA and 17 more letters and digits.
	ID   string
	ARN  string
	Path string
	// AssumeRolePolicyDocument is the trust policy as sent. The API returns it
	// URL-encoded.
	AssumeRolePolicyDocument string
	Description              string
	// MaxSessionDuration is in seconds.
	MaxSessionDuration int
	Tags               map[string]string
	CreateDate         time.Time
	// AttachedPolicies are the ARNs of the managed policies attached to the
	// role, ordered by ARN.
	AttachedPolicies []string
}

func (r *Role) clone() Role {
	out := *r
	out.Tags = maps.Clone(r.Tags)
	out.AttachedPolicies = slices.Clone(r.AttachedPolicies)
	return out
}

type tagXML struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

// list is an awsQuery list, written as its member elements, empty or not.
type list[T any] struct {
	Members []T `xml:"member"`
}

type roleXML struct {
	Path                     string        `xml:"Path"`
	RoleName                 string        `xml:"RoleName"`
	RoleID                   string        `xml:"RoleId"`
	Arn                      string        `xml:"Arn"`
	CreateDate               string        `xml:"CreateDate"`
	AssumeRolePolicyDocument string        `xml:"AssumeRolePolicyDocument"`
	Description              string        `xml:"Description,omitempty"`
	MaxSessionDuration       int           `xml:"MaxSessionDuration"`
	Tags                     *list[tagXML] `xml:"Tags"`
	RoleLastUsed             *struct{}     `xml:"RoleLastUsed"`
}

type roleResult struct {
	Role roleXML `xml:"Role"`
}

func toXML(r *Role) roleXML {
	out := roleXML{
		Path: r.Path, RoleName: r.Name, RoleID: r.ID, Arn: r.ARN,
		CreateDate:               r.CreateDate.UTC().Format("2006-01-02T15:04:05Z"),
		AssumeRolePolicyDocument: urlEncode(r.AssumeRolePolicyDocument),
		Description:              r.Description,
		MaxSessionDuration:       r.MaxSessionDuration,
	}
	if len(r.Tags) > 0 {
		out.Tags = &list[tagXML]{}
		for _, k := range slices.Sorted(maps.Keys(r.Tags)) {
			out.Tags.Members = append(out.Tags.Members, tagXML{k, r.Tags[k]})
		}
	}
	return out
}

// urlEncode encodes a policy document as IAM returns one, per RFC 3986.
func urlEncode(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

func (s *Server) createRole(p *params) (any, *apiError) {
	var v violations
	r := Role{}
	r.Name = p.read(&v, "RoleName", roleNameField, true)
	r.AssumeRolePolicyDocument = p.read(&v, "AssumeRolePolicyDocument", documentField, true)
	r.Path = p.read(&v, "Path", pathField, false)
	r.Description = p.read(&v, "Description", descriptionField, false)
	r.MaxSessionDuration, _ = p.int(&v, "MaxSessionDuration", "maxSessionDuration", minSessionDuration, maxSessionDuration)
	tags, duplicate := p.tags(&v)
	if err := p.done(); err != nil {
		return nil, err
	}
	if err := v.err(); err != nil {
		return nil, err
	}
	if duplicate != nil {
		return nil, duplicate
	}
	if err := checkTrustPolicy(r.AssumeRolePolicyDocument); err != nil {
		return nil, err
	}
	r.Tags = tags
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, err := s.addRole(r)
	if err != nil {
		return nil, err
	}
	return roleResult{toXML(stored)}, nil
}

// addRole stores r, setting its ID, ARN, defaults and creation date. The
// caller holds s.mu and has checked r.
func (s *Server) addRole(r Role) (*Role, *apiError) {
	key := strings.ToLower(r.Name)
	if _, ok := s.roles[key]; ok {
		return nil, newError(http.StatusConflict, "EntityAlreadyExists", "Role with name %s already exists.", r.Name)
	}
	r.Path = cmp.Or(r.Path, "/")
	r.MaxSessionDuration = cmp.Or(r.MaxSessionDuration, defaultSessionDuration)
	r.ID = s.newID("AROA")
	r.ARN = "arn:aws:iam::" + s.account + ":role" + r.Path + r.Name
	if r.CreateDate.IsZero() {
		r.CreateDate = s.now().UTC().Truncate(time.Second)
	}
	r.Tags = maps.Clone(r.Tags)
	r.AttachedPolicies = slices.Clone(r.AttachedPolicies)
	slices.Sort(r.AttachedPolicies)
	s.roles[key] = &r
	return &r, nil
}

// readRoleName reads RoleName, and the call's other parameters with read.
func readRoleName(p *params, read func(v *violations)) (string, *apiError) {
	var v violations
	name := p.read(&v, "RoleName", roleNameField, true)
	if read != nil {
		read(&v)
	}
	if err := p.done(); err != nil {
		return "", err
	}
	return name, v.err()
}

// lookup finds the role named name, without regard to case. The caller holds s.mu.
func (s *Server) lookup(name string) (*Role, *apiError) {
	r, ok := s.roles[strings.ToLower(name)]
	if !ok {
		return nil, noSuchRole(name)
	}
	return r, nil
}

func (s *Server) getRole(p *params) (any, *apiError) {
	name, err := readRoleName(p, nil)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.lookup(name)
	if err != nil {
		return nil, err
	}
	out := toXML(r)
	out.RoleLastUsed = &struct{}{}
	return roleResult{out}, nil
}

func (s *Server) deleteRole(p *params) (any, *apiError) {
	name, err := readRoleName(p, nil)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.lookup(name)
	if err != nil {
		return nil, err
	}
	if len(r.AttachedPolicies) > 0 {
		return nil, newError(http.StatusConflict, "DeleteConflict", "Cannot delete entity, must detach all policies first.")
	}
	delete(s.roles, strings.ToLower(r.Name))
	return nil, nil
}

// checkTrustPolicy checks a role's trust policy as far as the stand-in
// models one: JSON whose statements name an effect, a principal and an
// action, and no resource.
func checkTrustPolicy(document string) *apiError {
	var policy map[string]json.RawMessage
	if err := json.Unmarshal([]byte(document), &policy); err != nil || policy == nil {
		return malformedPolicy("This policy contains invalid Json")
	}
	size := 0
	for _, c := range document {
		if !unicode.IsSpace(c) {
			size++
		}
	}
	if size > maxTrustPolicySize {
		return limitExceeded("ACLSizePerRole", maxTrustPolicySize)
	}
	syntax := malformedPolicy("Syntax errors in policy.")
	for k := range policy {
		if k != "Version" && k != "Id" && k != "Statement" {
			return syntax
		}
	}
	raw, ok := policy["Statement"]
	if !ok {
		return syntax
	}
	var statements []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &statements); err != nil {
		var one map[string]json.RawMessage
		if err := json.Unmarshal(raw, &one); err != nil {
			return syntax
		}
		statements = []map[string]json.RawMessage{one}
	}
	if len(statements) == 0 {
		return syntax
	}
	for _, st := range statements {
		if st == nil {
			return syntax
		}
		for k := range st {
			switch k {
			case "Sid", "Effect", "Principal", "NotPrincipal", "Action", "NotAction", "Condition":
			case "Resource", "NotResource":
				return malformedPolicy("Has prohibited field " + k)
			default:
				return syntax
			}
		}
		var effect string
		switch raw, ok := st["Effect"]; {
		case !ok:
			return malformedPolicy("Missing required field Effect")
		case json.Unmarshal(raw, &effect) != nil || (effect != "Allow" && effect != "Deny"):
			return syntax
		}
		if _, ok := st["Principal"]; !ok {
			if _, ok := st["NotPrincipal"]; !ok {
				return malformedPolicy("Missing required field Principal")
			}
		}
		if _, ok := st["Action"]; !ok {
			if _, ok := st["NotAction"]; !ok {
				return malformedPolicy("Missing required field Action")
			}
		}
	}
	return nil
}

// PutRole adds r as CreateRole would, with r.AttachedPolicies attached, and
// returns it as stored. r needs a Name and an AssumeRolePolicyDocument; the
// server sets ID and ARN, Path defaults to "/", MaxSessionDuration to 3600
// and CreateDate to now. It refuses what CreateRole and AttachRolePolicy
// would.
func (s *Server) PutRole(r Role) (Role, error) {
	var v violations
	roleNameField.check(&v, roleNameField.name, r.Name)
	documentField.check(&v, documentField.name, r.AssumeRolePolicyDocument)
	if r.Path != "" {
		pathField.check(&v, pathField.name, r.Path)
	}
	descriptionField.check(&v, descriptionField.name, r.Description)
	if d := r.MaxSessionDuration; d != 0 && (d < minSessionDuration || d > maxSessionDuration) {
		v.add("Value '%d' at 'maxSessionDuration' failed to satisfy constraint: Member must have value from %d to %d", d, minSessionDuration, maxSessionDuration)
	}
	duplicate := checkTags(&v, r.Tags, len(r.Tags))
	if err := v.err(); err != nil {
		return Role{}, err
	}
	if duplicate {
		return Role{}, duplicateTags()
	}
	if err := checkTrustPolicy(r.AssumeRolePolicyDocument); err != nil {
		return Role{}, err
	}
	r.AttachedPolicies = slices.Compact(slices.Sorted(slices.Values(r.AttachedPolicies)))
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, arn := range r.AttachedPolicies {
		if err := s.attachable(arn); err != nil {
			return Role{}, err
		}
	}
	if s.attachedPolicyLimit > 0 && len(r.AttachedPolicies) > s.attachedPolicyLimit {
		return Role{}, limitExceeded("PoliciesPerRole", s.attachedPolicyLimit)
	}
	stored, err := s.addRole(r)
	if err != nil {
		return Role{}, err
	}
	return stored.clone(), nil
}

// checkTags checks tags, count of them as sent, the way CreateRole checks
// its Tags, and reports whether two keys differ only in case.
func checkTags(v *violations, tags map[string]string, count int) bool {
	if count > maxTags {
		v.add("Value at 'tags' failed to satisfy constraint: Member must have length less than or equal to %d", maxTags)
		return false
	}
	folded := make(map[string]bool, len(tags))
	duplicate := false
	for i, k := range slices.Sorted(maps.Keys(tags)) {
		at := "tags." + strconv.Itoa(i+1) + ".member"
		tagKeyField.check(v, at+".key", k)
		tagValueField.check(v, at+".value", tags[k])
		lower := strings.ToLower(k)
		duplicate = duplicate || folded[lower]
		folded[lower] = true
	}
	return duplicate
}

// LookupRole returns the role named name, without regard to case.
func (s *Server) LookupRole(name string) (Role, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.roles[strings.ToLower(name)]
	if !ok {
		return Role{}, false
	}
	return r.clone(), true
}

// Roles returns every role the server holds, ordered by name without regard
// to case.
func (s *Server) Roles() []Role {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Role, 0, len(s.roles))
	for _, k := range slices.Sorted(maps.Keys(s.roles)) {
		out = append(out, s.roles[k].clone())
	}
	return out
}
