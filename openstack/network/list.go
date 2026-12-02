package network

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	osapi "github.com/parallelworks/squall/internal/openstack"
)

// listing is how one resource is listed.
type listing struct {
	// key is the resource's collection name, such as networks.
	key string
	// kind names the resource in errors, such as Network.
	kind string
	// filters are the fields a list may filter on.
	filters []string
}

// maxLen is the longest name, description or device field Neutron takes.
const maxLen = 255

var sortKeys = []string{"id", "name", "created_at", "updated_at"}

// list answers a list of items, already in id order, as l's collection.
func (s *Server) list(c *call, l listing, items []json.Marshaler, match func(json.Marshaler, map[string][]string) bool) (int, any, *apiError) {
	q := c.r.URL.Query()
	extra := map[string][]string{}
	var filters [][2]string
	for name, values := range q {
		switch {
		case name == "limit" || name == "marker" || name == "sort_key" || name == "sort_dir":
		case slices.Contains(l.filters, name):
			for _, v := range values {
				filters = append(filters, [2]string{name, v})
			}
		case match != nil && name == "fixed_ips":
			for _, v := range values {
				k, val, _ := strings.Cut(v, "=")
				if k != "ip_address" && k != "ip_address_substr" && k != "subnet_id" {
					return 0, nil, badRequest("%s is invalid attribute for filtering", "fixed_ips:"+k)
				}
				extra[k] = append(extra[k], val)
			}
		default:
			return 0, nil, badRequest("[%s] is invalid attribute for filtering", name)
		}
	}
	page, err := osapi.ParsePage(q, 0)
	if err != nil {
		return 0, nil, badRequest("%v", err)
	}
	if len(q["sort_key"]) > 1 || len(q["sort_dir"]) > len(q["sort_key"]) {
		return 0, nil, badRequest("squall: at most one sort_key, with at most one sort_dir, is supported")
	}
	sortKey, sortDir := q.Get("sort_key"), q.Get("sort_dir")
	if sortKey != "" && !slices.Contains(sortKeys, sortKey) {
		return 0, nil, badRequest("squall: sort_key %s is not supported", sortKey)
	}
	if sortDir != "" && sortDir != "asc" && sortDir != "desc" {
		return 0, nil, badRequest("Invalid input for operation: sort_dir must be asc or desc, not %q", sortDir)
	}

	var visible []map[string]any
	out := []map[string]any{}
	if s.allowed(c, l.key) == nil {
		for _, item := range items {
			m := fields(item)
			visible = append(visible, m)
			ok, err := matches(m, filters)
			if err != nil {
				return 0, nil, err
			}
			if ok && (match == nil || len(extra) == 0 || match(item, extra)) {
				out = append(out, m)
			}
		}
	}
	key := cmp.Or(sortKey, "id")
	compare := func(a, b map[string]any) int {
		c := cmp.Or(strings.Compare(str(a[key]), str(b[key])), strings.Compare(str(a["id"]), str(b["id"])))
		if sortDir == "desc" {
			return -c
		}
		return c
	}
	if key != "id" || sortDir == "desc" {
		slices.SortStableFunc(out, compare)
	}
	if page.Marker != "" {
		i := slices.IndexFunc(visible, func(m map[string]any) bool { return str(m["id"]) == page.Marker })
		if i < 0 {
			return 0, nil, notFound(l.kind, page.Marker)
		}
		j := slices.IndexFunc(out, func(m map[string]any) bool { return compare(m, visible[i]) > 0 })
		if j < 0 {
			j = len(out)
		}
		out, page.Marker = out[j:], ""
	}
	cut, full, _ := osapi.Cut(out, func(m map[string]any) string { return str(m["id"]) }, page)
	body := map[string]any{l.key: cut}
	if full {
		body[l.key+"_links"] = osapi.NextLink(c.r, str(cut[len(cut)-1]["id"]))
	}
	return http.StatusOK, body, nil
}

// fields returns item in its JSON shape, keyed by field.
func fields(item json.Marshaler) map[string]any {
	b, err := item.MarshalJSON()
	if err != nil {
		panic("squall: encoding a resource: " + err.Error())
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		panic("squall: decoding a resource: " + err.Error())
	}
	return m
}

// matches reports whether m holds, for each filtered field, one of the values
// asked for.
func matches(m map[string]any, filters [][2]string) (bool, *apiError) {
	byField := map[string]bool{}
	for _, f := range filters {
		name, want := f[0], f[1]
		if _, seen := byField[name]; !seen {
			byField[name] = false
		}
		switch v := m[name].(type) {
		case bool:
			b, ok := parseBool(want)
			if !ok {
				return false, invalidInput("'%s' cannot be converted to boolean", want)
			}
			byField[name] = byField[name] || b == v
		default:
			byField[name] = byField[name] || str(v) == want
		}
	}
	for _, ok := range byField {
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func parseBool(s string) (bool, bool) {
	switch strings.ToLower(s) {
	case "true", "1", "t", "yes", "y", "on":
		return true, true
	case "false", "0", "f", "no", "n", "off":
		return false, true
	}
	return false, false
}

func str(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case json.Number:
		return v.String()
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// body reads a request's {"<key>": {...}} with only allowed attributes.
func body(r *http.Request, key string, allowed ...string) (map[string]json.RawMessage, *apiError) {
	fields, err := osapi.Object(r)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	if _, ok := fields[key+"s"]; ok {
		return nil, badRequest("squall: bulk %ss are not supported", key)
	}
	raw, ok := fields[key]
	if !ok || len(fields) != 1 {
		return nil, badRequest("Unable to find '%s' in request body", key)
	}
	attrs, err := osapi.Fields(raw)
	if err != nil {
		return nil, badRequest("%v", err)
	}
	if unknown := osapi.Unknown(attrs, allowed...); unknown != nil {
		return nil, badRequest("Unrecognized attribute(s) '%s'", strings.Join(unknown, ", "))
	}
	return attrs, nil
}

// decode reads attrs into v, a struct of the attributes' types.
func decode(attrs map[string]json.RawMessage, v any) *apiError {
	if err := osapi.Into(attrs, v); err != nil {
		if te, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
			return badRequest("Invalid input for %s. Reason: '%s' is not a valid %s.", te.Field, strings.Trim(string(attrs[te.Field]), `"`), te.Type)
		}
		return badRequest("%v", err)
	}
	return nil
}

func checkLen(attr, v string) *apiError {
	if len(v) > maxLen {
		return badRequest("Invalid input for %s. Reason: '%s' exceeds maximum length of %d.", attr, v, maxLen)
	}
	return nil
}
