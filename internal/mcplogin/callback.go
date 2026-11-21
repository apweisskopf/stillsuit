package mcplogin

import (
	"context"
	"crypto/subtle"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// authResponse is the answer of the authorization server: a code, or an
// error with its description. Both texts are cut to printable ASCII.
type authResponse struct {
	code    string
	errCode string
	errDesc string
}

// checkResponse reads the query of a redirect. The state check comes
// first. ok is false for a wrong or missing state, and for a query with
// neither code nor error.
func checkResponse(q url.Values, state string) (authResponse, bool) {
	got := q.Get("state")
	if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(state)) != 1 {
		return authResponse{}, false
	}
	if e := q.Get("error"); e != "" {
		code := printable(e, 60)
		if code == "" {
			code = "error"
		}
		return authResponse{errCode: code, errDesc: printable(q.Get("error_description"), 300)}, true
	}
	if c := q.Get("code"); c != "" {
		return authResponse{code: c}, true
	}
	return authResponse{}, false
}

// callback is the loopback listener that the browser comes back to.
type callback struct {
	port      int
	listeners []net.Listener
	srv       *http.Server
	result    chan authResponse

	once  sync.Once
	state string
}

// startCallback listens on 127.0.0.1 and on ::1 on the same random port.
// When ::1 fails, because the port is taken there or the host has no IPv6
// loopback, it listens on 127.0.0.1 only.
func startCallback(listen func(network, address string) (net.Listener, error)) (*callback, error) {
	l4, err := listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("cannot start the callback listener on 127.0.0.1: %w", err)
	}
	port := l4.Addr().(*net.TCPAddr).Port
	ls := []net.Listener{l4}
	if l6, err := listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(port))); err == nil {
		ls = append(ls, l6)
	}
	return &callback{port: port, listeners: ls, result: make(chan authResponse, 1)}, nil
}

// serve starts to answer requests. Only a request with state counts.
func (c *callback) serve(state string) {
	c.state = state
	c.srv = &http.Server{
		Handler:           c,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	for _, l := range c.listeners {
		go c.srv.Serve(l)
	}
}

func (c *callback) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Type", "text/plain; charset=utf-8")
	if r.Method != http.MethodGet || r.URL.Path != "/callback" {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "not found\n")
		return
	}
	resp, ok := checkResponse(r.URL.Query(), c.state)
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, "This is not the answer to the stillsuit login.\n")
		return
	}
	if resp.errCode != "" {
		fmt.Fprintf(w, "The stillsuit login failed: %s. You can close this tab.\n", resp.errCode)
	} else {
		io.WriteString(w, "The stillsuit login is done. You can close this tab.\n")
	}
	c.once.Do(func() { c.result <- resp })
}

// close stops the listener. It lets a page that is being written finish.
func (c *callback) close() {
	if c.srv == nil {
		for _, l := range c.listeners {
			l.Close()
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if c.srv.Shutdown(ctx) != nil {
		c.srv.Close()
	}
}
