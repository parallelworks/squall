package iam

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/parallelworks/squall/access"
)

type principalSeed struct {
	arn    string
	policy *access.Policy
}

// WithPrincipal makes SimulatePrincipalPolicy answer for the IAM user, group
// or role arn from what p grants, as [Server.PutPrincipal] does. [New]
// panics if PutPrincipal would refuse it.
func WithPrincipal(arn string, p *access.Policy) Option {
	return func(s *Server) { s.seeds = append(s.seeds, principalSeed{arn, p}) }
}

// PutPrincipal makes SimulatePrincipalPolicy answer for the IAM user, group
// or role arn, such as arn:aws:iam::123456789012:user/ci, from what p grants:
// each action p grants is allowed, and every other one is an implicit deny.
// A nil p grants every action, as a nil [access.Policy] does. Simulating
// does not count as using p's grants. It replaces an earlier grant to the
// same principal, and refuses an ARN that names no user, group or role in
// the server's account.
func (s *Server) PutPrincipal(arn string, p *access.Policy) error {
	ref, ok := parsePrincipalARN(arn)
	switch {
	case !ok:
		return fmt.Errorf("%q is not the ARN of an IAM user, group or role", arn)
	case ref.account != s.account:
		return fmt.Errorf("principal %s is not in account %s", arn, s.account)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.principals[ref.key()] = p
	return nil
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
	EvalActionName       string         `xml:"EvalActionName"`
	EvalResourceName     string         `xml:"EvalResourceName"`
	EvalDecision         string         `xml:"EvalDecision"`
	MatchedStatements    list[struct{}] `xml:"MatchedStatements"`
	MissingContextValues list[string]   `xml:"MissingContextValues"`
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
	grants, err := s.grants(ref)
	if err != nil {
		return nil, err
	}
	end := min(start+limit, len(actions))
	out := simulateResult{IsTruncated: end < len(actions)}
	for _, a := range actions[start:end] {
		decision := "implicitDeny"
		if grants.Grants(a) {
			decision = "allowed"
		}
		out.EvaluationResults.Members = append(out.EvaluationResults.Members, evaluationXML{EvalActionName: a, EvalResourceName: "*", EvalDecision: decision})
	}
	if out.IsTruncated {
		out.Marker = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(end)))
	}
	return out, nil
}

// grants returns what the principal ref is granted: its grant from
// PutPrincipal, or nothing for a role the server holds without one.
func (s *Server) grants(ref principalRef) (*access.Policy, *apiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ref.account == s.account {
		if p, ok := s.principals[ref.key()]; ok {
			return p, nil
		}
		if _, ok := s.roles[strings.ToLower(ref.name)]; ok && ref.kind == "role" {
			return access.Allow(), nil
		}
	}
	return nil, newError(http.StatusNotFound, "NoSuchEntity", "The %s with name %s cannot be found.", ref.kind, ref.name)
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
