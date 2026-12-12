package oci

import (
	"maps"
	"net/url"
	"slices"
	"strconv"
)

// CheckQuery refuses a query parameter that allowed does not name, or one
// given more than once.
func CheckQuery(q url.Values, allowed ...string) *Error {
	for _, k := range slices.Sorted(maps.Keys(q)) {
		if !slices.Contains(allowed, k) {
			return InvalidParameter("squall: the query parameter %s is not supported.", k)
		}
		if len(q[k]) > 1 {
			return InvalidParameter("The query parameter %s is given more than once.", k)
		}
	}
	return nil
}

// Required returns the query parameter name, refusing a request without it.
func Required(q url.Values, name string) (string, *Error) {
	v := q.Get(name)
	if v == "" {
		return "", MissingParameter(name)
	}
	return v, nil
}

// Bool reads the optional boolean query parameter name.
func Bool(q url.Values, name string) (value, set bool, err *Error) {
	v := q.Get(name)
	if v == "" {
		return false, false, nil
	}
	b, perr := strconv.ParseBool(v)
	if perr != nil {
		return false, false, InvalidParameter("%s must be true or false, not %q.", name, v)
	}
	return b, true, nil
}

// OneOf checks that the query parameter name, when given, is one of values.
func OneOf(q url.Values, name string, values ...string) *Error {
	if v := q.Get(name); v != "" && !slices.Contains(values, v) {
		return InvalidParameter("Invalid %s %q; it must be one of %v.", name, v, values)
	}
	return nil
}
