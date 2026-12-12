package iam

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// policyRef is a managed policy's ARN, arn:PARTITION:iam::ACCOUNT:policy/PATH/NAME.
type policyRef struct {
	partition, account, path, name string
}

var policyNameField = newField("policyName", 1, 128, `[\w+=,.@-]+`, `[\w+=,.@-]+`)

func parsePolicyARN(arn string) (policyRef, bool) {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[1] == "" || parts[2] != "iam" || parts[3] != "" {
		return policyRef{}, false
	}
	resource, ok := strings.CutPrefix(parts[5], "policy/")
	if !ok || (parts[4] != "aws" && !validAccount(parts[4])) {
		return policyRef{}, false
	}
	i := strings.LastIndex(resource, "/")
	ref := policyRef{partition: parts[1], account: parts[4], path: "/" + resource[:i+1], name: resource[i+1:]}
	if !policyNameField.re.MatchString(ref.name) || len(ref.name) > policyNameField.max || !pathField.re.MatchString(ref.path) {
		return policyRef{}, false
	}
	return ref, true
}

// attachable refuses a policy ARN that is malformed or names a policy the
// account cannot attach. The caller holds s.mu.
func (s *Server) attachable(arn string) *apiError {
	ref, ok := parsePolicyARN(arn)
	if !ok {
		return invalidARN(arn)
	}
	if ref.partition != "aws" || (ref.account != "aws" && !s.policies[arn]) {
		return notAttachable(arn)
	}
	return nil
}

func (s *Server) attachRolePolicy(p *params) (any, *apiError) {
	var arn string
	name, err := readRoleName(p, func(v *violations) { arn = p.read(v, "PolicyArn", policyARNField, true) })
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.lookup(name)
	if err != nil {
		return nil, err
	}
	if err := s.attachable(arn); err != nil {
		return nil, err
	}
	i, attached := slices.BinarySearch(r.AttachedPolicies, arn)
	if attached {
		return nil, nil
	}
	if s.attachedPolicyLimit > 0 && len(r.AttachedPolicies) >= s.attachedPolicyLimit {
		return nil, limitExceeded("PoliciesPerRole", s.attachedPolicyLimit)
	}
	r.AttachedPolicies = slices.Insert(r.AttachedPolicies, i, arn)
	return nil, nil
}

func (s *Server) detachRolePolicy(p *params) (any, *apiError) {
	var arn string
	name, err := readRoleName(p, func(v *violations) { arn = p.read(v, "PolicyArn", policyARNField, true) })
	if err != nil {
		return nil, err
	}
	if _, ok := parsePolicyARN(arn); !ok {
		return nil, invalidARN(arn)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.lookup(name)
	if err != nil {
		return nil, err
	}
	i, attached := slices.BinarySearch(r.AttachedPolicies, arn)
	if !attached {
		return nil, newError(http.StatusNotFound, "NoSuchEntity", "Policy %s was not found.", arn)
	}
	r.AttachedPolicies = slices.Delete(r.AttachedPolicies, i, i+1)
	return nil, nil
}

type attachedPolicyXML struct {
	PolicyName string `xml:"PolicyName"`
	PolicyArn  string `xml:"PolicyArn"`
}

type listAttachedResult struct {
	AttachedPolicies list[attachedPolicyXML] `xml:"AttachedPolicies"`
	IsTruncated      bool                    `xml:"IsTruncated"`
	Marker           string                  `xml:"Marker,omitempty"`
}

func (s *Server) listAttachedRolePolicies(p *params) (any, *apiError) {
	var (
		prefix, marker string
		limit          int
	)
	name, err := readRoleName(p, func(v *violations) {
		prefix = p.read(v, "PathPrefix", pathPrefixField, false)
		limit, marker = p.page(v)
	})
	if err != nil {
		return nil, err
	}
	after := ""
	if marker != "" {
		b, err := base64.RawURLEncoding.DecodeString(marker)
		if err != nil {
			return nil, badMarker(marker)
		}
		after = string(b)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.lookup(name)
	if err != nil {
		return nil, err
	}
	out := listAttachedResult{}
	for _, arn := range r.AttachedPolicies {
		ref, _ := parsePolicyARN(arn)
		if arn <= after || !strings.HasPrefix(ref.path, prefix) {
			continue
		}
		if len(out.AttachedPolicies.Members) == limit {
			out.IsTruncated = true
			last := out.AttachedPolicies.Members[limit-1].PolicyArn
			out.Marker = base64.RawURLEncoding.EncodeToString([]byte(last))
			break
		}
		out.AttachedPolicies.Members = append(out.AttachedPolicies.Members, attachedPolicyXML{ref.name, arn})
	}
	return out, nil
}

func badMarker(marker string) *apiError {
	return invalidInput("squall: the marker %s was not issued by this server for this call", marker)
}

// PutPolicy makes the customer managed policy arn, in the server's account,
// attachable to roles. AWS managed policies always are. It refuses an ARN
// that is not a policy in the aws partition and the server's account or
// AWS's.
func (s *Server) PutPolicy(arn string) error {
	ref, ok := parsePolicyARN(arn)
	switch {
	case !ok:
		return fmt.Errorf("%q is not a managed policy ARN", arn)
	case ref.partition != "aws" || (ref.account != "aws" && ref.account != s.account):
		return fmt.Errorf("policy %s is not in the aws partition and account %s", arn, s.account)
	}
	if ref.account == s.account {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.policies[arn] = true
	}
	return nil
}
