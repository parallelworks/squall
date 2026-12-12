package stub_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/parallelworks/squall/fault"
	"github.com/parallelworks/squall/internal/stub"
)

func TestLoseResponse(t *testing.T) {
	for _, proto := range []string{"http", "https", "h2"} {
		for _, call := range []struct {
			method string
			body   int64
			// cut is whether the body is past what a lost response reads
			// first. net/http then reports the broken response or its own
			// failed write, depending on whether it had finished sending.
			cut bool
		}{
			{http.MethodGet, 0, false},
			{http.MethodDelete, 0, false},
			{http.MethodPost, 64 << 10, false},
			{http.MethodPost, 320 << 10, true},
			{http.MethodHead, 0, false},
		} {
			for _, reused := range []bool{false, true} {
				name := proto + "/" + call.method
				if call.body > 0 {
					name += fmt.Sprintf("/%dKiB", call.body>>10)
				}
				if reused {
					name += "/reused"
				}
				t.Run(name, func(t *testing.T) {
					var lost, applied atomic.Int32
					var read atomic.Int64
					srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						f := fault.Fault{}
						if r.URL.Path == "/lost" {
							lost.Add(1)
							f = fault.LoseResponse()
							r.Body = counter{r.Body, &read}
						}
						stub.Serve(w, r, f, false, "", func() { w.WriteHeader(http.StatusServiceUnavailable) }, func() (func(), bool) {
							if r.URL.Path == "/lost" {
								applied.Add(1)
							}
							return func() { w.WriteHeader(http.StatusNoContent) }, true
						})
					}))
					switch proto {
					case "http":
						srv.Start()
					case "https":
						srv.StartTLS()
					case "h2":
						srv.EnableHTTP2 = true
						srv.StartTLS()
					}
					t.Cleanup(srv.Close)
					client := srv.Client()

					if reused {
						resp, err := client.Do(request(t, http.MethodGet, srv.URL+"/ok", 0))
						if err != nil {
							t.Fatal(err)
						}
						if err := resp.Body.Close(); err != nil {
							t.Fatal(err)
						}
						if (proto == "h2") != (resp.ProtoMajor == 2) {
							t.Fatalf("answered over %s", resp.Proto)
						}
					}

					var conns atomic.Int32
					var wasReused atomic.Bool
					req := request(t, call.method, srv.URL+"/lost", call.body)
					req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
						GotConn: func(info httptrace.GotConnInfo) {
							conns.Add(1)
							wasReused.Store(info.Reused)
						},
					}))
					resp, err := client.Do(req)
					if err == nil {
						resp.Body.Close()
						t.Fatalf("lost response answered %s", resp.Status)
					}
					if _, ok := errors.AsType[*net.OpError](err); ok && !call.cut {
						t.Errorf("lost response cut off the request: %v", err)
					}
					if proto != "h2" && !call.cut && !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Errorf("lost response = %v; want an unexpected EOF", err)
					}
					if conns.Load() != 1 || wasReused.Load() != reused {
						t.Errorf("took %d connections, reused %t; want 1, reused %t", conns.Load(), wasReused.Load(), reused)
					}
					if lost.Load() != 1 || applied.Load() != 1 {
						t.Errorf("served %d lost calls and applied %d; want 1", lost.Load(), applied.Load())
					}
					if got := read.Load(); call.cut && got >= call.body {
						t.Errorf("read all %d bytes of the request body; want it to stop at the cap", got)
					}
				})
			}
		}
	}
}

func TestLoseResponseWithoutConnection(t *testing.T) {
	var applied int
	defer func() {
		if got := recover(); got != http.ErrAbortHandler { //nolint:errorlint // ErrAbortHandler is panicked, not returned
			t.Errorf("recovered %v; want %v", got, http.ErrAbortHandler)
		}
		if applied != 1 {
			t.Errorf("applied %d calls; want 1", applied)
		}
	}()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/lost", nil)
	stub.Serve(httptest.NewRecorder(), r, fault.LoseResponse(), false, "", func() {}, func() (func(), bool) {
		applied++
		return func() {}, true
	})
}

// request carries an Idempotency-Key so the transport would retry even a
// DELETE or POST that it saw fail before any response byte.
func request(t *testing.T, method, url string, size int64) *http.Request {
	t.Helper()
	var body io.Reader
	if size > 0 {
		body = strings.NewReader(strings.Repeat("x", int(size)))
	}
	req, err := http.NewRequestWithContext(t.Context(), method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Idempotency-Key", "1")
	return req
}

type counter struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c counter) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n.Add(int64(n))
	return n, err
}
