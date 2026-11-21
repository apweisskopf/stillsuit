// Package fakemcp is a fake remote MCP server for tests. It never
// contacts a real service and takes only made-up tokens.
//
// It serves the streamable HTTP endpoint at Path:
//   - POST answers JSON, or a server-sent event stream with the Stream
//     switch
//   - GET opens a server-sent event stream that stays open until the
//     client or the server ends it
//   - DELETE answers 204
//
// Each request needs a bearer token that the Valid function takes.
// Otherwise it answers 401 with an auth challenge. Switches force other
// answers, such as a 401 or a redirect. Every answer has a Set-Cookie and
// a WWW-Authenticate header, so tests can check that a proxy drops them.
// Error answers quote the token that was sent, so tests can check that a
// proxy never passes such a text on.
package fakemcp

import (
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

// Path is the path of the MCP endpoint.
const Path = "/v2/mcp"

// SessionID is the Mcp-Session-Id of every answer.
const SessionID = "fake-session-1"

// Switches change the answers. The zero value is a server that works.
type Switches struct {
	// Status makes every request to Path get this status, with Location
	// for a 3xx. A 101 has Upgrade headers and closes the connection. Zero
	// means normal answers.
	Status int
	// Location is the Location header of a forced 3xx.
	Location string
	// Stream makes a POST answer with a server-sent event stream fed by
	// Send, like a GET.
	Stream bool
	// Echo makes a POST answer with its own body, copied back and flushed
	// as it arrives. The recorded request then has no body.
	Echo bool
	// Delay holds back the answer headers this long.
	Delay time.Duration
	// Break makes a stream cut the connection after its first event,
	// without the end of the body.
	Break bool
	// Trailer makes a POST answer JSON with the trailer X-Late.
	Trailer bool
}

// Request is one request the server got.
type Request struct {
	Method string
	// URI is the request target as sent.
	URI    string
	Host   string
	Header http.Header
	Body   []byte
	// Token is the bearer token, empty when none was sent.
	Token string
}

// Server is a running fake MCP server.
type Server struct {
	srv   *httptest.Server
	valid func(token string) bool

	events chan string
	end    chan struct{}

	mu       sync.Mutex
	sw       Switches
	requests []Request
	ended    bool
}

// New starts a fake server over TLS. valid tells whether a bearer token
// is live, for example fakeoauth.Server.Valid. The server stops when the
// test ends.
func New(t testing.TB, valid func(token string) bool) *Server {
	t.Helper()
	s := &Server{valid: valid, events: make(chan string), end: make(chan struct{})}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	// A client that does not trust the server is a test case, not noise.
	s.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.srv.StartTLS()
	t.Cleanup(func() {
		s.EndStreams()
		s.srv.Close()
	})
	return s
}

// URL is the URL of the MCP endpoint, "https://127.0.0.1:PORT/v2/mcp".
func (s *Server) URL() string { return s.srv.URL + Path }

// Host is the host and port of the server.
func (s *Server) Host() string { return s.srv.Listener.Addr().String() }

// Roots is a pool that trusts the server.
func (s *Server) Roots() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(s.srv.Certificate())
	return p
}

// CAPEM is the certificate of the server as PEM, for a proxy_ca_file.
func (s *Server) CAPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.srv.Certificate().Raw})
}

// Close stops the server, so requests fail with a network error.
func (s *Server) Close() {
	s.EndStreams()
	s.srv.CloseClientConnections()
	s.srv.Close()
}

// Set changes the switches.
func (s *Server) Set(f func(*Switches)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.sw)
}

// Requests returns the requests so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Send writes one event to an open stream and flushes it. It blocks until
// a stream takes the event.
func (s *Server) Send(data string) {
	select {
	case s.events <- data:
	case <-s.end:
	}
}

// EndStreams ends every open stream. It is safe to call more than once.
func (s *Server) EndStreams() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.ended = true
		close(s.end)
	}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	// A proxy must drop both on every answer.
	w.Header().Set("Set-Cookie", "fake=1; Secure")
	w.Header().Set("WWW-Authenticate", `Bearer realm="fake"`)

	if r.URL.Path != Path {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	sw := s.sw
	s.mu.Unlock()
	var body []byte
	if !sw.Echo {
		body, _ = io.ReadAll(r.Body)
	}
	token, _ := bearer(r.Header.Get("Authorization"))
	s.mu.Lock()
	s.requests = append(s.requests, Request{
		Method: r.Method, URI: r.RequestURI, Host: r.Host, Header: r.Header.Clone(), Body: body, Token: token,
	})
	s.mu.Unlock()

	if sw.Delay > 0 {
		select {
		case <-time.After(sw.Delay):
		case <-r.Context().Done():
			return
		}
	}
	if sw.Status == http.StatusSwitchingProtocols {
		switchProtocols(w)
		return
	}
	if sw.Status != 0 {
		if sw.Location != "" {
			w.Header().Set("Location", sw.Location)
		}
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(sw.Status)
		io.WriteString(w, "forced status\n")
		return
	}
	if token == "" || !s.valid(token) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.srv.URL+`/.well-known/oauth-protected-resource"`)
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, "invalid token %s\n", token)
		return
	}

	w.Header().Set("Mcp-Session-Id", SessionID)
	switch {
	case r.Method == http.MethodGet, r.Method == http.MethodPost && sw.Stream:
		s.stream(w, r, sw.Break)
	case r.Method == http.MethodPost && sw.Echo:
		echo(w, r)
	case r.Method == http.MethodPost && sw.Trailer:
		w.Header().Set("Trailer", "X-Late")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
		w.Header().Set("X-Late", "late")
	case r.Method == http.MethodPost:
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// stream answers with server-sent events from Send until the client goes
// or EndStreams is called. With cut it closes the connection after the
// first event, so the body never ends.
func (s *Server) stream(w http.ResponseWriter, r *http.Request, cut bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	rc.Flush()
	for {
		select {
		case data := <-s.events:
			fmt.Fprintf(w, "data: %s\n\n", data)
			if rc.Flush() != nil {
				return
			}
			if cut {
				if conn, _, err := rc.Hijack(); err == nil {
					conn.Close()
				}
				return
			}
		case <-s.end:
			return
		case <-r.Context().Done():
			return
		}
	}
}

// switchProtocols answers 101 and closes the connection.
func switchProtocols(w http.ResponseWriter) {
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: fake\r\nSet-Cookie: fake=1; Secure\r\nWWW-Authenticate: Bearer realm=\"fake\"\r\n\r\n")
	brw.Flush()
}

// echo copies the request body back and flushes each read at once.
func echo(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	rc.EnableFullDuplex()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	rc.Flush()
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Body.Read(buf)
		if n > 0 {
			w.Write(buf[:n])
			if rc.Flush() != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func bearer(h string) (string, bool) {
	const p = "Bearer "
	if len(h) > len(p) && h[:len(p)] == p {
		return h[len(p):], true
	}
	return "", false
}
