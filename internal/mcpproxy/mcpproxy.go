// Package mcpproxy is the host-side MCP proxy of a session. It serves
// every offered remote MCP server under /mcp/<name>, checks the session
// key and adds the access token of the server.
//
// The proxy listens on 127.0.0.1 and speaks plain HTTP. TLS starts at the
// proxy. It never follows a redirect and never passes an upstream 401, a
// 3xx or an auth challenge to the container. See "MCP proxy" in
// docs/spec/mcp.md.
package mcpproxy

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"stillsuit/internal/mcptoken"
)

const (
	// KeyHeader holds the session key on each request.
	KeyHeader = "X-Stillsuit-Key"
	// containerHost is the host as the container sees it.
	containerHost = "host.containers.internal"

	maxHeaderBytes = 64 << 10

	headerTimeout     = 30 * time.Second
	idleTimeout       = 2 * time.Minute
	upstreamHeaderTTL = 5 * time.Minute
	closeWait         = 5 * time.Second
)

// Server is one offered MCP server.
type Server struct {
	// Name is the name of the config entry. The path is /mcp/<Name>.
	Name string
	// URL is the url of the config entry. Requests go there, path and all.
	URL string
	// Source hands out the access token.
	Source *mcptoken.Source
}

// Config is the input to Start.
type Config struct {
	// Servers are the offered servers.
	Servers []Server
	// HTTP sets the upstream proxy and the trusted CAs for the requests to
	// the servers.
	HTTP mcptoken.HTTPConfig
	// Log gets one line per request. Never a token or the key.
	Log io.Writer
	// OnSecret gets the session key, for the log scrubber. nil drops it.
	OnSecret func(string)
	// Listener is where the proxy serves, opened early by the caller. Nil
	// makes Start listen on 127.0.0.1 on a random port. Close closes it.
	Listener net.Listener

	// Test hooks. Zero means the default.
	headerTimeout         time.Duration
	upstreamHeaderTimeout time.Duration
	closeWait             time.Duration
}

// Proxy is a running MCP proxy.
type Proxy struct {
	cfg       Config
	log       *lineLog
	ln        net.Listener
	srv       *http.Server
	key       string
	servers   map[string]*upstream
	transport *http.Transport
	// base is the parent of every request context. Close cancels it.
	base   context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	closed bool
	// active counts the running handlers, for tests.
	active int
	wg     sync.WaitGroup

	closeOnce sync.Once
	closeErr  error
}

// upstream is one server with its parsed url.
type upstream struct {
	Server
	target *url.URL
}

// Start listens on 127.0.0.1 on a random port with a new session key. The
// proxy stops when Close is called.
func Start(cfg Config) (*Proxy, error) {
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	if cfg.headerTimeout == 0 {
		cfg.headerTimeout = headerTimeout
	}
	if cfg.upstreamHeaderTimeout == 0 {
		cfg.upstreamHeaderTimeout = upstreamHeaderTTL
	}
	if cfg.closeWait == 0 {
		cfg.closeWait = closeWait
	}

	servers := map[string]*upstream{}
	for _, s := range cfg.Servers {
		u, err := url.Parse(s.URL)
		if err != nil || u.Scheme != "https" {
			return nil, fmt.Errorf("mcpproxy: server %s: bad url", s.Name)
		}
		servers[s.Name] = &upstream{Server: s, target: u}
	}

	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, fmt.Errorf("mcpproxy: key: %w", err)
	}
	key := hex.EncodeToString(k)
	if cfg.OnSecret != nil {
		cfg.OnSecret(key)
	}

	t, err := mcptoken.NewTransport(cfg.HTTP)
	if err != nil {
		return nil, fmt.Errorf("mcpproxy: %w", err)
	}
	t.ResponseHeaderTimeout = cfg.upstreamHeaderTimeout
	// Pass bodies through as they are.
	t.DisableCompression = true

	base, cancel := context.WithCancel(context.Background())
	p := &Proxy{
		base:      base,
		cancel:    cancel,
		cfg:       cfg,
		log:       &lineLog{w: cfg.Log, secrets: []string{key}},
		key:       key,
		servers:   servers,
		transport: t,
	}

	// Without a listener, listen on 127.0.0.1 on a random port.
	ln := cfg.Listener
	if ln == nil {
		var err error
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			cancel()
			return nil, fmt.Errorf("mcpproxy: listen: %w", err)
		}
	}
	p.ln = ln
	p.srv = &http.Server{
		Handler:           http.HandlerFunc(p.serve),
		ReadHeaderTimeout: cfg.headerTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          log.New(p.log, "mcp: ", 0),
		BaseContext:       func(net.Listener) context.Context { return p.base },
	}
	go p.srv.Serve(ln)
	return p, nil
}

// Key returns the session key. The container sends it in KeyHeader.
func (p *Proxy) Key() string { return p.key }

// Port returns the port on 127.0.0.1.
func (p *Proxy) Port() int {
	return p.ln.Addr().(*net.TCPAddr).Port
}

// URL returns the URL of a server as the container must use it, with
// host host.containers.internal.
func (p *Proxy) URL(name string) string {
	return fmt.Sprintf("http://%s:%d/mcp/%s", containerHost, p.Port(), name)
}

// Close stops the listener, closes all connections and waits up to 5
// seconds for the handlers. It is safe to call more than once.
func (p *Proxy) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()

		// Cancel the request contexts first, so handlers stop waiting for
		// a token or the server. A closed connection alone does not cancel
		// a request whose body is still streaming.
		p.cancel()
		// Close also closes active connections.
		err := p.srv.Close()
		p.transport.CloseIdleConnections()

		waited := make(chan struct{})
		go func() { p.wg.Wait(); close(waited) }()
		select {
		case <-waited:
		case <-time.After(p.cfg.closeWait):
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			p.closeErr = fmt.Errorf("mcpproxy: close: %w", err)
		}
	})
	return p.closeErr
}

// begin registers a handler. It returns false if the proxy is closing.
func (p *Proxy) begin() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.wg.Add(1)
	p.active++
	return true
}

// end marks a handler as done.
func (p *Proxy) end() {
	p.mu.Lock()
	p.active--
	p.mu.Unlock()
	p.wg.Done()
}

// serve handles one request from the container.
func (p *Proxy) serve(w http.ResponseWriter, r *http.Request) {
	method := logMethod(r.Method)
	s := p.lookup(r)
	name := "-"
	if s != nil {
		name = s.Name
	}
	if !p.begin() {
		p.log.printf("mcp: deny %s %s shutting-down", method, name)
		fail(w, http.StatusServiceUnavailable, "the proxy is shutting down")
		return
	}
	defer p.end()

	// The key comes first, so a caller without it learns nothing about
	// the paths.
	if reason := p.checkKey(r); reason != "" {
		p.log.printf("mcp: deny %s %s %s", method, name, reason)
		fail(w, http.StatusForbidden, "missing or wrong session key")
		return
	}
	if s == nil {
		p.log.printf("mcp: deny %s - not-found", method)
		fail(w, http.StatusNotFound, "unknown path")
		return
	}
	switch r.Method {
	case http.MethodPost, http.MethodGet, http.MethodDelete:
	default:
		p.log.printf("mcp: deny %s %s method", method, s.Name)
		w.Header().Set("Allow", "POST, GET, DELETE")
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	p.forward(w, r, s)
}

// checkKey compares the session key in constant time. It returns the
// deny reason, or "" for the right key.
func (p *Proxy) checkKey(r *http.Request) string {
	vals := r.Header.Values(KeyHeader)
	if len(vals) == 0 {
		return "no-key"
	}
	if len(vals) != 1 || subtle.ConstantTimeCompare([]byte(vals[0]), []byte(p.key)) != 1 {
		return "bad-key"
	}
	return ""
}

// lookup returns the server of the exact path /mcp/<name>. A trailing
// slash, a deeper path, a query or any other path gives nil.
func (p *Proxy) lookup(r *http.Request) *upstream {
	name, ok := strings.CutPrefix(r.RequestURI, "/mcp/")
	if !ok {
		return nil
	}
	return p.servers[name]
}

// fail answers with a text/plain body that starts with
// "stillsuit: MCP proxy". The text never holds a token or the key.
func fail(w http.ResponseWriter, status int, text string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	io.WriteString(w, "stillsuit: MCP proxy: "+text+"\n")
}

// lineLog writes log lines and removes secrets from them, as a second
// guard next to the session log scrubber.
type lineLog struct {
	mu      sync.Mutex
	w       io.Writer
	secrets []string
}

func (l *lineLog) Write(b []byte) (int, error) {
	s := string(b)
	for _, sec := range l.secrets {
		s = strings.ReplaceAll(s, sec, "[redacted]")
	}
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err := io.WriteString(l.w, s)
	return len(b), err
}

func (l *lineLog) printf(format string, args ...any) {
	fmt.Fprintf(l, format+"\n", args...)
}

// logMethod returns the method for the log. Any method that is not a
// standard one is "other", as a caller without the key picks the text.
func logMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return m
	}
	return "other"
}
