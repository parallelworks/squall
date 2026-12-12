package oci

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Key places an item in a list: when it was made, its name and its OCID.
type Key struct {
	Time time.Time `json:"t"`
	Name string    `json:"n,omitempty"`
	ID   string    `json:"i"`
}

// Order is how a list is sorted.
type Order struct {
	// ByName sorts by name rather than by time created.
	ByName bool
	Desc   bool
}

// Compare orders a and b, ties broken by OCID.
func (o Order) Compare(a, b Key) int {
	var c int
	if o.ByName {
		c = strings.Compare(a.Name, b.Name)
	} else {
		c = a.Time.Compare(b.Time)
	}
	if o.Desc {
		c = -c
	}
	if c != 0 {
		return c
	}
	return strings.Compare(a.ID, b.ID)
}

// ParseOrder reads sortBy and sortOrder. sortBy is one of the values in by,
// each of which sorts by time unless named in names; the first is the
// default. Times sort newest first and names A to Z unless sortOrder says
// otherwise, as OCI sorts them.
func ParseOrder(q url.Values, by []string, names ...string) (Order, *Error) {
	sortBy := q.Get("sortBy")
	if sortBy == "" {
		sortBy = by[0]
	}
	if !slices.Contains(by, sortBy) {
		return Order{}, InvalidParameter("Invalid sortBy %q; it must be one of %v.", sortBy, by)
	}
	o := Order{ByName: slices.Contains(names, sortBy)}
	o.Desc = !o.ByName
	switch q.Get("sortOrder") {
	case "":
	case "ASC":
		o.Desc = false
	case "DESC":
		o.Desc = true
	default:
		return Order{}, InvalidParameter("Invalid sortOrder %q; it must be ASC or DESC.", q.Get("sortOrder"))
	}
	return o, nil
}

// Page is the part of a list a request asks for with limit and page.
type Page struct {
	Limit int
	after *Key
}

// ParsePage reads limit and page. A limit above maxLimit is cut to it, and
// no limit means maxLimit.
func ParsePage(q url.Values, maxLimit int) (Page, *Error) {
	p := Page{Limit: maxLimit}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return Page{}, InvalidParameter("limit must be a positive integer, not %q.", v)
		}
		p.Limit = min(n, maxLimit)
	}
	if v := q.Get("page"); v != "" {
		var k Key
		b, err := base64.RawURLEncoding.DecodeString(v)
		if err != nil || json.Unmarshal(b, &k) != nil || k.ID == "" {
			return Page{}, InvalidParameter("The page token %q is not valid.", v)
		}
		p.after = &k
	}
	return p, nil
}

// Paginate sorts items by o and returns those on page p, and the token of
// the page after it, or "" when there is none. A page starts after the last
// item of the one before, so items deleted in between move nothing.
func Paginate[T any](items []T, key func(T) Key, o Order, p Page) ([]T, string) {
	type keyed struct {
		k Key
		v T
	}
	all := make([]keyed, len(items))
	for i, v := range items {
		all[i] = keyed{key(v), v}
	}
	slices.SortFunc(all, func(a, b keyed) int { return o.Compare(a.k, b.k) })
	if p.after != nil {
		i, _ := slices.BinarySearchFunc(all, *p.after, func(t keyed, k Key) int {
			if o.Compare(t.k, k) <= 0 {
				return -1
			}
			return 1
		})
		all = all[i:]
	}
	next := ""
	if p.Limit > 0 && len(all) > p.Limit {
		all = all[:p.Limit]
		b, err := json.Marshal(all[len(all)-1].k)
		if err != nil {
			panic("squall: encoding a page token: " + err.Error())
		}
		next = base64.RawURLEncoding.EncodeToString(b)
	}
	out := make([]T, len(all))
	for i, kv := range all {
		out[i] = kv.v
	}
	return out, next
}
