package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/mcpproxy"
	"stillsuit/internal/mcptoken"
	"stillsuit/internal/mcptoken/fakeoauth"
)

const mcpURL = "https://mcp.example.com/v2/mcp"

// mcpEnv is a start with a fake authorization server and a temp home.
type mcpEnv struct {
	t    *testing.T
	r    *recorder
	fake *fakeoauth.Server
	ca   string
}

func newMCPEnv(t *testing.T) *mcpEnv {
	t.Helper()
	fake := fakeoauth.New(t)
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, fake.CAPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &recorder{}
	r.home = t.TempDir()
	return &mcpEnv{t: t, r: r, fake: fake, ca: caFile}
}

// login writes the token file of name. expiresIn is the time left of the
// access token. refresh false leaves out the refresh token.
func (e *mcpEnv) login(name string, expiresIn time.Duration, refresh bool) mcptoken.Token {
	e.t.Helper()
	id, _ := e.fake.Register("http://127.0.0.1:1/callback")
	a, rt := e.fake.Issue(id, mcpURL)
	if !refresh {
		rt = ""
	}
	tok := mcptoken.Token{
		ServerURL: mcpURL, Resource: mcpURL, Issuer: e.fake.URL(),
		TokenEndpoint: e.fake.TokenEndpoint(), ClientID: id, AuthMethod: e.fake.AuthMethod(id),
		AccessToken: a, RefreshToken: rt, LoginAt: time.Now().Add(-time.Hour),
		ExpiresAt: time.Now().Add(expiresIn),
	}
	if err := mcptoken.NewStore(e.r.home, nil).Save(context.Background(), name, tok); err != nil {
		e.t.Fatal(err)
	}
	return tok
}

// start runs a session with the named servers, all with the same url.
func (e *mcpEnv) start(names ...string) (code int, err error, stderr string) {
	e.t.Helper()
	var servers []config.MCPServer
	for _, n := range names {
		servers = append(servers, config.MCPServer{Name: n, URL: mcpURL})
	}
	var out bytes.Buffer
	code, err = run(e.t.Context(), e.t.Context(), e.r.steps(e.t, newCA(e.t)), Options{
		ConfigDir: e.t.TempDir(), Home: e.r.home, ProjectDir: e.t.TempDir(),
		ProxyCAFile: e.ca, MCPServers: servers, Stderr: &out,
	})
	return code, err, out.String()
}

func TestMCPOfferedAndSkippedOrder(t *testing.T) {
	e := newMCPEnv(t)
	e.login("atlassian", time.Hour, true)
	code, err, stderr := e.start("atlassian", "other")
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	want := []string{
		"open log", "repo check", "preflight", "container sweep", "sweep", "session", "record",
		"ghtoken", "token", "ca", "image", "egress net", "holder", "aws", "mcp proxy", "claudedir", "proxy", "sshdir", "ssh filter", "control", "run", "dir record",
		"stopping", "close control", "rm stillsuit-test-2", "close ssh filter", "close proxy", "close mcp proxy", "rm holder", "close log",
	}
	if !reflect.DeepEqual(e.r.events, want) {
		t.Errorf("events:\n got %v\nwant %v", e.r.events, want)
	}
	if got := e.r.mcpConfig.Servers; len(got) != 1 || got[0].Name != "atlassian" || got[0].URL != mcpURL {
		t.Errorf("proxy servers: %+v", got)
	}
	if got := e.r.mcpConfig.HTTP.ProxyCAFile; got != e.ca {
		t.Errorf("proxy CA file %q, want %q", got, e.ca)
	}
	m := e.r.claudeMCP
	if m.Key != fakeMCPKey || m.KeyHeader != "X-Stillsuit-Key" || len(m.Servers) != 1 ||
		m.Servers[0].Name != "atlassian" || m.Servers[0].URL != "http://host.containers.internal:41234/mcp/atlassian" {
		t.Errorf("claudedir MCP: %+v", m)
	}
	for _, line := range []string{
		"stillsuit: MCP server other has no valid login, starting without it. Run: stillsuit login mcp other",
		"stillsuit: MCP servers: atlassian",
	} {
		if !strings.Contains(stderr, line+"\n") {
			t.Errorf("stderr lacks %q:\n%s", line, stderr)
		}
	}
	log := e.r.log.String()
	for _, line := range []string{"mcp: offer atlassian\n", "mcp: skip other no-login\n"} {
		if !strings.Contains(log, line) {
			t.Errorf("log lacks %q:\n%s", line, log)
		}
	}
}

func TestMCPSkipReasons(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(e *mcpEnv)
		reason string
		stderr string
	}{
		{"no file", func(e *mcpEnv) {}, "no-login", "has no valid login"},
		{"bad file", func(e *mcpEnv) {
			dir := mcptoken.Dir(e.r.home)
			os.MkdirAll(dir, 0o700)
			os.WriteFile(filepath.Join(dir, "a.json"), []byte("{"), 0o600)
		}, "no-login", "has no valid login"},
		{"other url", func(e *mcpEnv) {
			tok := e.login("a", time.Hour, true)
			tok.ServerURL = "https://other.example.com/mcp"
			mcptoken.NewStore(e.r.home, nil).Save(context.Background(), "a", tok)
		}, "no-login", "has no valid login"},
		{"expired without refresh token", func(e *mcpEnv) { e.login("a", time.Minute, false) }, "no-login", "has no valid login"},
		{"rejected grant", func(e *mcpEnv) {
			e.login("a", time.Minute, true)
			e.fake.Set(func(s *fakeoauth.Switches) { s.TokenStatus, s.TokenError = 400, "invalid_grant" })
		}, "no-login", "has no valid login"},
		{"5xx", func(e *mcpEnv) {
			e.login("a", time.Minute, true)
			e.fake.Set(func(s *fakeoauth.Switches) { s.TokenStatus = 503 })
		}, "refresh-http-503", "has no usable login (refresh-http-503)"},
		{"network error", func(e *mcpEnv) {
			e.login("a", time.Minute, true)
			e.fake.Close()
		}, "refresh-network", "has no usable login (refresh-network)"},
		{"lock error", func(e *mcpEnv) {
			e.login("a", time.Minute, true)
			lock := mcptoken.NewStore(e.r.home, nil).LockPath("a")
			os.Remove(lock)
			if err := os.Mkdir(lock, 0o700); err != nil {
				e.t.Fatal(err)
			}
		}, "token-error", "has no usable login (token-error)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newMCPEnv(t)
			tc.setup(e)
			code, err, stderr := e.start("a")
			if err != nil || code != 0 {
				t.Fatalf("a missing login must not end the start: code=%d err=%v", code, err)
			}
			if contains(e.r.events, "mcp proxy") {
				t.Error("proxy started without an offered server")
			}
			if len(e.r.claudeMCP.Servers) != 0 || e.r.claudeMCP.Key != "" {
				t.Errorf("claudedir MCP: %+v", e.r.claudeMCP)
			}
			if !strings.Contains(stderr, tc.stderr) || strings.Contains(stderr, "MCP servers:") {
				t.Errorf("stderr:\n%s", stderr)
			}
			if !strings.Contains(e.r.log.String(), "mcp: skip a "+tc.reason+"\n") {
				t.Errorf("log:\n%s", e.r.log.String())
			}
		})
	}
}

func TestMCPRefreshAtStart(t *testing.T) {
	e := newMCPEnv(t)
	old := e.login("a", 2*time.Minute, true)
	code, err, _ := e.start("a")
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if n := e.fake.Counts().Refreshes; n != 1 {
		t.Errorf("refreshes = %d, want 1", n)
	}
	if len(e.r.claudeMCP.Servers) != 1 {
		t.Fatalf("server not offered: %+v", e.r.claudeMCP)
	}
	got, err := mcptoken.NewStore(e.r.home, nil).Read("a", mcpURL)
	if err != nil || got.AccessToken == old.AccessToken {
		t.Fatalf("file not refreshed: %v", err)
	}
	log := e.r.log.String()
	if !strings.Contains(log, "mcp: refresh a ok expires ") {
		t.Errorf("log lacks the refresh line:\n%s", log)
	}
	// The scrubber knows the tokens of the file and of the refresh.
	for _, secret := range []string{old.AccessToken, old.RefreshToken, got.AccessToken, got.RefreshToken, fakeMCPKey} {
		if strings.Contains(log, secret) {
			t.Errorf("log holds a secret:\n%s", log)
		}
	}
}

func TestMCPFreshTokenIsNotRefreshed(t *testing.T) {
	e := newMCPEnv(t)
	e.login("a", time.Hour, true)
	if _, err, _ := e.start("a"); err != nil {
		t.Fatal(err)
	}
	if n := e.fake.Counts().Refreshes; n != 0 {
		t.Errorf("refreshes = %d, want 0", n)
	}
}

func TestMCPLogScrubsKeyAndTokens(t *testing.T) {
	e := newMCPEnv(t)
	tok := e.login("a", time.Hour, true)
	st := e.r.steps(t, newCA(t))
	st.startMCPProxy = func(c mcpproxy.Config) (mcpProxy, error) {
		c.OnSecret(fakeMCPKey)
		c.Log.Write([]byte("mcp: bad " + fakeMCPKey + " " + tok.AccessToken + " " + tok.RefreshToken + "\n"))
		return fakeMCPProxy{e.r}, nil
	}
	_, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: e.r.home, ProjectDir: t.TempDir(),
		ProxyCAFile: e.ca, MCPServers: []config.MCPServer{{Name: "a", URL: mcpURL}},
	})
	if err != nil {
		t.Fatal(err)
	}
	log := e.r.log.String()
	for _, s := range []string{fakeMCPKey, tok.AccessToken, tok.RefreshToken} {
		if strings.Contains(log, s) {
			t.Errorf("log holds %q:\n%s", s, log)
		}
	}
	if !strings.Contains(log, "mcp: bad [redacted] [redacted] [redacted]") {
		t.Errorf("log:\n%s", log)
	}
}

func TestMCPProxyListenFailureEndsStart(t *testing.T) {
	e := newMCPEnv(t)
	e.login("a", time.Hour, true)
	e.r.failAt = "mcp proxy"
	code, err, _ := e.start("a")
	if code != 1 || err == nil || !strings.Contains(err.Error(), "mcp proxy") {
		t.Fatalf("code=%d err=%v", code, err)
	}
	i := indexOf(e.r.events, "mcp proxy")
	if got, want := e.r.events[i+1:], []string{"stopping", "rm holder", "close log"}; !reflect.DeepEqual(got, want) {
		t.Errorf("cleanup:\n got %v\nwant %v", got, want)
	}
}
