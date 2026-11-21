package mcpproxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"stillsuit/internal/mcpproxy/fakemcp"
	"stillsuit/internal/mcptoken"
	"stillsuit/internal/mcptoken/fakeoauth"
)

const testName = "atlassian"

var testStart = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

// syncBuffer is a bytes.Buffer that is safe for concurrent use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// env is a proxy with one server, a fake MCP server, a fake
// authorization server, a token store in a temp home and a clock that
// tests move.
type env struct {
	t     *testing.T
	oauth *fakeoauth.Server
	mcp   *fakemcp.Server
	store mcptoken.Store
	log   *syncBuffer
	src   *mcptoken.Source
	proxy *Proxy

	mu  sync.Mutex
	now time.Time
	// secrets are all secrets the tests saw, to check that none leaks.
	secrets []string
	// texts are the answer bodies and errors the tests saw.
	texts []string
}

type envOpt struct {
	// noLogin starts without a token file.
	noLogin bool
	// lockWait is the lock wait of the store. Zero means 2 seconds.
	lockWait time.Duration
	// cfg changes the proxy config before Start.
	cfg func(*env, *Config)
}

func newEnv(t *testing.T, o envOpt) *env {
	t.Helper()
	e := &env{t: t, oauth: fakeoauth.New(t), log: &syncBuffer{}, now: testStart}
	e.mcp = fakemcp.New(t, e.oauth.Valid)
	home := t.TempDir()
	if o.lockWait == 0 {
		o.lockWait = 2 * time.Second
	}
	e.store = mcptoken.Store{Dir: mcptoken.Dir(home), Home: home, LockWait: o.lockWait, LockPoll: 5 * time.Millisecond}
	if !o.noLogin {
		e.login()
	}
	client, err := mcptoken.NewClient(mcptoken.HTTPConfig{Roots: e.roots()})
	if err != nil {
		t.Fatal(err)
	}
	e.src = mcptoken.NewSource(mcptoken.SourceConfig{
		Name: testName, URL: e.mcp.URL(), Store: e.store, Client: client, Log: e.log, Now: e.clock,
		OnSecret: func(x string) { e.remember(x) },
	})
	cfg := Config{
		Servers:  []Server{{Name: testName, URL: e.mcp.URL(), Source: e.src}},
		HTTP:     mcptoken.HTTPConfig{Roots: e.roots()},
		Log:      e.log,
		OnSecret: func(x string) { e.remember(x) },
	}
	if o.cfg != nil {
		o.cfg(e, &cfg)
	}
	p, err := Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	e.proxy = p
	return e
}

// roots trusts both fake servers.
func (e *env) roots() *x509.CertPool {
	p := e.oauth.Roots()
	p.AppendCertsFromPEM(e.mcp.CAPEM())
	return p
}

func (e *env) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
}

func (e *env) remember(xs ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, x := range xs {
		if x != "" {
			e.secrets = append(e.secrets, x)
		}
	}
}

func (e *env) seen(texts ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.texts = append(e.texts, texts...)
}

// login writes a token file as a login would, with a token that expires
// in one hour.
func (e *env) login() mcptoken.Token {
	e.t.Helper()
	id, secret := e.oauth.Register("http://127.0.0.1:1/callback")
	a, r := e.oauth.Issue(id, e.mcp.URL())
	tok := mcptoken.Token{
		ServerURL:     e.mcp.URL(),
		Resource:      e.mcp.URL(),
		Issuer:        e.oauth.URL(),
		TokenEndpoint: e.oauth.TokenEndpoint(),
		ClientID:      id,
		ClientSecret:  secret,
		AuthMethod:    e.oauth.AuthMethod(id),
		AccessToken:   a,
		RefreshToken:  r,
		ExpiresAt:     e.clock().Add(time.Hour),
		LoginAt:       e.clock(),
	}
	e.remember(a, r, secret)
	if err := e.store.Save(context.Background(), testName, tok); err != nil {
		e.t.Fatal(err)
	}
	return tok
}

func (e *env) base() string {
	return fmt.Sprintf("http://127.0.0.1:%d", e.proxy.Port())
}

// req is one request to the proxy.
type req struct {
	method string
	path   string
	// key is the session key. "-" sends none. Empty sends the right one.
	key    string
	header http.Header
	body   io.Reader
}

// do sends a request to the proxy and returns the answer with its body
// read.
func (e *env) do(r req) (*http.Response, string) {
	e.t.Helper()
	res := e.open(context.Background(), r)
	b, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil {
		e.t.Fatalf("read body: %v", err)
	}
	e.seen(string(b))
	return res, string(b)
}

// open sends a request to the proxy and returns the answer with its body
// open.
func (e *env) open(ctx context.Context, r req) *http.Response {
	e.t.Helper()
	if r.method == "" {
		r.method = http.MethodPost
	}
	if r.path == "" {
		r.path = "/mcp/" + testName
	}
	if r.body == nil && r.method == http.MethodPost {
		r.body = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	}
	hr, err := http.NewRequestWithContext(ctx, r.method, e.base()+r.path, r.body)
	if err != nil {
		e.t.Fatal(err)
	}
	for k, v := range r.header {
		hr.Header[k] = v
	}
	switch r.key {
	case "":
		hr.Header.Set(KeyHeader, e.proxy.Key())
	case "-":
	default:
		hr.Header.Set(KeyHeader, r.key)
	}
	c := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	res, err := c.Do(hr)
	if err != nil {
		e.t.Fatalf("%s %s: %v", r.method, r.path, err)
	}
	return res
}

// raw writes the request text to the proxy and reads the answer. It sends
// targets the HTTP client would change.
func (e *env) raw(text string) (*http.Response, string) {
	e.t.Helper()
	c, err := net.Dial("tcp", e.base()[len("http://"):])
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, text); err != nil {
		e.t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		e.t.Fatalf("read answer: %v", err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	e.seen(string(b))
	return res, string(b)
}

// checkFail checks a proxy answer: status, text/plain and the prefix.
func (e *env) checkFail(res *http.Response, body string, status int, want string) {
	e.t.Helper()
	if res.StatusCode != status {
		e.t.Errorf("status %d, want %d, body %q", res.StatusCode, status, body)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		e.t.Errorf("Content-Type %q", ct)
	}
	if !strings.HasPrefix(body, "stillsuit: MCP proxy") {
		e.t.Errorf("body %q", body)
	}
	if !strings.Contains(body, want) {
		e.t.Errorf("body %q does not contain %q", body, want)
	}
	for _, k := range []string{"Www-Authenticate", "Set-Cookie"} {
		if _, ok := res.Header[k]; ok {
			e.t.Errorf("answer has %s", k)
		}
	}
}

// logHas fails unless the log has the line.
func (e *env) logHas(line string) {
	e.t.Helper()
	for _, l := range strings.Split(e.log.String(), "\n") {
		if l == line {
			return
		}
	}
	e.t.Errorf("log has no line %q:\n%s", line, e.log.String())
}

// checkNoLeak fails when a token, a secret or the key is in the log, a
// body or an error.
func (e *env) checkNoLeak() {
	e.t.Helper()
	e.mu.Lock()
	secrets := append([]string{e.proxy.Key()}, e.secrets...)
	texts := append([]string{e.log.String()}, e.texts...)
	e.mu.Unlock()
	for _, x := range secrets {
		for _, text := range texts {
			if strings.Contains(text, x) {
				e.t.Errorf("secret %q leaked into %q", x, text)
			}
		}
	}
	for _, text := range texts {
		for _, p := range []string{"fake-access-", "fake-refresh-", "fake-secret-", "fake-code-"} {
			if strings.Contains(text, p) {
				e.t.Errorf("a %s value leaked into %q", p, text)
			}
		}
	}
}

// requests returns the requests the fake MCP server got.
func (e *env) requests() []fakemcp.Request {
	return e.mcp.Requests()
}

// connectProxy is a fake upstream proxy. It tunnels CONNECT and records
// the targets.
type connectProxy struct {
	*httptest.Server
	mu  sync.Mutex
	got []string
}

func newConnectProxy(t *testing.T) *connectProxy {
	t.Helper()
	p := &connectProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		p.mu.Lock()
		p.got = append(p.got, r.Host)
		p.mu.Unlock()
		up, err := net.Dial("tcp", r.Host)
		if err != nil {
			http.Error(w, "dial", http.StatusBadGateway)
			return
		}
		defer up.Close()
		w.WriteHeader(http.StatusOK)
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		go func() {
			io.Copy(up, brw)
			up.Close()
		}()
		io.Copy(conn, up)
	}))
	t.Cleanup(p.Server.Close)
	return p
}

func (p *connectProxy) targets() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.got...)
}

// handlers returns the number of running handlers.
func (p *Proxy) handlers() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active
}
