package mcplogin

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"stillsuit/internal/mcptoken"
	"stillsuit/internal/mcptoken/fakeoauth"
)

// fakeMCP is a fake MCP server. It answers the probe and serves the
// protected resource metadata.
type fakeMCP struct {
	srv *httptest.Server

	mu sync.Mutex
	// mode is where the metadata is: "link" (the default) behind the
	// resource_metadata link of a 401, "path" at the well-known path with
	// the path of the server, "root" at the well-known root, "none"
	// nowhere, "redirect" a 302 at the well-known path, "stream" a probe
	// answered with an event stream that does not end and the metadata at
	// the well-known path.
	mode string
	// resource replaces the resource of the metadata.
	resource string
	issuer   string
	scopes   []string
	// probeDelay delays the answer to the probe.
	probeDelay time.Duration
	probes     int
}

const mcpPath = "/v2/mcp"

func newFakeMCP(t *testing.T, issuer string) *fakeMCP {
	t.Helper()
	m := &fakeMCP{issuer: issuer}
	m.srv = httptest.NewTLSServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.srv.Close)
	return m
}

// URL is the server URL of the config.
func (m *fakeMCP) URL() string { return m.srv.URL + mcpPath }

func (m *fakeMCP) set(f func(*fakeMCP)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f(m)
}

func (m *fakeMCP) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	mode, resource, issuer, scopes, delay := m.mode, m.resource, m.issuer, m.scopes, m.probeDelay
	if r.URL.Path == mcpPath {
		m.probes++
	}
	m.mu.Unlock()
	if mode == "" {
		mode = "link"
	}
	if resource == "" {
		resource = m.URL()
	}
	meta := func() {
		v := map[string]any{"resource": resource, "authorization_servers": []string{issuer}}
		if scopes != nil {
			v["scopes_supported"] = scopes
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.URL.Path == mcpPath:
		if delay > 0 {
			time.Sleep(delay)
		}
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "unexpected token", http.StatusBadRequest)
			return
		}
		if mode == "stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		if mode == "link" {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="mcp", resource_metadata="%s/meta%s"`, m.srv.URL, mcpPath))
		} else {
			w.Header().Set("WWW-Authenticate", `Bearer realm="mcp"`)
		}
		w.WriteHeader(http.StatusUnauthorized)
	case mode == "link" && r.URL.Path == "/meta"+mcpPath:
		meta()
	case (mode == "path" || mode == "stream") && r.URL.Path == "/.well-known/oauth-protected-resource"+mcpPath:
		meta()
	case mode == "root" && r.URL.Path == "/.well-known/oauth-protected-resource":
		meta()
	case mode == "redirect" && r.URL.Path == "/.well-known/oauth-protected-resource"+mcpPath:
		http.Redirect(w, r, "/meta"+mcpPath, http.StatusFound)
	default:
		http.NotFound(w, r)
	}
}

// browser is a stub of the browser opener.
type browser struct {
	t      *testing.T
	client *http.Client
	mu     sync.Mutex
	urls   []string
	// mode: "callback" follows the redirect to the callback, "none" does
	// nothing, "paste" follows the authorize redirect and writes the
	// address into the paste pipe.
	mode  string
	paste io.Writer
	// before runs before the real callback, with the callback URL.
	before func(callback *url.URL)
	// status is the status of the callback answer.
	status chan int
}

func newBrowser(t *testing.T, f *fakeoauth.Server) *browser {
	return &browser{
		t: t,
		client: &http.Client{
			Transport: &http.Transport{Proxy: nil, TLSClientConfig: tlsConfig(f)},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Timeout: 10 * time.Second,
		},
		mode:   "callback",
		status: make(chan int, 1),
	}
}

func (b *browser) open(u string) {
	b.mu.Lock()
	b.urls = append(b.urls, u)
	b.mu.Unlock()
	if b.mode == "none" {
		return
	}
	go func() {
		resp, err := b.client.Get(u)
		if err != nil {
			b.t.Errorf("authorize: %v", err)
			return
		}
		resp.Body.Close()
		back, err := url.Parse(resp.Header.Get("Location"))
		if err != nil || resp.StatusCode != http.StatusFound {
			b.t.Errorf("authorize: status %d, location %q", resp.StatusCode, resp.Header.Get("Location"))
			return
		}
		if b.mode == "paste" {
			io.WriteString(b.paste, back.String()+"\n")
			return
		}
		if b.before != nil {
			b.before(back)
		}
		resp, err = b.client.Get(back.String())
		if err != nil {
			b.t.Errorf("callback: %v", err)
			return
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		b.status <- resp.StatusCode
	}()
}

func (b *browser) url() *url.URL {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.urls) != 1 {
		b.t.Fatalf("browser opened %d URLs, want 1", len(b.urls))
	}
	u, err := url.Parse(b.urls[0])
	if err != nil {
		b.t.Fatal(err)
	}
	return u
}

type env struct {
	f      *fakeoauth.Server
	m      *fakeMCP
	b      *browser
	store  mcptoken.Store
	stderr *bytes.Buffer
	now    time.Time
	o      Options
}

func newEnv(t *testing.T) *env {
	t.Helper()
	f := fakeoauth.New(t)
	m := newFakeMCP(t, f.URL())
	b := newBrowser(t, f)
	home := t.TempDir()
	e := &env{f: f, m: m, b: b, stderr: &bytes.Buffer{}, now: time.Date(2026, 11, 18, 17, 0, 0, 0, time.UTC)}
	e.store = mcptoken.Store{Dir: filepath.Join(home, ".local", "state", "stillsuit", "mcp"), Home: home, LockWait: time.Second}
	e.o = Options{
		Name:   "atlassian",
		URL:    m.URL(),
		HTTP:   mcptoken.HTTPConfig{Roots: f.Roots(), Proxy: noProxy},
		Store:  e.store,
		Stderr: e.stderr,
		Open:   b.open,
		Now:    func() time.Time { return e.now },
		Wait:   10 * time.Second,
	}
	return e
}

func tlsConfig(f *fakeoauth.Server) *tls.Config {
	return &tls.Config{RootCAs: f.Roots()}
}

func noProxy(*url.URL) (*url.URL, error) { return nil, nil }

func (e *env) run(t *testing.T) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return Run(ctx, e.o)
}

// checkNoSecrets fails when text holds a token, a code or a secret of the
// fake.
func checkNoSecrets(t *testing.T, text string) {
	t.Helper()
	for _, p := range []string{"fake-code-", "fake-secret-", "fake-access-", "fake-refresh-"} {
		if strings.Contains(text, p) {
			t.Errorf("text holds a %s value: %s", p, text)
		}
	}
}

func TestLoginCallback(t *testing.T) {
	e := newEnv(t)
	e.m.set(func(m *fakeMCP) { m.scopes = []string{"read:jira-work", "write:jira-work", "offline_access"} })
	e.f.Set(func(s *fakeoauth.Switches) { s.Resource = e.m.URL(); s.Scope = "read:jira-work write:jira-work" })
	if err := e.run(t); err != nil {
		t.Fatalf("Run: %v\n%s", err, e.stderr)
	}
	if got := <-e.b.status; got != http.StatusOK {
		t.Errorf("callback status %d", got)
	}

	u := e.b.url()
	q := u.Query()
	if u.Scheme+"://"+u.Host+u.Path != e.f.URL()+fakeoauth.AuthorizePath {
		t.Errorf("authorize URL %s", u)
	}
	for k, want := range map[string]string{
		"response_type":         "code",
		"code_challenge_method": "S256",
		"prompt":                "consent",
		"resource":              e.m.URL(),
		"scope":                 "read:jira-work write:jira-work offline_access",
	} {
		if got := q.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if q.Get("state") == "" || q.Get("code_challenge") == "" {
		t.Errorf("no state or challenge: %s", u)
	}
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || redirect.Scheme != "http" || redirect.Hostname() != "localhost" || redirect.Path != "/callback" || redirect.Port() == "" {
		t.Errorf("redirect_uri %q", q.Get("redirect_uri"))
	}
	if !strings.Contains(e.stderr.String(), u.String()) {
		t.Errorf("stderr does not show the URL:\n%s", e.stderr)
	}

	tok, err := e.store.Read("atlassian", e.m.URL())
	if err != nil {
		t.Fatal(err)
	}
	if tok.ServerURL != e.m.URL() || tok.Resource != e.m.URL() || tok.Issuer != e.f.URL() || tok.TokenEndpoint != e.f.TokenEndpoint() {
		t.Errorf("token file %+v", tok)
	}
	if tok.ClientID == "" || tok.ClientSecret != "" || tok.AuthMethod != mcptoken.AuthNone {
		t.Errorf("client %q %q %q", tok.ClientID, tok.ClientSecret, tok.AuthMethod)
	}
	if !e.f.Valid(tok.AccessToken) || tok.RefreshToken == "" {
		t.Errorf("tokens not valid")
	}
	if !tok.LoginAt.Equal(e.now) || !tok.ExpiresAt.Equal(e.now.Add(time.Hour)) {
		t.Errorf("login_at %v, expires_at %v", tok.LoginAt, tok.ExpiresAt)
	}
	if tok.Scope != "read:jira-work write:jira-work" {
		t.Errorf("scope %q", tok.Scope)
	}
	reqs := e.f.Requests()
	if len(reqs) != 1 || reqs[0].GrantType != "authorization_code" || reqs[0].Resource != e.m.URL() || reqs[0].AuthStyle != "none" {
		t.Errorf("token requests %+v", reqs)
	}
	if c := e.f.Counts(); c.Registrations != 1 || c.Exchanges != 1 {
		t.Errorf("counts %+v", c)
	}
	out := e.stderr.String()
	if !strings.Contains(out, "Logged in to mcp server atlassian, the token is in ~/.local/state/stillsuit/mcp/atlassian.json\n") ||
		!strings.Contains(out, "consent page") {
		t.Errorf("stderr:\n%s", out)
	}
	if strings.Contains(out, pastePrompt) {
		t.Errorf("paste prompt without a terminal:\n%s", out)
	}
	checkNoSecrets(t, out)
	fi, err := os.Stat(e.store.Path("atlassian"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("token file mode: %v %v", fi, err)
	}
}

func TestLoginNoScopes(t *testing.T) {
	e := newEnv(t)
	if err := e.run(t); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if q := e.b.url().Query(); q.Has("scope") {
		t.Errorf("scope %q without scopes_supported", q.Get("scope"))
	}
	tok, err := e.store.Read("atlassian", e.m.URL())
	if err != nil || tok.Scope != "" {
		t.Errorf("token %+v %v", tok, err)
	}
}

func TestLoginNoExpiryNoRefresh(t *testing.T) {
	e := newEnv(t)
	e.f.Set(func(s *fakeoauth.Switches) { s.NoExpiry = true; s.NoRefreshToken = true })
	if err := e.run(t); err != nil {
		t.Fatalf("Run: %v", err)
	}
	tok, err := e.store.Read("atlassian", e.m.URL())
	if err != nil || !tok.ExpiresAt.IsZero() || tok.RefreshToken != "" {
		t.Errorf("token %+v %v", tok, err)
	}
}

func TestLoginSecret(t *testing.T) {
	for _, method := range []string{mcptoken.AuthBasic, mcptoken.AuthPost} {
		t.Run(method, func(t *testing.T) {
			e := newEnv(t)
			e.f.Set(func(s *fakeoauth.Switches) { s.Secret = true; s.AuthMethod = method })
			if err := e.run(t); err != nil {
				t.Fatalf("Run: %v", err)
			}
			tok, err := e.store.Read("atlassian", e.m.URL())
			if err != nil {
				t.Fatal(err)
			}
			if tok.ClientSecret == "" || tok.AuthMethod != method {
				t.Errorf("method %q, secret set %v", tok.AuthMethod, tok.ClientSecret != "")
			}
			checkNoSecrets(t, e.stderr.String())
		})
	}
}

// A registration that answers none with a secret is a public client. The
// secret is dropped.
func TestLoginNoneWithSecret(t *testing.T) {
	e := newEnv(t)
	e.f.Set(func(s *fakeoauth.Switches) { s.Secret = true; s.AuthMethod = mcptoken.AuthNone })
	if err := e.run(t); err != nil {
		t.Fatalf("Run: %v", err)
	}
	tok, err := e.store.Read("atlassian", e.m.URL())
	if err != nil {
		t.Fatal(err)
	}
	if tok.ClientSecret != "" || tok.AuthMethod != mcptoken.AuthNone {
		t.Errorf("method %q, secret set %v", tok.AuthMethod, tok.ClientSecret != "")
	}
	if reqs := e.f.Requests(); len(reqs) != 1 || reqs[0].AuthStyle != "none" {
		t.Errorf("token requests %+v", reqs)
	}
}

func TestLoginPaste(t *testing.T) {
	e := newEnv(t)
	pr, pw := io.Pipe()
	defer pw.Close()
	e.o.Paste = pr
	e.b.mode = "paste"
	// The bad lines come before the browser writes the good one.
	e.b.paste = pw
	e.o.Open = func(u string) {
		go func() {
			io.WriteString(pw, "not a url at all ::\n")
			io.WriteString(pw, "\n")
			io.WriteString(pw, "http://localhost:1/callback?code=x\n")
			io.WriteString(pw, "http://localhost:1/callback?state=wrong&code=x\n")
			e.b.open(u)
		}()
	}
	// The callback must not count, so the listener gets nothing.
	if err := e.run(t); err != nil {
		t.Fatalf("Run: %v\n%s", err, e.stderr)
	}
	out := e.stderr.String()
	if n := strings.Count(out, pastePrompt); n != 5 {
		t.Errorf("prompt shown %d times, want 5:\n%s", n, out)
	}
	for _, want := range []string{"no state and code or error", "its state does not match", "Logged in to mcp server atlassian"} {
		if !strings.Contains(out, want) {
			t.Errorf("stderr misses %q:\n%s", want, out)
		}
	}
	if _, err := e.store.Read("atlassian", e.m.URL()); err != nil {
		t.Error(err)
	}
	checkNoSecrets(t, out)
}

func TestLoginPasteError(t *testing.T) {
	e := newEnv(t)
	pr, pw := io.Pipe()
	defer pw.Close()
	e.o.Paste = pr
	e.b.mode = "paste"
	e.b.paste = pw
	e.f.Set(func(s *fakeoauth.Switches) { s.DenyAuthorize = true })
	err := e.run(t)
	if err == nil || !strings.Contains(err.Error(), "the login failed: access_denied") {
		t.Fatalf("Run: %v", err)
	}
	if e.f.Counts().Exchanges != 0 {
		t.Error("exchange after an error")
	}
}

func TestLoginPasteEOF(t *testing.T) {
	e := newEnv(t)
	e.o.Paste = strings.NewReader("")
	e.b.mode = "none"
	if err := e.run(t); !errors.Is(err, ErrAborted) {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(e.store.Path("atlassian")); !os.IsNotExist(err) {
		t.Errorf("token file after abort: %v", err)
	}
}

func TestLoginCallbackWinsOverPaste(t *testing.T) {
	e := newEnv(t)
	pr, pw := io.Pipe()
	defer pw.Close()
	e.o.Paste = pr
	if err := e.run(t); err != nil {
		t.Fatalf("Run: %v", err)
	}
	out := e.stderr.String()
	// The open prompt gets a line end before the result.
	if !strings.Contains(out, pastePrompt+"\nLogged in") {
		t.Errorf("stderr:\n%s", out)
	}
}

func TestLoginDiscovery(t *testing.T) {
	for _, mode := range []string{"link", "path", "root"} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t)
			e.m.set(func(m *fakeMCP) { m.mode = mode })
			if err := e.run(t); err != nil {
				t.Fatalf("Run: %v", err)
			}
		})
	}
}

// A probe answered with an event stream does not wait for its end.
func TestLoginProbeStream(t *testing.T) {
	e := newEnv(t)
	e.m.set(func(m *fakeMCP) { m.mode = "stream" })
	e.o.HTTPTimeout = 5 * time.Second
	start := time.Now()
	if err := e.run(t); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if d := time.Since(start); d >= e.o.HTTPTimeout {
		t.Errorf("login took %s", d)
	}
}

// Every request of the login goes over a connection from the dialer of
// the client, so the private address guard of go-sdk never applies.
func TestLoginDialer(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	dialed := map[net.Conn]bool{}
	e.o.HTTP.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err == nil {
			mu.Lock()
			dialed[c] = true
			mu.Unlock()
		}
		return c, err
	}
	var got, foreign int
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		c := info.Conn
		if tc, ok := c.(interface{ NetConn() net.Conn }); ok {
			c = tc.NetConn()
		}
		mu.Lock()
		defer mu.Unlock()
		got++
		if !dialed[c] {
			foreign++
		}
	}}
	ctx, cancel := context.WithTimeout(httptrace.WithClientTrace(context.Background(), trace), 20*time.Second)
	defer cancel()
	if err := Run(ctx, e.o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	// The probe, the resource metadata, the authorization server
	// metadata, the registration and the code exchange.
	if got != 5 || foreign != 0 {
		t.Errorf("%d requests, %d not on a dialed connection", got, foreign)
	}
}

// A cancel after the token file is written does not fail the login.
func TestLoginCancelAfterSave(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.o.Stderr = cancelWriter{w: e.stderr, cancel: cancel}
	if err := Run(ctx, e.o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("no cancel")
	}
	if _, err := e.store.Read("atlassian", e.m.URL()); err != nil {
		t.Fatal(err)
	}
}

// cancelWriter cancels when the line after the save is written.
type cancelWriter struct {
	w      io.Writer
	cancel context.CancelFunc
}

func (c cancelWriter) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("Logged in")) {
		c.cancel()
	}
	return c.w.Write(p)
}

func TestLoginResourceCase(t *testing.T) {
	e := newEnv(t)
	upper := "HTTPS://" + strings.ToUpper(strings.TrimPrefix(e.m.srv.URL, "https://")) + mcpPath
	e.m.set(func(m *fakeMCP) { m.resource = upper })
	if err := e.run(t); err != nil {
		t.Fatalf("Run: %v", err)
	}
	tok, err := e.store.Read("atlassian", e.m.URL())
	if err != nil || tok.Resource != upper {
		t.Errorf("token %+v %v", tok, err)
	}
	if got := e.b.url().Query().Get("resource"); got != upper {
		t.Errorf("resource %q", got)
	}
}

func TestLoginFailures(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*env)
		want  string
	}{
		{"discovery failed", func(e *env) { e.m.set(func(m *fakeMCP) { m.mode = "none" }) }, "found no protected resource metadata"},
		{"metadata redirect not followed", func(e *env) { e.m.set(func(m *fakeMCP) { m.mode = "redirect" }) }, "answered HTTP 302"},
		{"server down", func(e *env) { e.m.srv.Close() }, "cannot reach"},
		{"resource mismatch", func(e *env) { e.m.set(func(m *fakeMCP) { m.resource = "https://other.example.com/v2/mcp" }) },
			`the resource "https://other.example.com/v2/mcp" of the protected resource metadata does not match the url "` + e0URL},
		{"path differs", func(e *env) { e.m.set(func(m *fakeMCP) { m.resource = m.URL() + "/" }) }, "does not match the url"},
		{"http authorization server", func(e *env) { e.m.set(func(m *fakeMCP) { m.issuer = "http://127.0.0.1:1" }) }, "not an https URL"},
		{"no registration endpoint", func(e *env) { e.f.Set(func(s *fakeoauth.Switches) { s.NoRegistration = true }) }, "no registration endpoint"},
		{"no PKCE", func(e *env) { e.f.Set(func(s *fakeoauth.Switches) { s.NoPKCE = true }) }, "PKCE"},
		{"registration failed", func(e *env) {
			e.f.Set(func(s *fakeoauth.Switches) { s.RegisterStatus = http.StatusBadRequest })
		}, "the registration failed: invalid_client_metadata"},
		{"registration 500", func(e *env) {
			e.f.Set(func(s *fakeoauth.Switches) { s.RegisterStatus = http.StatusInternalServerError })
		}, "answered HTTP 500"},
		{"provider error", func(e *env) { e.f.Set(func(s *fakeoauth.Switches) { s.DenyAuthorize = true }) }, "the login failed: access_denied"},
		{"exchange failed", func(e *env) {
			e.f.Set(func(s *fakeoauth.Switches) { s.TokenStatus = http.StatusBadRequest; s.TokenError = "invalid_grant" })
		}, "the code exchange failed: the token endpoint answered invalid_grant"},
		{"no access token", func(e *env) { e.f.Set(func(s *fakeoauth.Switches) { s.NoAccessToken = true }) }, "bad answer"},
		{"wrong resource at exchange", func(e *env) {
			e.f.Set(func(s *fakeoauth.Switches) { s.Resource = "https://elsewhere.example.com" })
		}, "invalid_target"},
		{"timeout", func(e *env) { e.b.mode = "none"; e.o.Wait = 50 * time.Millisecond }, "no answer from the browser after 50ms"},
		{"http timeout", func(e *env) {
			e.m.set(func(m *fakeMCP) { m.probeDelay = 300 * time.Millisecond })
			e.o.HTTPTimeout = 50 * time.Millisecond
		}, "no answer in time"},
		{"token file", func(e *env) {
			os.MkdirAll(filepath.Dir(e.store.Dir), 0o700)
			os.WriteFile(e.store.Dir, nil, 0o600)
		}, "cannot write the token file"},
		{"listener", func(e *env) {
			e.o.Listen = func(string, string) (net.Listener, error) { return nil, errors.New("no sockets here") }
		}, "cannot start the callback listener on 127.0.0.1: no sockets here"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			tc.setup(e)
			want := strings.ReplaceAll(tc.want, e0URL, e.m.URL())
			err := e.run(t)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Run: %v\nwant %q", err, want)
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, ErrAborted) {
				t.Errorf("error %v", err)
			}
			checkNoSecrets(t, err.Error()+e.stderr.String())
			if _, serr := os.Stat(e.store.Path("atlassian")); serr == nil {
				t.Error("token file after a failed login")
			}
		})
	}
}

// e0URL stands for the URL of the fake MCP server in the wanted texts.
const e0URL = "<mcp-url>"

func TestLoginErrorDescription(t *testing.T) {
	e := newEnv(t)
	e.b.mode = "none"
	e.o.Open = func(u string) {
		go func() {
			q, _ := url.Parse(u)
			back, _ := url.Parse(q.Query().Get("redirect_uri"))
			v := url.Values{"state": {q.Query().Get("state")}, "error": {"access_denied\x1b[31m"}, "error_description": {"The user said no.\n\x07Bye ünicode"}}
			back.RawQuery = v.Encode()
			resp, err := e.b.client.Get(back.String())
			if err == nil {
				resp.Body.Close()
			}
		}()
	}
	err := e.run(t)
	if err == nil || err.Error() != "mcp server atlassian: the login failed: access_denied[31m: The user said no.Bye nicode" {
		t.Fatalf("Run: %q", err)
	}
}

func TestCallbackRequests(t *testing.T) {
	e := newEnv(t)
	type check struct {
		name   string
		method string
		path   string
		query  func(state string) url.Values
		want   int
	}
	checks := []check{
		{"no state", "GET", "/callback", func(string) url.Values { return url.Values{"code": {"x"}} }, 400},
		{"wrong state", "GET", "/callback", func(string) url.Values { return url.Values{"state": {"wrong"}, "code": {"x"}} }, 400},
		{"no state with error", "GET", "/callback", func(string) url.Values { return url.Values{"error": {"access_denied"}} }, 400},
		{"wrong state with error", "GET", "/callback", func(string) url.Values { return url.Values{"state": {"x"}, "error": {"access_denied"}} }, 400},
		{"right state, no code", "GET", "/callback", func(s string) url.Values { return url.Values{"state": {s}} }, 400},
		{"other path", "GET", "/other", func(s string) url.Values { return url.Values{"state": {s}, "code": {"x"}} }, 404},
		{"root", "GET", "/", func(string) url.Values { return nil }, 404},
		{"post", "POST", "/callback", func(s string) url.Values { return url.Values{"state": {s}, "code": {"x"}} }, 404},
	}
	e.b.before = func(back *url.URL) {
		state := back.Query().Get("state")
		for _, c := range checks {
			u := *back
			u.Path = c.path
			u.RawQuery = c.query(state).Encode()
			for _, host := range []string{"127.0.0.1", "[::1]"} {
				u.Host = host + ":" + back.Port()
				req, _ := http.NewRequest(c.method, u.String(), nil)
				resp, err := e.b.client.Do(req)
				if err != nil {
					if host == "[::1]" {
						continue // no IPv6 loopback on this host
					}
					t.Errorf("%s: %v", c.name, err)
					continue
				}
				resp.Body.Close()
				if resp.StatusCode != c.want {
					t.Errorf("%s on %s: status %d, want %d", c.name, host, resp.StatusCode, c.want)
				}
			}
		}
	}
	if err := e.run(t); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := <-e.b.status; got != 200 {
		t.Errorf("valid callback %d", got)
	}
	if e.f.Counts().Exchanges != 1 {
		t.Errorf("counts %+v", e.f.Counts())
	}
}

func TestCallbackClosesAfterFirst(t *testing.T) {
	e := newEnv(t)
	var back *url.URL
	e.b.before = func(u *url.URL) { back = u }
	if err := e.run(t); err != nil {
		t.Fatalf("Run: %v", err)
	}
	<-e.b.status
	if _, err := e.b.client.Get(back.String()); err == nil {
		t.Error("the listener still answers after the login")
	}
}

// listenScript wraps net.Listen. tcp6 fails with fail6.
type listenScript struct {
	mu    sync.Mutex
	fail6 error
	calls []string
}

func (l *listenScript) listen(network, addr string) (net.Listener, error) {
	l.mu.Lock()
	l.calls = append(l.calls, network+" "+addr)
	l.mu.Unlock()
	if network == "tcp6" {
		return nil, &net.OpError{Op: "listen", Net: network, Err: os.NewSyscallError("bind", l.fail6)}
	}
	return net.Listen(network, addr)
}

// A port taken on ::1 and a host without IPv6 loopback both give a
// listener on 127.0.0.1 only.
func TestCallbackIPv4Only(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EADDRINUSE, syscall.EADDRNOTAVAIL, syscall.EAFNOSUPPORT} {
		t.Run(errno.Error(), func(t *testing.T) {
			e := newEnv(t)
			ls := &listenScript{fail6: errno}
			e.o.Listen = ls.listen
			if err := e.run(t); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if len(ls.calls) != 2 {
				t.Errorf("calls %v", ls.calls)
			}
		})
	}
}

func TestLoginCancel(t *testing.T) {
	e := newEnv(t)
	e.b.mode = "none"
	ctx, cancel := context.WithCancel(context.Background())
	e.o.Open = func(string) { cancel() }
	if err := Run(ctx, e.o); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run: %v", err)
	}
}

func TestReLogin(t *testing.T) {
	e := newEnv(t)
	if err := e.run(t); err != nil {
		t.Fatal(err)
	}
	first, _ := e.store.Read("atlassian", e.m.URL())
	<-e.b.status

	// A failed login keeps the file.
	e.b = newBrowser(t, e.f)
	e.o.Open = e.b.open
	e.f.Set(func(s *fakeoauth.Switches) { s.DenyAuthorize = true })
	if err := e.run(t); err == nil {
		t.Fatal("login did not fail")
	}
	kept, err := e.store.Read("atlassian", e.m.URL())
	if err != nil || kept.AccessToken != first.AccessToken {
		t.Fatalf("file changed after a failed login: %v", err)
	}

	// A new login with a valid token runs the full flow with a new client.
	e.b = newBrowser(t, e.f)
	e.o.Open = e.b.open
	e.f.Set(func(s *fakeoauth.Switches) { s.DenyAuthorize = false })
	e.now = e.now.Add(time.Minute)
	if err := e.run(t); err != nil {
		t.Fatal(err)
	}
	second, _ := e.store.Read("atlassian", e.m.URL())
	if second.ClientID == first.ClientID || second.AccessToken == first.AccessToken || !second.LoginAt.After(first.LoginAt) {
		t.Errorf("second login did not replace the first")
	}
	if c := e.f.Counts(); c.Registrations != 3 {
		t.Errorf("counts %+v", c)
	}
}
