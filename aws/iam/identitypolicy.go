package iam

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// inlinePolicy is an identity policy embedded in a user, group or role.
type inlinePolicy struct {
	name       string
	statements []policyStatement
}

// policyStatement is one statement of an identity policy, and where it lies
// in the policy's document.
type policyStatement struct {
	deny bool
	// actions are the statement's action patterns, lowercased. With
	// notAction the statement covers every action they do not.
	actions    []string
	notAction  bool
	start, end positionXML
}

type positionXML struct {
	Line   int `xml:"Line"`
	Column int `xml:"Column"`
}

// covers reports whether the statement applies to action, lowercased.
func (st *policyStatement) covers(action string) bool {
	return slices.ContainsFunc(st.actions, func(pattern string) bool { return wildcardMatch(pattern, action) }) != st.notAction
}

// parseIdentityPolicy reads an identity policy document as far as the
// stand-in models one: statements with an Effect, an Action or NotAction,
// and the Resource "*".
func parseIdentityPolicy(document string) ([]policyStatement, error) {
	if !json.Valid([]byte(document)) {
		return nil, malformedPolicy("This policy contains invalid Json")
	}
	syntax := malformedPolicy("Syntax errors in policy.")
	dec := json.NewDecoder(strings.NewReader(document))
	if tok, _ := dec.Token(); tok != json.Delim('{') {
		return nil, syntax
	}
	var statements []policyStatement
	for dec.More() {
		key, _ := dec.Token()
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, syntax
		}
		switch key {
		case "Version":
			var v string
			if json.Unmarshal(raw, &v) != nil || (v != "2012-10-17" && v != "2008-10-17") {
				return nil, syntax
			}
		case "Id":
		case "Statement":
			var err error
			if statements, err = parseStatements(document, int(dec.InputOffset())-len(raw), raw); err != nil {
				return nil, err
			}
		default:
			return nil, syntax
		}
	}
	if len(statements) == 0 {
		return nil, syntax
	}
	return statements, nil
}

// parseStatements reads a policy's Statement element, raw, which starts at
// offset in document.
func parseStatements(document string, offset int, raw json.RawMessage) ([]policyStatement, error) {
	elems, ends := []json.RawMessage{raw}, []int{offset + len(raw)}
	if raw[0] == '[' {
		elems, ends = nil, nil
		dec := json.NewDecoder(bytes.NewReader(raw))
		_, _ = dec.Token()
		for dec.More() {
			var elem json.RawMessage
			if err := dec.Decode(&elem); err != nil {
				return nil, malformedPolicy("Syntax errors in policy.")
			}
			elems = append(elems, elem)
			ends = append(ends, offset+int(dec.InputOffset()))
		}
	}
	out := make([]policyStatement, 0, len(elems))
	for i, elem := range elems {
		st, err := parseStatement(elem)
		if err != nil {
			return nil, err
		}
		start := ends[i] - len(elem)
		for start > 0 && strings.IndexByte(" \t\r\n", document[start-1]) >= 0 {
			start--
		}
		st.start, st.end = positionAt(document, start), positionAt(document, ends[i])
		out = append(out, st)
	}
	return out, nil
}

func parseStatement(raw json.RawMessage) (policyStatement, error) {
	syntax := malformedPolicy("Syntax errors in policy.")
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return policyStatement{}, syntax
	}
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		switch k {
		case "Sid", "Effect", "Action", "NotAction", "Resource":
		case "Principal", "NotPrincipal":
			return policyStatement{}, malformedPolicy("Policy document should not specify a principal.")
		case "NotResource", "Condition":
			return policyStatement{}, fmt.Errorf("squall: the stand-in does not model a statement's %s", k)
		default:
			return policyStatement{}, syntax
		}
	}
	var st policyStatement
	var effect string
	switch raw, ok := fields["Effect"]; {
	case !ok:
		return policyStatement{}, malformedPolicy("Missing required field Effect")
	case json.Unmarshal(raw, &effect) != nil || (effect != "Allow" && effect != "Deny"):
		return policyStatement{}, syntax
	}
	st.deny = effect == "Deny"
	actions, hasAction := fields["Action"]
	notActions, hasNotAction := fields["NotAction"]
	switch {
	case !hasAction && !hasNotAction:
		return policyStatement{}, malformedPolicy("Missing required field Action")
	case hasAction && hasNotAction:
		return policyStatement{}, syntax
	case hasNotAction:
		actions, st.notAction = notActions, true
	}
	list, ok := stringOrList(actions)
	if !ok {
		return policyStatement{}, syntax
	}
	for _, a := range list {
		if service, _, ok := strings.Cut(a, ":"); a != "*" && (!ok || service == "") {
			return policyStatement{}, malformedPolicy("Actions/Conditions must be prefaced by a vendor, e.g., iam, sdb, ec2, etc.")
		}
		st.actions = append(st.actions, strings.ToLower(a))
	}
	resources, ok := fields["Resource"]
	if !ok {
		return policyStatement{}, malformedPolicy("Missing required field Resource")
	}
	list, ok = stringOrList(resources)
	if !ok {
		return policyStatement{}, syntax
	}
	if slices.ContainsFunc(list, func(r string) bool { return r != "*" }) {
		return policyStatement{}, errors.New(`squall: the stand-in simulates only the resource "*", so a statement's Resource must be "*"`)
	}
	return st, nil
}

// stringOrList reads a policy element written as one string or a list of them.
func stringOrList(raw json.RawMessage) ([]string, bool) {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}, true
	}
	var many []string
	return many, json.Unmarshal(raw, &many) == nil
}

// positionAt returns the line and column, both counted from 1, of offset in
// document.
func positionAt(document string, offset int) positionXML {
	before := document[:offset]
	lineStart := strings.LastIndexByte(before, '\n') + 1
	return positionXML{Line: strings.Count(before, "\n") + 1, Column: utf8.RuneCountInString(before[lineStart:]) + 1}
}

// wildcardMatch reports whether pattern, with IAM's * and ? wildcards,
// matches s.
func wildcardMatch(pattern, s string) bool {
	p, i := 0, 0
	star, mark := -1, 0
	for i < len(s) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, i
			p++
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == s[i]):
			p++
			i++
		case star >= 0:
			p = star + 1
			mark++
			i = mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
