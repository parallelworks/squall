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

// page returns up to limit of items, which are sorted by key, from the one
// token names, and the token of the next page, "" after the last. A token is
// the key of the first item of its page, so a page starts in the right place
// whatever was added or removed since the token was made.
func page[T any](items []T, key func(T) string, name, token string, limit int) ([]T, string, *apiError) {
	start := 0
	if token != "" {
		k, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || len(k) == 0 {
			return nil, "", badRequest("Invalid %s: %s", name, token)
		}
		start, _ = slices.BinarySearchFunc(items, string(k), func(item T, k string) int { return strings.Compare(key(item), k) })
	}
	end := min(start+limit, len(items))
	if end == len(items) {
		return items[start:end], "", nil
	}
	return items[start:end], base64.RawURLEncoding.EncodeToString([]byte(key(items[end]))), nil
}
