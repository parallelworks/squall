package arm

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
)

const (
	tagsSuffix = "/providers/Microsoft.Resources/tags/default"
	maxTags    = 50
)

func (s *Server) registerTagRoutes() {
	for _, scope := range []string{rg, rg + "/providers/{ns}/{type}/{name}", rg + "/providers/{ns}/{type}/{name}/{childType}/{child}"} {
		s.add("GET", scope+tagsSuffix, "Microsoft.Resources/tags/read", false, s.getTags)
		s.add("PATCH", scope+tagsSuffix, "Microsoft.Resources/tags/write", false, s.updateTags)
	}
}

// tagScope returns the scope a tags call names, as the caller spelled it.
func tagScope(c *call) string {
	// The route ends in the four segments of tagsSuffix, which it matched without regard to case.
	segs := strings.Split(strings.Trim(c.r.URL.Path, "/"), "/")
	return "/" + strings.Join(segs[:len(segs)-4], "/")
}

// scopeNotFound fails a tags call whose resource scope does not exist.
func scopeNotFound(c *call) *apiError {
	typ, name := c.val("ns")+"/"+c.val("type"), c.val("name")
	if c.val("child") != "" {
		typ, name = typ+"/"+c.val("childType"), name+"/"+c.val("child")
	}
	return resourceNotFound(typ, name, c.val("rg"))
}

func tagsResource(scope string, tags map[string]string) *reply {
	if tags == nil {
		tags = map[string]string{}
	}
	return ok200(map[string]any{
		"id": scope + tagsSuffix, "name": "default", "type": "Microsoft.Resources/tags",
		"properties": map[string]any{"tags": tags},
	})
}

// getTags answers the tags of the group or resource the call's scope names,
// which must exist.
func (s *Server) getTags(c *call) (*reply, *apiError) {
	scope := tagScope(c)
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.groups[groupKey(c)]
	if !ok {
		return nil, groupNotFound(c.val("rg"))
	}
	tags := g.tags
	if c.val("ns") != "" {
		res := s.read(scope)
		if res == nil || !res.kind.located {
			return nil, scopeNotFound(c)
		}
		tags = res.tags
	}
	return tagsResource(scope, tags), nil
}

// updateTags merges, replaces or deletes the tags of the group or resource
// the call's scope names, as Tags - Update At Scope does.
func (s *Server) updateTags(c *call) (*reply, *apiError) {
	body, err := readObject(c.r)
	if err != nil {
		return nil, err
	}
	if err := checkMembers(body, "TagsPatchResource", "", "operation", "properties"); err != nil {
		return nil, err
	}
	op := str(body, "operation")
	if !slices.ContainsFunc([]string{"Merge", "Replace", "Delete"}, func(o string) bool { return strings.EqualFold(o, op) }) {
		return nil, invalidContent("operation", fmt.Errorf("expected Merge, Replace or Delete, not %s", encode(body["operation"])))
	}
	props, err := object(body, "properties")
	if err != nil {
		return nil, err
	}
	if err := checkMembers(props, "Tags", "properties", "tags"); err != nil {
		return nil, err
	}
	given, err := tagsOf(props)
	if err != nil {
		return nil, err
	}
	for name := range given {
		if other := matchKey(given, name); other != name {
			return nil, unsupported("tags %q and %q differ only in case", other, name)
		}
	}
	scope := tagScope(c)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.writableGroup(c); err != nil {
		return nil, err
	}
	g := s.groups[groupKey(c)]
	current := g.tags
	var res *resource
	if c.val("ns") != "" {
		if res = s.resources[key(scope)]; res == nil || !res.kind.located {
			return nil, scopeNotFound(c)
		}
		if res, err = s.claim(scope, updateVerb(res.kind)); err != nil {
			return nil, err
		}
		if res == nil {
			return nil, scopeNotFound(c)
		}
		current = res.tags
	}
	tags := patchedTags(current, given, op)
	if len(tags) > maxTags {
		return nil, newError(http.StatusBadRequest, "InvalidTags",
			"Too many tags specified. Requested tag count - '%d'. Maximum number of tags allowed - '%d'.", len(tags), maxTags)
	}
	if res == nil {
		g.tags = tags
	} else {
		res.tags = tags
		s.touch(res)
		res.modified = s.now()
	}
	return tagsResource(scope, tags), nil
}

// updateVerb names an update of a resource of kind k as Compute names it when
// refusing one, or "" for other kinds.
func updateVerb(k *kind) string {
	switch k {
	case vmKind:
		return "Update VM"
	case vmssKind:
		return "Update VM Scale Set"
	}
	return ""
}

// patchedTags returns current with given merged into it, given in its place,
// or given deleted from it, as op says. Names match without regard to case,
// and a merged name already there keeps the spelling it has. A name given
// with a value deletes its tag only when the tag has that value.
func patchedTags(current, given map[string]string, op string) map[string]string {
	if strings.EqualFold(op, "Replace") {
		return maps.Clone(given)
	}
	tags := maps.Clone(current)
	if tags == nil {
		tags = map[string]string{}
	}
	for name, value := range given {
		have := cmp.Or(matchKey(tags, name), name)
		if strings.EqualFold(op, "Merge") {
			tags[have] = value
		} else if v, ok := tags[have]; ok && (value == "" || v == value) {
			delete(tags, have)
		}
	}
	return tags
}
