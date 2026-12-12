package arm

import (
	"bytes"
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
// out; a tag is set whether or not the request has tags.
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
	var doc map[string]any
	if err := dec.Decode(&doc); err == nil && doc != nil {
		for _, m := range fields {
			setField(doc, strings.Split(m.Field, "."), m.Value)
		}
		r.Body = io.NopCloser(bytes.NewReader(encode(doc)))
	}
	return nil
}

// setField sets the field path names in m to v, matching keys without regard
// to case, when the field's parent object is there; under tags it makes the
// tags object.
func setField(m map[string]any, path []string, v any) {
	for i, name := range path {
		k := name
		for existing := range m {
			if strings.EqualFold(existing, name) {
				k = existing
			}
		}
		if i == len(path)-1 {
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
