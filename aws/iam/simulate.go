package iam

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/parallelworks/squall/access"
)

// principal is what SimulatePrincipalPolicy evaluates for a user, group or
// role: what [Server.PutPrincipal] grants it and its inline policies.
type principal struct {
	grants   *access.Policy
	policies []inlinePolicy
}

// WithPrincipal makes SimulatePrincipalPolicy answer for the IAM user, group
// or role arn from what p grants, as [Server.PutPrincipal] does. [New]
// panics if PutPrincipal would refuse it.
func WithPrincipal(arn string, p *access.Policy) Option {
	return func(s *Server) { s.seeds = append(s.seeds, func() error { return s.PutPrincipal(arn, p) }) }
}

// WithPrincipalPolicy gives the IAM user, group or role arn the inline
// policy name, as [Server.PutPrincipalPolicy] does. [New] panics if
// PutPrincipalPolicy would refuse it.
func WithPrincipalPolicy(arn, name, document string) Option {
	return func(s *Server) {
		s.seeds = append(s.seeds, func() error { return s.PutPrincipalPolicy(arn, name, document) })
	}
}

// PutPrincipal makes SimulatePrincipalPolicy answer for the IAM user, group
// or role arn, such as arn:aws:iam::123456789012:user/ci, from what p grants:
// each action p grants is allowed, and every other one is an implicit deny,
// unless a statement of the principal's inline policies
// ([Server.PutPrincipalPolicy]) decides it. A nil p grants every action, as
// a nil [access.Policy] does. Simulating does not count as using p's grants.
// It replaces an earlier grant to the same principal and keeps its inline
// policies, and refuses an ARN that names no user, group or role in the
// server's account.
func (s *Server) PutPrincipal(arn string, p *access.Policy) error {
	ref, err := s.principalRef(arn)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.principal(ref).grants = p
	return nil
}

// PutPrincipalPolicy gives the IAM user, group or role arn the inline policy
// name, for SimulatePrincipalPolicy to evaluate, as PutUserPolicy,
// PutGroupPolicy and PutRolePolicy would. document is a JSON identity policy
// whose statements each have an Effect of Allow or Deny, an Action or
// NotAction, and the Resource "*". A Deny statement that covers an action
// wins over every Allow statement and over what [Server.PutPrincipal]
// grants. It replaces the principal's policy of the same name, without
// regard to case, and keeps what PutPrincipal grants; a principal
// PutPrincipal has not granted anything holds only what its policies allow.
// Like grants, inline policies are kept apart from the roles the server
// holds, so they do not block DeleteRole. It refuses an ARN PutPrincipal
// would, a policy name IAM would, and a document IAM would find malformed
// or whose statements have a Condition, a NotResource or another Resource,
// which the stand-in does not model. IAM's quotas on the size of a
// principal's inline policies are not checked.
func (s *Server) PutPrincipalPolicy(arn, name, document string) error {
	ref, err := s.principalRef(arn)
	if err != nil {
		return err
	}
	var v violations
	policyNameField.check(&v, policyNameField.name, name)
	if err := v.err(); err != nil {
		return err
	}
	statements, err := parseIdentityPolicy(document)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pr := s.principal(ref)
	policies := slices.Clone(pr.policies)
	policy := inlinePolicy{name, statements}
	if i := slices.IndexFunc(policies, func(p inlinePolicy) bool { return strings.EqualFold(p.name, name) }); i >= 0 {
		policies[i] = policy
	} else {
		policies = append(policies, policy)
	}
	pr.policies = policies
	return nil
}

func (s *Server) principalRef(arn string) (principalRef, error) {
	ref, ok := parsePrincipalARN(arn)
	switch {
	case !ok:
		return principalRef{}, fmt.Errorf("%q is not the ARN of an IAM user, group or role", arn)
	case ref.account != s.account:
		return principalRef{}, fmt.Errorf("principal %s is not in account %s", arn, s.account)
	}
	return ref, nil
}

// principal returns the principal ref, adding it with no grants if the
// server has none. The caller holds s.mu.
func (s *Server) principal(ref principalRef) *principal {
	pr, ok := s.principals[ref.key()]
	if !ok {
		pr = &principal{grants: access.Allow()}
		s.principals[ref.key()] = pr
	}
	return pr
}

// principalRef is an IAM user, group or role ARN, arn:aws:iam::ACCOUNT:KIND/PATH/NAME.
type principalRef struct {
	account, kind, name string
}

func (r principalRef) key() string { return r.kind + "/" + strings.ToLower(r.name) }

func parsePrincipalARN(arn string) (principalRef, bool) {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[1] != "aws" || parts[2] != "iam" || parts[3] != "" || !validAccount(parts[4]) {
		return principalRef{}, false
	}
	kind, rest, _ := strings.Cut(parts[5], "/")
	if kind != "user" && kind != "group" && kind != "role" {
		return principalRef{}, false
	}
	i := strings.LastIndex(rest, "/")
	ref := principalRef{account: parts[4], kind: kind, name: rest[i+1:]}
	if !roleNameField.re.MatchString(ref.name) || !pathField.re.MatchString("/"+rest[:i+1]) {
		return principalRef{}, false
	}
	return ref, true
}

type evaluationXML struct {
	EvalActionName       string             `xml:"EvalActionName"`
	EvalResourceName     string             `xml:"EvalResourceName"`
	EvalDecision         string             `xml:"EvalDecision"`
	MatchedStatements    list[statementXML] `xml:"MatchedStatements"`
	MissingContextValues list[string]       `xml:"MissingContextValues"`
}

type statementXML struct {
	SourcePolicyID   string      `xml:"SourcePolicyId"`
	SourcePolicyType string      `xml:"SourcePolicyType"`
	StartPosition    positionXML `xml:"StartPosition"`
	EndPosition      positionXML `xml:"EndPosition"`
}

type simulateResult struct {
	EvaluationResults list[evaluationXML] `xml:"EvaluationResults"`
	IsTruncated       bool                `xml:"IsTruncated"`
	Marker            string              `xml:"Marker,omitempty"`
}

func (s *Server) simulatePrincipalPolicy(p *params) (any, *apiError) {
	var v violations
	source := p.read(&v, "PolicySourceArn", sourceARNField, true)
	actions, sent := p.members("ActionNames")
	if !sent {
		v.add("Value null at 'actionNames' failed to satisfy constraint: Member must not be null")
	}
	for i, a := range actions {
		actionNameField.check(&v, "actionNames."+strconv.Itoa(i+1)+".member", a)
	}
	limit, marker := p.page(&v)
	if err := p.done(); err != nil {
		return nil, err
	}
	if err := v.err(); err != nil {
		return nil, err
	}
	for _, a := range actions {
		if err := checkActionName(a); err != nil {
			return nil, err
		}
	}
	start := 0
	if marker != "" {
		b, err := base64.RawURLEncoding.DecodeString(marker)
		n, convErr := strconv.Atoi(string(b))
		if err != nil || convErr != nil || n <= 0 || n >= len(actions) {
			return nil, badMarker(marker)
		}
		start = n
	}
	ref, ok := parsePrincipalARN(source)
	if !ok {
		return nil, invalidInput("Invalid Entity Arn: %s does not clearly define entity type and name.", source)
	}
	pr, err := s.lookupPrincipal(ref)
	if err != nil {
		return nil, err
	}
	end := min(start+limit, len(actions))
	out := simulateResult{IsTruncated: end < len(actions)}
	for _, a := range actions[start:end] {
		decision, matched := pr.decide(ref.kind, a)
		out.EvaluationResults.Members = append(out.EvaluationResults.Members,
			evaluationXML{EvalActionName: a, EvalResourceName: "*", EvalDecision: decision, MatchedStatements: list[statementXML]{matched}})
	}
	if out.IsTruncated {
		out.Marker = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(end)))
	}
	return out, nil
}

// lookupPrincipal returns what SimulatePrincipalPolicy evaluates for ref, or
// a principal granted nothing for a role the server holds that has neither
// a grant nor inline policies.
func (s *Server) lookupPrincipal(ref principalRef) (principal, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ref.account == s.account {
		if p, ok := s.principals[ref.key()]; ok {
			return *p, nil
		}
		if _, ok := s.roles[strings.ToLower(ref.name)]; ok && ref.kind == "role" {
			return principal{grants: access.Allow()}, nil
		}
	}
	return principal{}, newError(http.StatusNotFound, "NoSuchEntity", "The %s with name %s cannot be found.", ref.kind, ref.name)
}

// decide evaluates action as IAM's policy evaluation logic does: a Deny
// statement that covers it wins, and otherwise an Allow statement or the
// principal's grants allow it. It returns the statements that decided, the
// Deny statements alone when any applies. kind is the principal's, user,
// group or role, which is the type of its inline policies.
func (pr principal) decide(kind, action string) (string, []statementXML) {
	var allows, denies []statementXML
	if len(pr.policies) > 0 {
		lower := strings.ToLower(action)
		for _, policy := range pr.policies {
			for _, st := range policy.statements {
				if !st.covers(lower) {
					continue
				}
				matched := statementXML{SourcePolicyID: policy.name, SourcePolicyType: kind, StartPosition: st.start, EndPosition: st.end}
				if st.deny {
					denies = append(denies, matched)
				} else {
					allows = append(allows, matched)
				}
			}
		}
	}
	switch {
	case len(denies) > 0:
		return "explicitDeny", denies
	case len(allows) > 0:
		return "allowed", allows
	case pr.grants.Grants(action):
		return "allowed", nil
	}
	return "implicitDeny", nil
}

// checkActionName refuses an action name the simulator cannot evaluate: one
// with a wildcard, or without a service prefix.
func checkActionName(a string) *apiError {
	if strings.ContainsAny(a, "*?") {
		return invalidInput("Action names may not contain wildcards: %s", a)
	}
	service, name, ok := strings.Cut(a, ":")
	if !ok || service == "" || name == "" || strings.ContainsAny(a, " \t\n") || strings.Contains(name, ":") {
		return invalidInput("Action name %s is not a service prefix and an action, such as iam:CreateRole.", a)
	}
	return nil
}
