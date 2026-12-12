package objectstorage_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/parallelworks/squall/access"
	"github.com/parallelworks/squall/oci/objectstorage"
)

const compartment = "ocid1.compartment.oc1..example"

type obj = map[string]any

type response struct {
	code   int
	header http.Header
	body   any
}

func (r response) obj() obj { o, _ := r.body.(obj); return o }

func (r response) errCode() string { s, _ := r.obj()["code"].(string); return s }

func send(tb testing.TB, s *objectstorage.Server, method, path string, body []byte, header ...string) response {
	tb.Helper()
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, r)
	out := response{code: rec.Code, header: rec.Header()}
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") && rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.body); err != nil {
			tb.Fatalf("%s %s: %v in %q", method, path, err, rec.Body)
		}
	} else {
		out.body = rec.Body.String()
	}
	return out
}

func jsonBody(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func must(tb testing.TB, r response, want int) response {
	tb.Helper()
	if r.code != want {
		tb.Fatalf("got %d %v, want %d", r.code, r.body, want)
	}
	return r
}

func bucket(tb testing.TB, s *objectstorage.Server, name string) {
	tb.Helper()
	must(tb, send(tb, s, http.MethodPost, "/n/squall/b", jsonBody(obj{"name": name, "compartmentId": compartment, "freeformTags": obj{"team": "s-1"}})), http.StatusOK)
}

func put(tb testing.TB, s *objectstorage.Server, b, name, data string) {
	tb.Helper()
	must(tb, send(tb, s, http.MethodPut, "/n/squall/b/"+b+"/o/"+name, []byte(data)), http.StatusOK)
}

func TestBucketsAreRefusedDeletionWhileTheyHoldAnything(t *testing.T) {
	s := objectstorage.New()
	bucket(t, s, "data")
	if r := send(t, s, http.MethodPost, "/n/squall/b", jsonBody(obj{"name": "data", "compartmentId": compartment})); r.code != http.StatusConflict || r.errCode() != "BucketAlreadyExists" {
		t.Fatalf("a second create = %d %v", r.code, r.body)
	}
	put(t, s, "data", "dir/a.txt", "a")
	if r := send(t, s, http.MethodDelete, "/n/squall/b/data", nil); r.code != http.StatusConflict || r.errCode() != "BucketNotEmpty" {
		t.Fatalf("delete with an object = %d %v", r.code, r.body)
	}
	must(t, send(t, s, http.MethodDelete, "/n/squall/b/data/o/dir/a.txt", nil), http.StatusNoContent)
	par := must(t, send(t, s, http.MethodPost, "/n/squall/b/data/p", jsonBody(obj{
		"name": "share", "accessType": "AnyObjectRead", "bucketListingAction": "ListObjects", "timeExpires": time.Now().Add(time.Hour).Format(time.RFC3339),
	})), http.StatusOK).obj()
	if !strings.HasPrefix(par["fullPath"].(string), "https://objectstorage.us-ashburn-1.oraclecloud.com/p/") {
		t.Errorf("par = %v", par)
	}
	if r := send(t, s, http.MethodDelete, "/n/squall/b/data", nil); r.code != http.StatusConflict || r.errCode() != "PreauthenticatedRequestStillExists" {
		t.Fatalf("delete with a PAR = %d %v", r.code, r.body)
	}
	must(t, send(t, s, http.MethodDelete, fmt.Sprint("/n/squall/b/data/p/", par["id"]), nil), http.StatusNoContent)
	must(t, send(t, s, http.MethodDelete, "/n/squall/b/data", nil), http.StatusNoContent)
	if r := send(t, s, http.MethodGet, "/n/squall/b/data", nil); r.code != http.StatusNotFound || r.errCode() != "BucketNotFound" {
		t.Errorf("get after delete = %d %v", r.code, r.body)
	}
}

func TestListObjectsWithPrefixesAndPages(t *testing.T) {
	s := objectstorage.New()
	bucket(t, s, "data")
	for _, name := range []string{"a/1", "a/2", "b", "c/x/1", "c/y", "d"} {
		put(t, s, "data", name, name)
	}
	r := must(t, send(t, s, http.MethodGet, "/n/squall/b/data/o?delimiter=/&limit=3", nil), http.StatusOK).obj()
	if fmt.Sprint(r["prefixes"]) != "[a/ c/]" || len(r["objects"].([]any)) != 1 || r["nextStartWith"] != "d" {
		t.Fatalf("first page = %v", r)
	}
	r = must(t, send(t, s, http.MethodGet, "/n/squall/b/data/o?delimiter=/&limit=3&start=d", nil), http.StatusOK).obj()
	if r["prefixes"] != nil || len(r["objects"].([]any)) != 1 || r["nextStartWith"] != nil {
		t.Fatalf("second page = %v", r)
	}
	r = must(t, send(t, s, http.MethodGet, "/n/squall/b/data/o?prefix=c/&fields=name,size,md5", nil), http.StatusOK).obj()
	objs := r["objects"].([]any)
	if len(objs) != 2 || objs[0].(obj)["size"] != 5.0 || objs[0].(obj)["md5"] == nil {
		t.Errorf("c/ = %v", r)
	}
	for q, want := range map[string]string{
		"startAfter=b&end=d":          "[c/x/1 c/y]",
		"start=c/x/1&delimiter=/":     "[d]",
		"start=a/2&startAfter=a/1":    "[a/2 b c/x/1 c/y d]",
		"prefix=a/&startAfter=a/2":    "[]",
		"prefix=c/&delimiter=/&end=e": "[c/y]",
	} {
		r := must(t, send(t, s, http.MethodGet, "/n/squall/b/data/o?"+q, nil), http.StatusOK).obj()
		var names []string
		for _, o := range r["objects"].([]any) {
			names = append(names, o.(obj)["name"].(string))
		}
		if got := fmt.Sprint(names); got != want {
			t.Errorf("?%s = %s %v, want %s", q, got, r["prefixes"], want)
		}
	}
	if r := send(t, s, http.MethodGet, "/n/squall/b/data/o?delimiter=-", nil); r.code != http.StatusBadRequest {
		t.Errorf("another delimiter = %d", r.code)
	}
}

func TestObjectsKeepTheirContentAndMetadata(t *testing.T) {
	s := objectstorage.New()
	bucket(t, s, "data")
	put := must(t, send(t, s, http.MethodPut, "/n/squall/b/data/o/k", []byte("hello"), "Content-Type", "text/plain", "opc-meta-owner", "alice"), http.StatusOK)
	if put.header.Get("opc-content-md5") != "XUFAKrxLKna5cZ2REBfFkg==" {
		t.Fatalf("put = %v", put.header)
	}
	got := must(t, send(t, s, http.MethodGet, "/n/squall/b/data/o/k", nil), http.StatusOK)
	if got.body != "hello" || got.header.Get("Content-Type") != "text/plain" || got.header.Get("opc-meta-owner") != "alice" || got.header.Get("Content-MD5") != "XUFAKrxLKna5cZ2REBfFkg==" {
		t.Fatalf("get = %v %v", got.body, got.header)
	}
	etag := got.header.Get("etag")
	if r := send(t, s, http.MethodPut, "/n/squall/b/data/o/k", []byte("x"), "If-None-Match", "*"); r.code != http.StatusPreconditionFailed || r.errCode() != "IfNoneMatchFailed" {
		t.Errorf("put over with If-None-Match = %d %v", r.code, r.body)
	}
	if r := send(t, s, http.MethodPut, "/n/squall/b/data/o/k", []byte("x"), "Content-MD5", "XUFAKrxLKna5cZ2REBfFkg=="); r.code != http.StatusBadRequest || r.errCode() != "UnmatchedContentMD5" {
		t.Errorf("a wrong Content-MD5 = %d %v", r.code, r.body)
	}
	must(t, send(t, s, http.MethodPut, "/n/squall/b/data/o/k", []byte("x"), "If-Match", etag), http.StatusOK)
	if r := send(t, s, http.MethodDelete, "/n/squall/b/data/o/k", nil, "If-Match", etag); r.code != http.StatusPreconditionFailed || r.errCode() != "IfMatchFailed" {
		t.Errorf("delete with a stale etag = %d %v", r.code, r.body)
	}
	if r := send(t, s, http.MethodHead, "/n/squall/b/data/o/k", nil); r.code != http.StatusOK || r.header.Get("Content-Length") != "1" || r.header.Get("Content-MD5") != "ndTkYSaMgDT1yFZOFVxnpg==" {
		t.Errorf("head = %d %v", r.code, r.header)
	}
	if r := send(t, s, http.MethodGet, "/n/squall/b/data/o/nope", nil); r.code != http.StatusNotFound || r.errCode() != "ObjectNotFound" {
		t.Errorf("get a missing object = %d %v", r.code, r.body)
	}
}

func TestDotSegmentsAreRefusedNotRedirected(t *testing.T) {
	s := objectstorage.New()
	bucket(t, s, "data")
	srv := httptest.NewServer(s)
	defer srv.Close()
	for _, tc := range []struct{ method, object string }{
		{http.MethodDelete, ".."},
		{http.MethodGet, ".."},
		{http.MethodDelete, "."},
		{http.MethodPut, "a/../b"},
		{http.MethodPut, "a//b"},
	} {
		r, err := http.NewRequestWithContext(t.Context(), tc.method, srv.URL+"/n/squall/b/data/o/"+tc.object, strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || body["code"] != "InvalidParameter" {
			t.Errorf("%s %s = %d %v, want 400 InvalidParameter", tc.method, tc.object, resp.StatusCode, body)
		}
	}
	if b := s.Buckets(); len(b) != 1 || len(s.Objects("data")) != 0 {
		t.Errorf("buckets = %v, objects = %v", b, s.Objects("data"))
	}
	put(t, s, "data", "dir/", "")
	if o := s.Objects("data"); len(o) != 1 || o[0].Name != "dir/" {
		t.Errorf("a name ending in / = %v", o)
	}
}

func TestRequestsOCIRefuses(t *testing.T) {
	s := objectstorage.New(objectstorage.WithPolicy(access.Allow("BUCKET_CREATE", "BUCKET_INSPECT")))
	bucket(t, s, "data")
	for _, tc := range []struct {
		name, method, path string
		body               []byte
		want               int
		code               string
	}{
		{"another namespace", http.MethodGet, "/n/other/b?compartmentId=" + compartment, nil, http.StatusNotFound, "NamespaceNotFound"},
		{"a bucket name with a slash", http.MethodPost, "/n/squall/b", jsonBody(obj{"name": "a/b", "compartmentId": compartment}), http.StatusBadRequest, "InvalidBucketName"},
		{"versioning", http.MethodPost, "/n/squall/b", jsonBody(obj{"name": "v", "compartmentId": compartment, "versioning": "Enabled"}), http.StatusBadRequest, "InvalidParameter"},
		{"an unknown field", http.MethodPost, "/n/squall/b", jsonBody(obj{"name": "v", "compartmentId": compartment, "bogus": 1}), http.StatusBadRequest, "InvalidParameter"},
		{"a public bucket without BUCKET_UPDATE", http.MethodPost, "/n/squall/b", jsonBody(obj{"name": "p", "compartmentId": compartment, "publicAccessType": "ObjectRead"}), http.StatusNotFound, "NotAuthorizedOrNotFound"},
		{"a get without BUCKET_READ", http.MethodGet, "/n/squall/b/data", nil, http.StatusNotFound, "BucketNotFound"},
		{"a list without compartment", http.MethodGet, "/n/squall/b", nil, http.StatusBadRequest, "MissingParameter"},
		{"multipart uploads", http.MethodPost, "/n/squall/b/data/u", jsonBody(obj{"object": "x"}), http.StatusNotFound, "NotFound"},
	} {
		r := send(t, s, tc.method, tc.path, tc.body)
		if r.code != tc.want || r.errCode() != tc.code {
			t.Errorf("%s = %d %v, want %d %s", tc.name, r.code, r.body, tc.want, tc.code)
		}
	}
}

func TestListBucketsShowsTagsOnlyWhenAsked(t *testing.T) {
	s := objectstorage.New()
	for i := range 3 {
		bucket(t, s, fmt.Sprint("b", i))
	}
	r := must(t, send(t, s, http.MethodGet, "/n/squall/b?limit=2&compartmentId="+compartment, nil), http.StatusOK)
	items := r.body.([]any)
	if len(items) != 2 || items[0].(obj)["freeformTags"] != nil || r.header.Get("opc-next-page") == "" {
		t.Fatalf("first page = %v %v", items, r.header)
	}
	r = must(t, send(t, s, http.MethodGet, "/n/squall/b?fields=tags&compartmentId="+compartment+"&page="+r.header.Get("opc-next-page"), nil), http.StatusOK)
	items = r.body.([]any)
	if len(items) != 1 || items[0].(obj)["name"] != "b2" || items[0].(obj)["freeformTags"].(obj)["team"] != "s-1" {
		t.Errorf("second page = %v", items)
	}
}

func TestUpdateBucketTagsWithIfMatch(t *testing.T) {
	s := objectstorage.New()
	bucket(t, s, "data")
	etag := must(t, send(t, s, http.MethodGet, "/n/squall/b/data", nil), http.StatusOK).header.Get("etag")
	r := must(t, send(t, s, http.MethodPost, "/n/squall/b/data", jsonBody(obj{"freeformTags": obj{"owner": "x"}}), "If-Match", etag), http.StatusOK)
	if r.obj()["freeformTags"].(obj)["owner"] != "x" || r.header.Get("etag") == etag {
		t.Fatalf("update = %v %v", r.body, r.header)
	}
	if r := send(t, s, http.MethodPost, "/n/squall/b/data", jsonBody(obj{"freeformTags": obj{}}), "If-Match", etag); r.code != http.StatusPreconditionFailed {
		t.Errorf("a stale etag = %d %v", r.code, r.body)
	}
}
