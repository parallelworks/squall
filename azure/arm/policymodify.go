package arm

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// PolicyModify stands for an Azure Policy assignment with the modify effect:
// it sets a field to a value in every create or update of a resource type,
// before the resource provider sees the request.
type PolicyModify struct {
	// ResourceType is the type it applies to, such as
	// Microsoft.Compute/galleries/images/versions.
	ResourceType string
	// Field is the property it sets, as a dot-separated path in the request
	// body, such as properties.safetyProfile.blockDeletionBeforeEndOfLife or
	// tags.costCenter.
	Field string
	// Value is the JSON value it sets the field to.
	Value any
}

// WithPolicyModify adds modify assignments, which change the body of each
// PUT or PATCH of their type that names the field's parent object, as
// Microsoft documents modify skipping a field whose parent the request leaves
// out. A tag is added to or replaced in the tags a PUT gives, and in those a
// PATCH gives, or the resource's own when the PATCH gives none, so the
// resource keeps its other tags.
func WithPolicyModify(assignments ...PolicyModify) Option {
	return func(s *Server) { s.modify = append(s.modify, assignments...) }
}

// applyModify rewrites the body of r, a write of the type the route rt
// writes, as the server's modify assignments for that type set it.
func (s *Server) applyModify(rt *route, r *http.Request) *apiError {
	if len(s.modify) == 0 || r.Method != http.MethodPut && r.Method != http.MethodPatch {
		return nil
	}
	typ, ok := strings.CutSuffix(rt.action, "/write")
	if !ok {
		return nil
	}
	var fields []PolicyModify
	for _, m := range s.modify {
		if strings.EqualFold(m.ResourceType, typ) {
			fields = append(fields, m)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		return badRequest("reading the request body: %v", err)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	// A body that is not a JSON object is left for the handler to reject.
	var doc map[string]any
	if dec.Decode(&doc) == nil && doc != nil {
		s.modifyDoc(r, doc, fields)
		r.Body = io.NopCloser(bytes.NewReader(encode(doc)))
	}
	return nil
}

// modifyDoc sets the fields of doc, the body of the write r, as the
// assignments set them.
func (s *Server) modifyDoc(r *http.Request, doc map[string]any, assignments []PolicyModify) {
	for _, m := range assignments {
		path := strings.Split(m.Field, ".")
		// A PATCH's tags replace the resource's, so one that sends none keeps them, with the assignment's added.
		if r.Method == http.MethodPatch && strings.EqualFold(path[0], "tags") {
			if k := matchKey(doc, "tags"); k == "" || doc[k] == nil {
				doc[cmp.Or(k, "tags")] = s.currentTags(r)
			}
		}
		setField(doc, path, m.Value)
	}
}

// currentTags returns the tags of the resource r writes, as a body gives them.
func (s *Server) currentTags(r *http.Request) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{}
	if res := s.resources[key("/"+strings.Trim(r.URL.Path, "/"))]; res != nil {
		for k, v := range res.tags {
			out[k] = v
		}
	}
	return out
}

// matchKey returns the key of m that is name without regard to case, the
// first in byte order when several are, or "" when none is.
func matchKey[V any](m map[string]V, name string) string {
	match := ""
	for k := range m {
		if strings.EqualFold(k, name) && (match == "" || k < match) {
			match = k
		}
	}
	return match
}

// setField sets the field path names in m to v, matching keys without regard
// to case, when the field's parent object is there; under tags it makes the
// tags object. The field replaces any other keys that differ from it only in
// case, as tag names do.
func setField(m map[string]any, path []string, v any) {
	for i, name := range path {
		k := cmp.Or(matchKey(m, name), name)
		if i == len(path)-1 {
			for other := range m {
				if other != k && strings.EqualFold(other, name) {
					delete(m, other)
				}
			}
			m[k] = v
			return
		}
		next, ok := m[k].(map[string]any)
		if !ok {
			if i != 0 || !strings.EqualFold(name, "tags") {
				return
			}
			next = map[string]any{}
			m[k] = next
		}
		m = next
	}
}
