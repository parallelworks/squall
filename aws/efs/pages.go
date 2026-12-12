package efs

import (
	"encoding/base64"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const maxPage = 100

// pageSize reads the page size in the query parameter name, at most and by default maxPage.
func pageSize(q url.Values, name string) (int, *apiError) {
	if !q.Has(name) {
		return maxPage, nil
	}
	n, err := strconv.Atoi(q.Get(name))
	if err != nil || n < 1 {
		return 0, badRequest("%s must be a positive integer, not %q", name, q.Get(name))
	}
	return min(n, maxPage), nil
}

// pageStart reads the page token in the query parameter name: the key of
// the first item of its page, so a page starts in the right place whatever
// was added or removed since the token was made. It is "" for the first page.
func pageStart(q url.Values, name string) (string, *apiError) {
	token := q.Get(name)
	if token == "" {
		return "", nil
	}
	k, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(k) == 0 {
		return "", badRequest("Invalid %s: %s", name, token)
	}
	return string(k), nil
}

// page returns up to limit of items, which are sorted by key, from the
// first whose key is at least start, and the token of the next page, ""
// after the last.
func page[T any](items []T, key func(T) string, start string, limit int) ([]T, string) {
	from, _ := slices.BinarySearchFunc(items, start, func(item T, k string) int { return strings.Compare(key(item), k) })
	end := min(from+limit, len(items))
	if end == len(items) {
		return items[from:end], ""
	}
	return items[from:end], base64.RawURLEncoding.EncodeToString([]byte(key(items[end])))
}
