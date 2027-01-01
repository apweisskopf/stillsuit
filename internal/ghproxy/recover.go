package ghproxy

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"runtime/debug"
)

// recovered turns a panic of next into a 500 and a log line. Without it the
// client only sees a closed connection. host is the CONNECT host of an
// intercepted connection, "" for the proxy itself.
func (p *Proxy) recovered(host string, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &startedWriter{ResponseWriter: w}
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			// It drops the connection on purpose.
			if v == http.ErrAbortHandler {
				panic(v)
			}
			p.log.printf("ghproxy: panic %s %s %s: %s\n%s", clean(r.Method), clean(r.Host),
				clean(r.URL.EscapedPath()), clean(fmt.Sprint(v)), debug.Stack())
			// A second answer would end up inside the first one.
			if sw.started {
				panic(http.ErrAbortHandler)
			}
			// Headers set so far belong to the answer that failed.
			clear(w.Header())
			const msg = "stillsuit: GitHub proxy failed on this request, see the session log"
			if host == hostAPI || host == hostUploads {
				writeJSONError(w, http.StatusInternalServerError, msg)
				return
			}
			http.Error(w, msg, http.StatusInternalServerError)
		}()
		next(sw, r)
	})
}

// startedWriter records whether the response has started.
type startedWriter struct {
	http.ResponseWriter
	started bool
}

func (w *startedWriter) WriteHeader(code int) {
	// A 1xx answer is not the response yet.
	w.started = w.started || code >= http.StatusOK
	w.ResponseWriter.WriteHeader(code)
}

func (w *startedWriter) Write(b []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(b)
}

// FlushError and Hijack serve http.ResponseController and hijack.
func (w *startedWriter) FlushError() error {
	w.started = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *startedWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, brw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	w.started = w.started || err == nil
	return conn, brw, err
}
