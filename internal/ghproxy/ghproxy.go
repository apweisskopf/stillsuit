// Package ghproxy is the host-side GitHub proxy. It holds the token
// and enforces the rules.
//
// The proxy listens on 127.0.0.1 and needs a per-session password. It
// handles CONNECT only:
//   - github.com:443, api.github.com:443 and uploads.github.com:443: TLS
//     is terminated with a leaf from the stillsuit CA. Each request is
//     checked with rules.Decide against the rules of the session as they
//     are when the request arrives. Allowed requests get the real token,
//     denied ones get a 403. A clone or fetch of a repo with no rule goes
//     out without the token. The proxy follows the redirect of an Actions
//     log or artifact download itself, without the token.
//   - codeload.github.com:443 and release-assets.githubusercontent.com:443:
//     a plain TCP tunnel, no TLS termination, no token.
//   - any other target is refused.
package ghproxy

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/proxyenv"
	"stillsuit/internal/session"
)

const (
	hostGit     = rules.HostGit
	hostAPI     = rules.HostAPI
	hostUploads = rules.HostUploads

	proxyUser = "stillsuit"
	// containerHost is the host as the container sees it.
	containerHost = "host.containers.internal"

	// maxGraphQLBody is the limit of the rules package.
	maxGraphQLBody = rules.MaxGraphQLBody
	maxHeaderBytes = 64 << 10

	handshakeTimeout  = 15 * time.Second
	headerTimeout     = 30 * time.Second
	idleTimeout       = 2 * time.Minute
	upstreamHeaderTTL = 2 * time.Minute
	tunnelIdleTimeout = 5 * time.Minute
	closeWait         = 5 * time.Second
)

// Config is the input to Start.
type Config struct {
	CA *ca.CA
	// Token is the GitHub token. Kept in memory only. Empty means requests
	// are forwarded without a token.
	Token string
	// ReadToken reads the token again during the session, see TokenFromGH.
	// Nil keeps Token for the whole session.
	ReadToken ReadToken
	// Log gets one line per request. Never the token.
	Log io.Writer
	// Rules are the access rules from the github section of the config
	// and the placeholder sets of the current repo. The zero value has no
	// section, so only public repos can be cloned and fetched, without the
	// token. All other GitHub access is denied. RulesFromConfig builds the
	// rules. The caller adds the sets. They are the rules at start. The
	// control kind of Proxy.Kind changes the rules during the session.
	// The sets stay.
	Rules rules.Config
	// ExtraCAFile is an optional PEM file with CA certificates that
	// upstream TLS trusts on top of the system store. Use it if an HTTP
	// proxy on the way does TLS inspection with its own CA.
	ExtraCAFile string
	// Listener is where the proxy serves, opened early by the caller. Nil
	// makes Start listen on 127.0.0.1 on a random port. Close closes it.
	Listener net.Listener

	// Test hooks.
	//
	// dialOverride maps a target address, for example "github.com:443", to
	// the address that is dialed instead.
	dialOverride map[string]string
	// proxy replaces the HTTPS_PROXY and NO_PROXY lookup.
	proxy func(*url.URL) (*url.URL, error)
	// roots replaces the system store for upstream TLS.
	roots *x509.CertPool
	// tunnelIdle replaces tunnelIdleTimeout.
	tunnelIdle time.Duration
}

// Proxy is a running GitHub proxy.
type Proxy struct {
	cfg      Config
	log      *lineLog
	ln       net.Listener
	srv      *http.Server
	password string
	authWant []byte
	roots    *x509.CertPool
	proxyFor func(*url.URL) (*url.URL, error)

	transport *http.Transport
	// download is for the redirect targets of Actions downloads.
	download *http.Transport
	forward  map[string]*httputil.ReverseProxy
	// github is transport with the token added.
	github *authTransport
	// nodes caches node lookups for the session. A rule change keeps it,
	// it holds repo names and not decisions.
	nodes *nodeCache
	// rules are the current rules. Each request loads them once.
	rules *liveRules

	mu     sync.Mutex
	conns  map[*trackedConn]struct{}
	closed bool
	wg     sync.WaitGroup
	done   chan struct{}

	closeOnce sync.Once
	closeErr  error
}

// Start listens on 127.0.0.1 on a random port with a per-session password.
// The proxy stops when ctx is done or Close is called.
func Start(ctx context.Context, cfg Config) (*Proxy, error) {
	if cfg.CA == nil {
		return nil, errors.New("ghproxy: no CA")
	}
	if cfg.Token != "" && !validToken(cfg.Token) {
		// Never put the token itself in the error.
		return nil, errors.New("ghproxy: token has invalid characters")
	}
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	if cfg.tunnelIdle == 0 {
		cfg.tunnelIdle = tunnelIdleTimeout
	}

	roots, err := upstreamRoots(cfg)
	if err != nil {
		return nil, err
	}

	pw := make([]byte, 32)
	if _, err := rand.Read(pw); err != nil {
		return nil, fmt.Errorf("ghproxy: password: %w", err)
	}

	p := &Proxy{
		cfg:      cfg,
		password: base64.RawURLEncoding.EncodeToString(pw),
		roots:    roots,
		conns:    map[*trackedConn]struct{}{},
		done:     make(chan struct{}),
	}
	p.authWant = []byte(proxyUser + ":" + p.password)
	rawProxy := cfg.proxy
	if rawProxy == nil {
		rawProxy = func(u *url.URL) (*url.URL, error) {
			return http.ProxyFromEnvironment(&http.Request{URL: u})
		}
	}
	p.proxyFor = proxyenv.SafeProxyFor(rawProxy)
	// Resolve once for the GitHub hosts, so a bad setting fails here and
	// not on the first request.
	for _, h := range []string{hostGit, hostAPI, hostUploads} {
		if _, err := p.proxyFor(&url.URL{Scheme: "https", Host: h + ":443"}); err != nil {
			return nil, fmt.Errorf("ghproxy: %w", err)
		}
	}

	p.log = &lineLog{w: cfg.Log}
	p.log.addToken(cfg.Token)

	p.transport = p.newTransport()
	p.github = &authTransport{base: p.transport, token: &hostToken{read: cfg.ReadToken, log: p.log, tok: cfg.Token}}
	p.download = p.newDownloadTransport()
	p.forward = map[string]*httputil.ReverseProxy{
		hostGit:     p.newForwarder(hostGit, p.github),
		hostAPI:     p.newForwarder(hostAPI, p.github),
		hostUploads: p.newForwarder(hostUploads, p.github),
	}
	p.nodes = newNodeCache()
	p.rules = newLiveRules(cfg.Rules)

	// Without a listener, listen on 127.0.0.1 on a random port.
	ln := cfg.Listener
	if ln == nil {
		var err error
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, fmt.Errorf("ghproxy: listen: %w", err)
		}
	}
	p.ln = &trackingListener{Listener: ln, p: p}
	p.srv = &http.Server{
		Handler:           http.HandlerFunc(p.serveOuter),
		ReadHeaderTimeout: headerTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          log.New(p.log, "ghproxy: ", 0),
	}
	go p.srv.Serve(p.ln)
	go func() {
		select {
		case <-ctx.Done():
			p.Close()
		case <-p.done:
		}
	}()
	return p, nil
}

func upstreamRoots(cfg Config) (*x509.CertPool, error) {
	pool := cfg.roots
	if pool == nil {
		var err error
		pool, err = x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("ghproxy: system cert pool: %w", err)
		}
	}
	if cfg.ExtraCAFile != "" {
		pem, err := os.ReadFile(cfg.ExtraCAFile)
		if err != nil {
			return nil, fmt.Errorf("ghproxy: read extra CA file: %w", err)
		}
		pool = pool.Clone()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ghproxy: no certificates in %s", cfg.ExtraCAFile)
		}
	}
	return pool, nil
}

// validToken accepts printable ASCII without spaces, so the token cannot
// break a header.
func validToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// URL returns the proxy URL as the container must use it: host
// host.containers.internal, with the session password.
func (p *Proxy) URL() string {
	return fmt.Sprintf("http://%s:%s@%s:%d", proxyUser, p.password, containerHost, p.port())
}

// localURL is URL with 127.0.0.1 as host, for tests on the host.
func (p *Proxy) localURL() string {
	return fmt.Sprintf("http://%s:%s@127.0.0.1:%d", proxyUser, p.password, p.port())
}

func (p *Proxy) port() int {
	return p.ln.Addr().(*net.TCPAddr).Port
}

// Contribution returns the env the container needs. It sets only
// session.EnvGitHubProxy. The container package builds the git config
// from it, the gh wrapper in the image reads it.
func (p *Proxy) Contribution() session.Contribution {
	return session.Contribution{Env: map[string]string{session.EnvGitHubProxy: p.URL()}}
}

// Close stops the listener and closes all open connections. It is safe to
// call more than once.
func (p *Proxy) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		conns := make([]*trackedConn, 0, len(p.conns))
		for c := range p.conns {
			conns = append(conns, c)
		}
		p.mu.Unlock()
		close(p.done)

		err := p.srv.Close()
		for _, c := range conns {
			c.Close()
		}
		p.transport.CloseIdleConnections()

		waited := make(chan struct{})
		go func() { p.wg.Wait(); close(waited) }()
		select {
		case <-waited:
		case <-time.After(closeWait):
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			p.closeErr = fmt.Errorf("ghproxy: close: %w", err)
		}
	})
	return p.closeErr
}

// begin registers a long-running connection handler. It returns false if
// the proxy is closing.
func (p *Proxy) begin() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.wg.Add(1)
	return true
}

// serveOuter handles requests to the proxy itself.
func (p *Proxy) serveOuter(w http.ResponseWriter, r *http.Request) {
	if !p.authorized(r) {
		p.log.printf("ghproxy: auth-fail %s %s", clean(r.Method), clean(r.Host))
		w.Header().Set("Proxy-Authenticate", `Basic realm="stillsuit"`)
		http.Error(w, "stillsuit: GitHub proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	if r.Method != http.MethodConnect {
		p.log.printf("ghproxy: deny %s %s rule=connect-only", clean(r.Method), clean(r.Host))
		w.Header().Set("Allow", http.MethodConnect)
		http.Error(w, "stillsuit: the GitHub proxy supports only CONNECT (https), not plain HTTP proxying",
			http.StatusMethodNotAllowed)
		return
	}
	host, port, err := net.SplitHostPort(r.URL.Host)
	if err != nil || host == "" || port == "" {
		p.log.printf("ghproxy: deny CONNECT %s rule=connect-target", clean(r.URL.Host))
		http.Error(w, "stillsuit: CONNECT target must be host:port", http.StatusBadRequest)
		return
	}
	lh := strings.ToLower(host)
	if port == "443" && (lh == hostGit || lh == hostAPI || lh == hostUploads) {
		p.intercept(w, lh)
		return
	}
	p.tunnel(w, r, host, port)
}

// authorized checks Proxy-Authorization in constant time.
func (p *Proxy) authorized(r *http.Request) bool {
	scheme, cred, ok := strings.Cut(r.Header.Get("Proxy-Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Basic") {
		return false
	}
	dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cred))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(dec, p.authWant) == 1
}

// lineLog writes log lines and removes secrets from them.
type lineLog struct {
	mu      sync.Mutex
	w       io.Writer
	secrets []string
}

// addToken adds a token and its Basic form to the secrets. Earlier tokens
// stay. An empty or known one is ignored.
func (l *lineLog) addToken(tok string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if tok == "" || slices.Contains(l.secrets, tok) {
		return
	}
	l.secrets = append(l.secrets, tok, basicToken(tok))
}

func (l *lineLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := string(b)
	for _, sec := range l.secrets {
		s = strings.ReplaceAll(s, sec, "[redacted]")
	}
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	_, err := io.WriteString(l.w, s)
	return len(b), err
}

func (l *lineLog) printf(format string, args ...any) {
	fmt.Fprintf(l, format+"\n", args...)
}

// clean keeps log text on one printable ASCII line.
func clean(s string) string {
	if len(s) > 200 {
		s = s[:200]
	}
	return rules.ToPrintable(s)
}

// trackingListener remembers accepted connections so Close can close them,
// including hijacked ones.
type trackingListener struct {
	net.Listener
	p *Proxy
}

func (l *trackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc := &trackedConn{Conn: c, p: l.p}
	l.p.mu.Lock()
	if l.p.closed {
		l.p.mu.Unlock()
		c.Close()
		return nil, net.ErrClosed
	}
	l.p.conns[tc] = struct{}{}
	l.p.mu.Unlock()
	return tc, nil
}

type trackedConn struct {
	net.Conn
	p    *Proxy
	once sync.Once
	err  error
}

func (c *trackedConn) Close() error {
	c.once.Do(func() {
		c.p.mu.Lock()
		delete(c.p.conns, c)
		c.p.mu.Unlock()
		c.err = c.Conn.Close()
	})
	return c.err
}

// prefixConn returns bytes the HTTP server had already buffered before
// reading from the connection.
type prefixConn struct {
	net.Conn
	pre []byte
}

func (c *prefixConn) Read(b []byte) (int, error) {
	if len(c.pre) > 0 {
		n := copy(b, c.pre)
		c.pre = c.pre[n:]
		return n, nil
	}
	return c.Conn.Read(b)
}

// hijack takes over the client connection after a CONNECT and answers 200.
func hijack(w http.ResponseWriter) (net.Conn, error) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("hijack not supported")
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	var pre []byte
	if n := brw.Reader.Buffered(); n > 0 {
		b, _ := brw.Reader.Peek(n)
		pre = append([]byte(nil), b...)
	}
	conn.SetDeadline(time.Time{})
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		conn.Close()
		return nil, err
	}
	return &prefixConn{Conn: conn, pre: pre}, nil
}

func portString(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

// sameHost reports whether the Host header names want, with an optional
// :443.
func sameHost(h, want string) bool {
	h = strings.ToLower(h)
	h = strings.TrimSuffix(h, ":443")
	return h == want
}
