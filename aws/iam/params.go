package iam

import (
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// params reads a call's query parameters and remembers which it read, so a
// parameter the server does not understand is rejected rather than ignored.
type params struct {
	action string
	values url.Values
	used   map[string]bool
}

func newParams(action string, values url.Values) *params {
	p := &params{action: action, values: values, used: map[string]bool{"Action": true, "Version": true}}
	for k := range values {
		if strings.HasPrefix(k, "X-Amz-") {
			p.used[k] = true
		}
	}
	return p
}

// get reads key, and whether the call sent it.
func (p *params) get(key string) (string, bool) {
	p.used[key] = true
	v := p.values[key]
	if len(v) == 0 {
		return "", false
	}
	return v[0], true
}

// read reads key as f, adding a violation when it breaks f's constraints, or
// when it is required and the call left it out.
func (p *params) read(v *violations, key string, f field, required bool) string {
	value, ok := p.get(key)
	if !ok {
		if required {
			v.add("Value null at '%s' failed to satisfy constraint: Member must not be null", f.name)
		}
		return ""
	}
	f.check(v, f.name, value)
	return value
}

// int reads key as an integer from lo to hi, named name in violations.
func (p *params) int(v *violations, key, name string, lo, hi int) (int, bool) {
	value, ok := p.get(key)
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(value)
	switch {
	case err != nil:
		v.add("Value '%s' at '%s' failed to satisfy constraint: Member must be an integer", value, name)
	case n < lo:
		v.add("Value '%d' at '%s' failed to satisfy constraint: Member must have value greater than or equal to %d", n, name, lo)
	case n > hi:
		v.add("Value '%d' at '%s' failed to satisfy constraint: Member must have value less than or equal to %d", n, name, hi)
	}
	return n, true
}

// indexes returns, in order, the N of every parameter named prefix.N or
// prefix.N.something.
func (p *params) indexes(prefix string) []string {
	seen := map[int]string{}
	for k := range p.values {
		rest, ok := strings.CutPrefix(k, prefix+".")
		if !ok {
			continue
		}
		n, _, _ := strings.Cut(rest, ".")
		if i, err := strconv.Atoi(n); err == nil {
			seen[i] = n
		}
	}
	out := make([]string, 0, len(seen))
	for _, i := range slices.Sorted(maps.Keys(seen)) {
		out = append(out, seen[i])
	}
	return out
}

// members returns the values of name.member.1, name.member.2 and so on, in
// order, and whether the call sent the list at all; the SDK sends an empty
// list as "name=".
func (p *params) members(name string) ([]string, bool) {
	_, sent := p.get(name)
	var out []string
	for _, n := range p.indexes(name + ".member") {
		v, _ := p.get(name + ".member." + n)
		out = append(out, v)
	}
	return out, sent || len(out) > 0
}

// tags reads Tags.member.N. Tag keys are unique without regard to case.
func (p *params) tags(v *violations) (map[string]string, *apiError) {
	p.get("Tags")
	idx := p.indexes("Tags.member")
	var tags map[string]string
	duplicate := false
	for i, n := range idx {
		key, hasKey := p.get("Tags.member." + n + ".Key")
		value, hasValue := p.get("Tags.member." + n + ".Value")
		switch {
		case !hasKey:
			v.add("Value null at 'tags.%d.member.key' failed to satisfy constraint: Member must not be null", i+1)
			continue
		case !hasValue:
			v.add("Value null at 'tags.%d.member.value' failed to satisfy constraint: Member must not be null", i+1)
			continue
		}
		if _, ok := tags[key]; ok {
			duplicate = true
		}
		if tags == nil {
			tags = map[string]string{}
		}
		tags[key] = value
	}
	if checkTags(v, tags, len(idx)) || duplicate {
		return tags, duplicateTags()
	}
	return tags, nil
}

// done rejects a parameter nothing read. Handlers call it once they have read
// their parameters and before they look at any state.
func (p *params) done() *apiError {
	for _, k := range slices.Sorted(maps.Keys(p.values)) {
		if !p.used[k] {
			return unsupported(p.action, k)
		}
	}
	return nil
}

// page reads MaxItems and Marker.
func (p *params) page(v *violations) (limit int, marker string) {
	limit = defaultItems
	if n, ok := p.int(v, "MaxItems", "maxItems", 1, maxItems); ok {
		limit = n
	}
	marker = p.read(v, "Marker", markerField, false)
	return limit, marker
}

// field is a string member's constraints, as the API reference states them.
type field struct {
	name     string
	min, max int
	pattern  string
	re       *regexp.Regexp
}

func newField(name string, minLen, maxLen int, pattern, re string) field {
	f := field{name: name, min: minLen, max: maxLen, pattern: pattern}
	if re != "" {
		f.re = regexp.MustCompile("^(?:" + re + ")$")
	}
	return f
}

func (f field) check(v *violations, at, value string) {
	n := utf8.RuneCountInString(value)
	if n < f.min {
		v.add("Value '%s' at '%s' failed to satisfy constraint: Member must have length greater than or equal to %d", value, at, f.min)
	}
	if f.max > 0 && n > f.max {
		v.add("Value '%s' at '%s' failed to satisfy constraint: Member must have length less than or equal to %d", value, at, f.max)
	}
	if f.re != nil && !f.re.MatchString(value) {
		v.add("Value '%s' at '%s' failed to satisfy constraint: Member must satisfy regular expression pattern: %s", value, at, f.pattern)
	}
}

const (
	maxTags  = 50
	maxItems = 1000
	// defaultItems is how many items a page holds when MaxItems is not set.
	defaultItems = 100
)

// The patterns are written as the API reference writes them, for messages,
// and as Go regular expressions.
var (
	roleNameField    = newField("roleName", 1, 64, `[\w+=,.@-]+`, `[\w+=,.@-]+`)
	pathField        = newField("path", 1, 512, "(\\u002F)|(\\u002F[\\u0021-\\u007E]+\\u002F)", `/|/[\x{21}-\x{7E}]+/`)
	pathPrefixField  = newField("pathPrefix", 1, 512, "\\u002F[\\u0021-\\u007F]*", `/[\x{21}-\x{7F}]*`)
	descriptionField = newField("description", 0, 1000, "[\\u0009\\u000A\\u000D\\u0020-\\u007E\\u00A1-\\u00FF]*", `[\x{09}\x{0A}\x{0D}\x{20}-\x{7E}\x{A1}-\x{FF}]*`)
	documentField    = newField("assumeRolePolicyDocument", 1, 131072, "[\\u0009\\u000A\\u000D\\u0020-\\u00FF]+", `[\x{09}\x{0A}\x{0D}\x{20}-\x{FF}]+`)
	markerField      = newField("marker", 1, 0, "[\\u0020-\\u00FF]+", `[\x{20}-\x{FF}]+`)
	tagKeyField      = newField("key", 1, 128, `[\p{L}\p{Z}\p{N}_.:/=+\-@]+`, `[\p{L}\p{Z}\p{N}_.:/=+\-@]+`)
	tagValueField    = newField("value", 0, 256, `[\p{L}\p{Z}\p{N}_.:/=+\-@]*`, `[\p{L}\p{Z}\p{N}_.:/=+\-@]*`)
	policyARNField   = newField("policyArn", 20, 2048, "", "")
	sourceARNField   = newField("policySourceArn", 20, 2048, "", "")
	actionNameField  = newField("actionNames", 3, 128, "", "")
)
