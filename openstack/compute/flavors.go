package compute

import (
	"cmp"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	osapi "github.com/parallelworks/squall/internal/openstack"
)

var flavorParams = []string{"minDisk", "minRam", "is_public", "sort_key", "sort_dir", "limit", "marker"}

// flavorSortKeys compare flavors by the sort_key Nova names.
var flavorSortKeys = map[string]func(a, b Flavor) int{
	"flavorid":  func(a, b Flavor) int { return strings.Compare(a.ID, b.ID) },
	"name":      func(a, b Flavor) int { return strings.Compare(a.Name, b.Name) },
	"memory_mb": func(a, b Flavor) int { return cmp.Compare(a.RAM, b.RAM) },
	"vcpus":     func(a, b Flavor) int { return cmp.Compare(a.VCPUs, b.VCPUs) },
	"root_gb":   func(a, b Flavor) int { return cmp.Compare(a.Disk, b.Disk) },
}

func (s *Server) renderFlavor(c *call, f Flavor, detail bool) map[string]any {
	out := map[string]any{"id": f.ID, "name": f.Name, "links": s.links(c.r, "flavors", f.ID)}
	if c.minor >= 55 {
		out["description"] = nullString(f.Description)
	}
	if !detail {
		return out
	}
	var swap any = ""
	if f.Swap > 0 || c.minor >= 75 {
		swap = f.Swap
	}
	out["ram"], out["disk"], out["vcpus"], out["swap"] = f.RAM, f.Disk, f.VCPUs, swap
	out["OS-FLV-EXT-DATA:ephemeral"], out["OS-FLV-DISABLED:disabled"] = f.Ephemeral, false
	out["os-flavor-access:is_public"], out["rxtx_factor"] = f.IsPublic, 1.0
	if c.minor >= 61 {
		out["extra_specs"] = nonNilMap(f.ExtraSpecs)
	}
	return out
}

func (s *Server) getFlavor(c *call) (int, any, *apiError) {
	id := c.r.PathValue("id")
	f, ok := s.flavors[id]
	if !ok {
		return 0, nil, notFound("Flavor %s could not be found.", id)
	}
	return http.StatusOK, map[string]any{"flavor": s.renderFlavor(c, f, true)}, nil
}

func (s *Server) listFlavors(c *call) (int, any, *apiError) {
	q := c.r.URL.Query()
	for name := range q {
		if !slices.Contains(flavorParams, name) {
			return 0, nil, badRequest("squall: the %s parameter is not supported", name)
		}
	}
	page, err := osapi.ParsePage(q, maxLimit)
	if err != nil {
		return 0, nil, badRequest("%v", err)
	}
	minimum := map[string]int{}
	for _, p := range []string{"minDisk", "minRam"} {
		if v := q.Get(p); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return 0, nil, badRequest("Invalid %s filter [%s]", p, v)
			}
			minimum[p] = n
		}
	}
	var public *bool
	switch v := strings.ToLower(q.Get("is_public")); v {
	case "", "t", "true", "yes", "1", "on", "y":
		public = new(true)
	case "f", "false", "no", "0", "off", "n":
		public = new(false)
	case "none":
	default:
		return 0, nil, badRequest("Invalid is_public filter [%s]", q.Get("is_public"))
	}
	key := cmp.Or(q.Get("sort_key"), "flavorid")
	compare, ok := flavorSortKeys[key]
	if !ok {
		return 0, nil, badRequest("Invalid input received: Invalid sort_key %s", key)
	}
	dir := cmp.Or(q.Get("sort_dir"), "asc")
	if dir != "asc" && dir != "desc" {
		return 0, nil, badRequest("Invalid input received: Unknown sort direction, must be 'desc' or 'asc'")
	}

	var flavors []Flavor
	for _, f := range s.flavors {
		if f.Disk >= minimum["minDisk"] && f.RAM >= minimum["minRam"] && (public == nil || f.IsPublic == *public) {
			flavors = append(flavors, f)
		}
	}
	slices.SortFunc(flavors, func(a, b Flavor) int {
		c := cmp.Or(compare(a, b), strings.Compare(a.ID, b.ID))
		if dir == "desc" {
			return -c
		}
		return c
	})
	cut, full, found := osapi.Cut(flavors, func(f Flavor) string { return f.ID }, page)
	if !found {
		return 0, nil, badRequest("Marker %s could not be found.", page.Marker)
	}
	detail := strings.HasSuffix(c.r.URL.Path, "/detail")
	out := make([]map[string]any, 0, len(cut))
	for _, f := range cut {
		out = append(out, s.renderFlavor(c, f, detail))
	}
	body := map[string]any{"flavors": out}
	if full {
		body["flavors_links"] = osapi.NextLink(c.r, cut[len(cut)-1].ID)
	}
	return http.StatusOK, body, nil
}

// Flavors returns every flavor, ordered by ID.
func (s *Server) Flavors() []Flavor {
	out := make([]Flavor, 0, len(s.flavors))
	for _, id := range slices.Sorted(maps.Keys(s.flavors)) {
		f := s.flavors[id]
		f.ExtraSpecs = maps.Clone(f.ExtraSpecs)
		out = append(out, f)
	}
	return out
}
