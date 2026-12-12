package sagemaker

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

const (
	defaultPageSize = 10
	maxPageSize     = 100
)

var sortOrders = []string{"Ascending", "Descending"}

// sortKey orders a list: by S, then N, then the sequence number that breaks
// ties between resources made at the same instant.
type sortKey struct {
	S   string `json:"s,omitempty"`
	N   int64  `json:"n,omitempty"`
	Seq uint64 `json:"q"`
}

func (k sortKey) compare(o sortKey) int {
	return cmp.Or(strings.Compare(k.S, o.S), cmp.Compare(k.N, o.N), cmp.Compare(k.Seq, o.Seq))
}

func timeKey(t time.Time, seq uint64) sortKey { return sortKey{N: t.UnixNano(), Seq: seq} }

// paging is a list call's MaxResults, NextToken and SortOrder, checked.
type paging struct {
	limit      int
	after      *sortKey
	descending bool
}

type pageInput struct {
	MaxResults *int32
	NextToken  *string
	SortOrder  *string
}

// pagingOf checks a list call's paging members, adding any violation to v.
// A list's SortOrder is ascending unless defaultOrder says otherwise.
func pagingOf(v *violations, in pageInput, defaultOrder string) (paging, *apiError) {
	v.between(in.MaxResults, "maxResults", 1, maxPageSize)
	v.str(in.NextToken, "nextToken", tokenFormat, false)
	v.enum(in.SortOrder, "sortOrder", sortOrders, false)
	p := paging{limit: defaultPageSize, descending: cmp.Or(deref(in.SortOrder), defaultOrder) == "Descending"}
	if in.MaxResults != nil {
		p.limit = int(*in.MaxResults)
	}
	if token := deref(in.NextToken); token != "" && len(*v) == 0 {
		raw, err := base64.RawURLEncoding.DecodeString(token)
		var k sortKey
		if err != nil || json.Unmarshal(raw, &k) != nil {
			return p, validationError("Invalid pagination token %s", token)
		}
		p.after = &k
	}
	return p, nil
}

// paginate orders items by key and returns the page after p's token, and
// the token of the page after it, empty for the last page.
func paginate[T any](items []T, key func(T) sortKey, p paging) ([]T, *string) {
	order := func(a, b T) int {
		c := key(a).compare(key(b))
		if p.descending {
			return -c
		}
		return c
	}
	slices.SortFunc(items, order)
	start := 0
	if p.after != nil {
		start = len(items)
		for i, item := range items {
			c := key(item).compare(*p.after)
			if p.descending {
				c = -c
			}
			if c > 0 {
				start = i
				break
			}
		}
	}
	end := min(start+p.limit, len(items))
	page := items[start:end]
	if end == len(items) {
		return page, nil
	}
	raw, _ := json.Marshal(key(items[end-1]))
	return page, new(base64.RawURLEncoding.EncodeToString(raw))
}

// timeRange is a list call's CreationTime or LastModifiedTime bounds.
type timeRange struct {
	after, before *epoch
}

// holds reports whether t is in the range. After is inclusive and before
// exclusive, as the API reference describes ListEndpoints' bounds.
func (r timeRange) holds(t time.Time) bool {
	if r.after != nil && t.Before(time.Time(*r.after)) {
		return false
	}
	return r.before == nil || t.Before(time.Time(*r.before))
}
