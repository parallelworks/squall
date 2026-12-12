package objectstorage_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/parallelworks/squall/oci/objectstorage"
)

func BenchmarkPutListAndDeleteObjects(b *testing.B) {
	s := objectstorage.New()
	bucket(b, s, "data")
	for i := range 10000 {
		put(b, s, "data", fmt.Sprintf("dir%02d/object-%05d", i%100, i), "x")
	}
	for b.Loop() {
		put(b, s, "data", "dir50/new", "hello")
		must(b, send(b, s, http.MethodGet, "/n/squall/b/data/o?prefix=dir50/&fields=name,size&limit=100", nil), http.StatusOK)
		must(b, send(b, s, http.MethodGet, "/n/squall/b/data/o?delimiter=/", nil), http.StatusOK)
		must(b, send(b, s, http.MethodDelete, "/n/squall/b/data/o/dir50/new", nil), http.StatusNoContent)
	}
}
