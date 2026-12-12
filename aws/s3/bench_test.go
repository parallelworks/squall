package s3_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/parallelworks/squall/aws/s3"
	"github.com/parallelworks/squall/fault"
)

func BenchmarkPutListDeleteVersions(b *testing.B) {
	s := s3.New()
	if _, err := s.PutBucket(s3.Bucket{Name: "bench", Region: "us-east-1", Versioning: "Enabled"}); err != nil {
		b.Fatal(err)
	}
	for i := range 1000 {
		if _, err := s.PutObject("bench", "key-"+strconv.Itoa(i), []byte("data")); err != nil {
			b.Fatal(err)
		}
	}
	do := func(method, target, body string) {
		req := httptest.NewRequestWithContext(b.Context(), method, target, strings.NewReader(body))
		req.Header.Set("Authorization", authorization)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code >= http.StatusBadRequest {
			b.Fatalf("%s %s = %d %s", method, target, rec.Code, rec.Body)
		}
	}
	for b.Loop() {
		do(http.MethodPut, "/bench/new", "data")
		do(http.MethodGet, "/bench?versions&max-keys=100&prefix=key-1", "")
		do(http.MethodPost, "/bench?delete", "<Delete><Object><Key>new</Key></Object></Delete>")
	}
}

func BenchmarkDeleteObjects(b *testing.B) {
	faults := fault.New().Add(fault.Rule{Method: "s3.DeleteObjects", Resource: "bench/unlisted", Fault: fault.Unavailable()})
	s := s3.New(s3.WithFaults(faults))
	if _, err := s.PutBucket(s3.Bucket{Name: "bench", Region: "us-east-1"}); err != nil {
		b.Fatal(err)
	}
	var body strings.Builder
	body.WriteString("<Delete><Quiet>true</Quiet>")
	for i := range 1000 {
		body.WriteString("<Object><Key>key-" + strconv.Itoa(i) + "</Key></Object>")
	}
	body.WriteString("</Delete>")
	for b.Loop() {
		req := httptest.NewRequestWithContext(b.Context(), http.MethodPost, "/bench?delete", strings.NewReader(body.String()))
		req.Header.Set("Authorization", authorization)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "<Error>") {
			b.Fatalf("delete = %d %s", rec.Code, rec.Body)
		}
	}
}

func BenchmarkListObjectsV2(b *testing.B) {
	s := s3.New()
	if _, err := s.PutBucket(s3.Bucket{Name: "bench", Region: "us-east-1"}); err != nil {
		b.Fatal(err)
	}
	for i := range 1000 {
		if _, err := s.PutObject("bench", "dir-"+strconv.Itoa(i%10)+"/key-"+strconv.Itoa(i), []byte("data")); err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/bench?list-type=2&max-keys=100&prefix=dir-1/", http.NoBody)
		req.Header.Set("Authorization", authorization)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("list = %d %s", rec.Code, rec.Body)
		}
	}
}
