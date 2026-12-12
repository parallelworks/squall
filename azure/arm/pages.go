package arm

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// WithPageSize sets how many items a page of a list holds when the call
// sets no page size of its own: lists answer that many at a time, with a
// nextLink to the rest, as Azure pages them. The default, 0, answers every
// item on one page.
func WithPageSize(n int) Option {
	return func(s *Server) { s.pageSize = max(n, 0) }
}

// pageCodec turns a position in a list into the skip token a nextLink
// carries, in the query parameter param, and back.
type pageCodec struct {
	param string
	token func(pos string) string
	pos   func(token string) (string, bool)
}

// opaqueTokens are the skip tokens of ARM's lists, which name no resource a
// caller could read.
var opaqueTokens = pageCodec{
	param: "$skiptoken",
	token: func(pos string) string { return base64.RawURLEncoding.EncodeToString([]byte(pos)) },
	pos: func(token string) (string, bool) {
		b, err := base64.RawURLEncoding.DecodeString(token)
		return string(b), err == nil
	},
}

// page answers items, in list order, whose positions pos gives in ascending
// order: at most size of them after the position the call's skip token
// names, with a nextLink to the rest that repeats the call's other
// parameters. A size of 0 answers them all.
func page[T any](c *call, items []T, pos func(T) string, size int, codec pageCodec, render func(T) any) (*reply, *apiError) {
	if token := c.query(codec.param); token != "" {
		after, ok := codec.pos(token)
		if !ok {
			return nil, badRequest("The value '%s' of the %s query parameter is not valid.", token, codec.param)
		}
		i, _ := slices.BinarySearchFunc(items, after, func(it T, p string) int { return strings.Compare(pos(it), p) })
		for i < len(items) && pos(items[i]) <= after {
			i++
		}
		items = items[i:]
	}
	body := map[string]any{}
	if size > 0 && len(items) > size {
		q := c.r.URL.Query()
		q.Set(codec.param, codec.token(pos(items[size-1])))
		body["nextLink"] = c.base() + c.r.URL.EscapedPath() + "?" + q.Encode()
		items = items[:size]
	}
	value := make([]any, 0, len(items))
	for _, it := range items {
		value = append(value, render(it))
	}
	body["value"] = value
	return ok(encode(body)), nil
}

// pageResources answers resources in the order [Server.listed] gives them,
// by name and then ID, a page of [WithPageSize] at a time.
func (s *Server) pageResources(c *call, items []*resource, render func(*resource) any) (*reply, *apiError) {
	return page(c, items, func(res *resource) string { return key(res.name) + "\x00" + key(res.id) }, s.pageSize, opaqueTokens, render)
}

// pageByID answers resources ordered by their IDs' keys, as
// [Server.listedInSubscription] orders them, a page of [WithPageSize] at a time.
func (s *Server) pageByID(c *call, items []*resource, render func(*resource) any) (*reply, *apiError) {
	return page(c, items, func(res *resource) string { return key(res.id) }, s.pageSize, opaqueTokens, render)
}

// pageFixed answers items in the order given, a page of [WithPageSize] at a
// time, keyed by their place in the list, so it serves only lists that do not
// change while the server runs, such as those an option sets.
func pageFixed[T any](s *Server, c *call, items []T, render func(T) any) (*reply, *apiError) {
	type indexed struct {
		pos  string
		item T
	}
	all := make([]indexed, len(items))
	for i, it := range items {
		all[i] = indexed{fmt.Sprintf("%020d", i), it}
	}
	return page(c, all, func(it indexed) string { return it.pos }, s.pageSize, opaqueTokens, func(it indexed) any { return render(it.item) })
}

// maxPageSize returns the call's $maxpagesize, or the page size
// [WithPageSize] sets when it has none.
func (s *Server) maxPageSize(c *call) (int, *apiError) {
	v := c.query("$maxpagesize")
	if v == "" {
		return s.pageSize, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 0, newError(http.StatusBadRequest, "InvalidQueryParameterValue",
			"Value for one of the query parameters specified in the request URI is invalid. Query parameter: $maxpagesize, value: %s.", v)
	}
	return n, nil
}

// childTokens are the skip tokens of a storage account's containers, shares,
// queues and tables, /{account}/{name} as Azure writes them. A position is the
// child's name, a NUL, and a rank that orders a share's snapshots and the
// deleted children of one name after the live one; a token of such a child
// adds /{rank} to its name.
func childTokens(account string) pageCodec {
	prefix := "/" + account + "/"
	return pageCodec{
		param: "$skipToken",
		token: func(pos string) string {
			name, rank, _ := strings.Cut(pos, "\x00")
			if rank == liveRank {
				return prefix + name
			}
			return prefix + name + "/" + rank
		},
		pos: func(token string) (string, bool) {
			rest, ok := strings.CutPrefix(token, prefix)
			if !ok || rest == "" {
				return "", false
			}
			name, rank, ranked := strings.Cut(rest, "/")
			if !ranked {
				rank = liveRank
			}
			return key(name) + "\x00" + rank, true
		},
	}
}

// The ranks that order the entries of one name in a storage account's list:
// the live child, then a share's snapshots by time, then deleted children
// in the order they were deleted.
const (
	liveRank     = "0"
	snapshotRank = "1"
	deletedRank  = "2"
)
