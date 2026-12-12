package arm

import "strings"

const tagsSuffix = "/providers/Microsoft.Resources/tags/default"

func (s *Server) registerTagRoutes() {
	const action = "Microsoft.Resources/tags/read"
	s.add("GET", rg+tagsSuffix, action, false, s.getTags)
	s.add("GET", rg+"/providers/{ns}/{type}/{name}"+tagsSuffix, action, false, s.getTags)
	s.add("GET", rg+"/providers/{ns}/{type}/{name}/{childType}/{child}"+tagsSuffix, action, false, s.getTags)
}

// getTags answers the tags of the group or resource the call's scope names,
// which must exist.
func (s *Server) getTags(c *call) (*reply, *apiError) {
	// The route ends in the four segments of tagsSuffix, which it matched without regard to case.
	segs := strings.Split(strings.Trim(c.r.URL.Path, "/"), "/")
	scope := "/" + strings.Join(segs[:len(segs)-4], "/")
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
			typ, name := c.val("ns")+"/"+c.val("type"), c.val("name")
			if c.val("child") != "" {
				typ, name = typ+"/"+c.val("childType"), name+"/"+c.val("child")
			}
			return nil, resourceNotFound(typ, name, c.val("rg"))
		}
		tags = res.tags
	}
	if tags == nil {
		tags = map[string]string{}
	}
	return ok200(map[string]any{
		"id": scope + tagsSuffix, "name": "default", "type": "Microsoft.Resources/tags",
		"properties": map[string]any{"tags": tags},
	}), nil
}
