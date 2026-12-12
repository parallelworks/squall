// Package stub runs a stand-in's calls under the faults the injector decides.
package stub

import (
	"io"
	"net/http"
	"time"

	"github.com/parallelworks/squall/fault"
)

// maxDrain and rstAvoidanceDelay are net/http's own limits for discarding a
// request body a handler left unread.
const (
	maxDrain          = 256 << 10
	rstAvoidanceDelay = 500 * time.Millisecond
)

// Serve runs one call under f. It waits out f's delay, and then either
// rejects the call with fail or runs it. run applies the call and returns how
// to answer it, and whether it succeeded; a lost response or a failure after
// the call took effect replaces a successful answer. The content type after
// reject is ignored: a lost response breaks off before its header is whole.
func Serve(w http.ResponseWriter, r *http.Request, f fault.Fault, reject bool, _ string, fail func(), run func() (answer func(), ok bool)) {
	if f.Delay > 0 {
		select {
		case <-time.After(f.Delay):
		case <-r.Context().Done():
			return
		}
	}
	if reject {
		fail()
		return
	}
	answer, ok := run()
	switch {
	case f.Mode == fault.ModeLoseResponse:
		loseResponse(w, r)
	case !ok:
		answer()
	case f.Mode == fault.ModeFailAfter:
		fail()
	default:
		answer()
	}
}

// loseResponse breaks off inside the header, which a client reads as an
// unexpected EOF. A whole header would read as an answer to a client that
// ignores the body, and with nothing on the wire the client's transport would
// silently retry an idempotent request on a reused connection. Up to maxDrain
// of the request body is read first, so the client is not cut off while still
// sending it. Past that, as net/http does, the connection is half-closed and
// held for rstAvoidanceDelay: closing it over unread data resets it, and the
// reset can discard the status line before the client reads it. Where the
// connection can't be taken over, as over HTTP/2, aborting before the header
// resets the stream instead.
func loseResponse(w http.ResponseWriter, r *http.Request) {
	drained := true
	if r.Body != nil {
		n, _ := io.Copy(io.Discard, io.LimitReader(r.Body, maxDrain+1))
		drained = n <= maxDrain
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	defer conn.Close()
	_, _ = buf.WriteString("HTTP/1.1 200 OK\r\n")
	_ = buf.Flush()
	if c, ok := conn.(interface{ CloseWrite() error }); ok && !drained && c.CloseWrite() == nil {
		time.Sleep(rstAvoidanceDelay)
	}
}
