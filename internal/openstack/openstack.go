// Package openstack holds what the OpenStack stand-ins share: resource IDs,
// strict request bodies and pages of a list.
package openstack

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
)

// MaxBody is the largest request body a stand-in reads.
const MaxBody = 1 << 20

// UUID returns the n-th ID of kind in the UUID form Nova and Neutron use.
// service keeps the IDs of different stand-ins apart.
func UUID(service, kind uint16, n uint64) string {
	return fmt.Sprintf("%04x%04x-%04x-4000-8000-%012x", 0x5c0a, service, kind, n)
}

// Addr4 is the IPv4 address n.
func Addr4(n uint32) netip.Addr {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], n)
	return netip.AddrFrom4(b)
}

// MAC returns the n-th MAC address with OpenStack's fa:16:3e prefix.
func MAC(n uint32) string {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], n)
	return fmt.Sprintf("fa:16:3e:%02x:%02x:%02x", b[1], b[2], b[3])
}

// HexID returns the n-th ID of kind in the 32 hex digit form Keystone uses.
func HexID(kind uint16, n uint64) string {
	return fmt.Sprintf("5c0a%04x%08x%016x", kind, 0, n)
}

// Object reads a request body that must be a JSON object, keyed by its fields.
func Object(r *http.Request) (map[string]json.RawMessage, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxBody+1))
	if err != nil {
		return nil, fmt.Errorf("reading the request body: %w", err)
	}
	if len(body) > MaxBody {
		return nil, errors.New("the request body is too large")
	}
	return Fields(body)
}

// Fields reads data, which must be a JSON object, keyed by its fields.
func Fields(data []byte) (map[string]json.RawMessage, error) {
	var out map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("the body is not a JSON object: %w", err)
	}
	if out == nil {
		return nil, errors.New("the body is not a JSON object")
	}
	if dec.More() {
		return nil, errors.New("the body holds more than one JSON value")
	}
	return out, nil
}

// Unknown returns, sorted, the fields that allowed does not name.
func Unknown(fields map[string]json.RawMessage, allowed ...string) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains(allowed, k) {
			out = append(out, k)
		}
	}
	return out
}

// Into decodes the fields of an object into v, refusing a field v has no
// place for.
func Into(fields map[string]json.RawMessage, v any) error {
	b, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// Page is the part of a sorted list a request asks for with limit and marker.
type Page struct {
	// Limit is the most items a page holds, or 0 for all.
	Limit int
	// Marker is the ID of the item the page starts after, or "".
	Marker string
}

// ParsePage reads limit and marker from q. A limit above max is cut to max,
// as the APIs do; max 0 means no maximum.
func ParsePage(q url.Values, maxLimit int) (Page, error) {
	p := Page{Marker: q.Get("marker")}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return Page{}, fmt.Errorf("limit must be a non-negative integer, not %q", v)
		}
		p.Limit = n
	}
	if maxLimit > 0 && (p.Limit == 0 || p.Limit > maxLimit) {
		p.Limit = maxLimit
	}
	return p, nil
}

// Cut returns the items of p, and whether the page is full, which is when
// the APIs link to a next page. found is false when the marker names no item.
func Cut[T any](items []T, id func(T) string, p Page) (page []T, full, found bool) {
	if p.Marker != "" {
		i := slices.IndexFunc(items, func(t T) bool { return id(t) == p.Marker })
		if i < 0 {
			return nil, false, false
		}
		items = items[i+1:]
	}
	if p.Limit > 0 && len(items) >= p.Limit {
		return items[:p.Limit], true, true
	}
	return items, false, true
}

// Link is a link in a list response.
type Link struct {
	Href string `json:"href"`
	Rel  string `json:"rel"`
}

// NextLink returns the link to the page after marker, as the absolute URL the
// clients follow: r's URL with marker set.
func NextLink(r *http.Request, marker string) []Link {
	q := r.URL.Query()
	q.Set("marker", marker)
	u := url.URL{Scheme: Scheme(r), Host: r.Host, Path: r.URL.Path, RawQuery: q.Encode()}
	return []Link{{Href: u.String(), Rel: "next"}}
}

// Scheme is the scheme r came in on.
func Scheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

// Origin is the scheme and host r was sent to.
func Origin(r *http.Request) string {
	return Scheme(r) + "://" + r.Host
}

// WriteJSON answers with body as JSON.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		panic("squall: encoding a response: " + err.Error())
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// Once the status is sent, a client that went away is all a write error can mean.
	_, _ = w.Write(b)
}
