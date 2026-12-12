package oci

import (
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/parallelworks/squall/access"
)

// Tag limits per resource, as OCI documents them.
const (
	MaxFreeformTags = 10
	MaxDefinedTags  = 64
	maxTagKey       = 100
	maxTagValue     = 256
)

// TagNamespaces says whether a defined tag exists: a key in a namespace that
// is not retired.
type TagNamespaces interface {
	DefinedTagExists(namespace, key string) bool
}

// CheckTags checks a resource's tags against OCI's limits and, when ns is
// not nil, that its defined tags exist and that policy lets the caller use
// them, as TAG_NAMESPACE_USE grants. A defined tag that does not exist or
// may not be used answers 400 RelatedResourceNotAuthorizedOrNotFound, as OCI
// answers.
func CheckTags(freeform map[string]string, defined DefinedTags, ns TagNamespaces, policy *access.Policy, method, resource string) *Error {
	if len(freeform) > MaxFreeformTags {
		return InvalidParameter("A resource can have at most %d freeform tags.", MaxFreeformTags)
	}
	for k, v := range freeform {
		if k == "" || utf8.RuneCountInString(k) > maxTagKey || utf8.RuneCountInString(v) > maxTagValue {
			return InvalidParameter("The freeform tag %q must have a key of 1 to %d characters and a value of at most %d.", k, maxTagKey, maxTagValue)
		}
	}
	count := 0
	for nsName, kv := range defined {
		for k, v := range kv {
			count++
			s, ok := v.(string)
			if !ok || utf8.RuneCountInString(s) > maxTagValue {
				return InvalidParameter("The defined tag %s.%s must have a string value of at most %d characters.", nsName, k, maxTagValue)
			}
		}
	}
	if count > MaxDefinedTags {
		return InvalidParameter("A resource can have at most %d defined tags.", MaxDefinedTags)
	}
	if count == 0 {
		return nil
	}
	var refused []string
	denied := policy.Check(access.Call{Method: method, Resource: resource, Needs: []string{"TAG_NAMESPACE_USE"}}) != nil
	for _, nsName := range slices.Sorted(maps.Keys(defined)) {
		for _, k := range slices.Sorted(maps.Keys(defined[nsName])) {
			if denied || (ns != nil && !ns.DefinedTagExists(nsName, k)) {
				refused = append(refused, "'"+nsName+"."+k+"'")
			}
		}
	}
	if refused != nil {
		return RelatedNotFound("The following tag namespaces / keys are not authorized or not found: %s", strings.Join(refused, ", "))
	}
	return nil
}
