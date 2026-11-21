package mcpproxy

import (
	"bufio"
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stillsuit/internal/mcpproxy/fakemcp"
	"stillsuit/internal/mcptoken"
	"stillsuit/internal/mcptoken/fakeoauth"
)

func TestListener(t *testing.T) {
	e := newEnv(t, envOpt{})
	addr := e.proxy.ln.Addr().(*net.TCPAddr)
	if !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) || addr.Port == 0 {
		t.Errorf("listens on %s", addr)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(e.proxy.Key()) {
		t.Errorf("key %q is not 64 lowercase hex characters", e.proxy.Key())
	}
	want := fmt.Sprintf("http://host.containers.internal:%d/mcp/atlassian", addr.Port)
	if got := e.proxy.URL(testName); got != want {
		t.Errorf("URL = %s, want %s", got, want)
	}
	e2 := newEnv(t, envOpt{})
	if e2.proxy.Key() == e.proxy.Key() {
		t.Error("two proxies share a key")
	}
}

func TestStartRefusesBadServer(t *testing.T) {
	src := mcptoken.NewSource(mcptoken.SourceConfig{Name: "a"})
	servers := []Server{{Name: "a", URL: "http://mcp.example.com/mcp", Source: src}}
	if p, err := Start(Config{Servers: servers}); err == nil {
		p.Close()
		t.Errorf("Start(%+v) works", servers)
	}
}

func TestAllow(t *testing.T) {
	e := newEnv(t, envOpt{})
	res, body := e.do(req{})
	if res.StatusCode != http.StatusOK || body != `{"jsonrpc":"2.0","id":1,"result":{}}` {
		t.Fatalf("status %d, body %q", res.StatusCode, body)
	}
	if got := res.Header.Get("Mcp-Session-Id"); got != fakemcp.SessionID {
		t.Errorf("Mcp-Session-Id %q", got)
	}
	res, _ = e.do(req{method: http.MethodDelete})
	if res.StatusCode != http.StatusNoContent {
		t.Errorf("DELETE status %d", res.StatusCode)
	}
	e.logHas("mcp: allow POST atlassian 200")
	e.logHas("mcp: allow DELETE atlassian 204")
	if n := e.oauth.Counts().Refreshes; n != 0 {
		t.Errorf("%d refreshes", n)
	}
	e.checkNoLeak()
}

func TestKey(t *testing.T) {
	e := newEnv(t, envOpt{})
	key := e.proxy.Key()
	for _, c := range []struct {
		name   string
		key    string
		header http.Header
		reason string
	}{
		{"missing", "-", nil, "no-key"},
		{"empty", "-", http.Header{KeyHeader: {""}}, "bad-key"},
		{"wrong", strings.Repeat("0", 64), nil, "bad-key"},
		{"upper case", strings.ToUpper(key), nil, "bad-key"},
		{"prefix", key[:63], nil, "bad-key"},
		{"longer", key + "0", nil, "bad-key"},
		{"twice", "-", http.Header{KeyHeader: {key, key}}, "bad-key"},
		{"in Authorization", "-", http.Header{"Authorization": {"Bearer " + key}}, "no-key"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := e.log.String()
			res, body := e.do(req{key: c.key, header: c.header})
			e.checkFail(res, body, http.StatusForbidden, "missing or wrong session key")
			if got := strings.TrimPrefix(e.log.String(), before); got != "mcp: deny POST atlassian "+c.reason+"\n" {
				t.Errorf("log %q", got)
			}
		})
	}
	// The key is checked before the path and the method.
	before := e.log.String()
	res, body := e.do(req{key: "-", method: http.MethodPut, path: "/nothing"})
	e.checkFail(res, body, http.StatusForbidden, "session key")
	if got := strings.TrimPrefix(e.log.String(), before); got != "mcp: deny PUT - no-key\n" {
		t.Errorf("log %q", got)
	}
	if n := len(e.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
	e.checkNoLeak()
}

func TestPaths(t *testing.T) {
	e := newEnv(t, envOpt{})
	for _, target := range []string{
		"/mcp/atlassian/",
		"/mcp/atlassian/x",
		"/mcp/atlassian?x=1",
		"/mcp/atlassian?",
		"/mcp/atlassian#x",
		"/mcp/atlassian/..",
		"/mcp/other",
		"/mcp/",
		"/mcp",
		"/",
		"/MCP/atlassian",
		"/mcp/%61tlassian",
		"//mcp/atlassian",
		"/v2/mcp",
		"/.well-known/oauth-protected-resource",
		"/.well-known/oauth-protected-resource/mcp/atlassian",
		"/.well-known/oauth-authorization-server",
		"/mcp/atlassian/.well-known/oauth-protected-resource",
		"http://127.0.0.1/mcp/atlassian",
	} {
		t.Run(target, func(t *testing.T) {
			before := e.log.String()
			res, body := e.raw("POST " + target + " HTTP/1.1\r\nHost: 127.0.0.1\r\n" + KeyHeader + ": " + e.proxy.Key() +
				"\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}")
			e.checkFail(res, body, http.StatusNotFound, "unknown path")
			if got := strings.TrimPrefix(e.log.String(), before); got != "mcp: deny POST - not-found\n" {
				t.Errorf("log %q", got)
			}
		})
	}
	if n := len(e.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
	// The exact path works the same way.
	res, _ := e.raw("POST /mcp/atlassian HTTP/1.1\r\nHost: 127.0.0.1\r\n" + KeyHeader + ": " + e.proxy.Key() +
		"\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}")
	if res.StatusCode != http.StatusOK {
		t.Errorf("exact path status %d", res.StatusCode)
	}
}

func TestMethods(t *testing.T) {
	e := newEnv(t, envOpt{})
	for _, m := range []string{http.MethodPut, http.MethodPatch, http.MethodOptions, http.MethodHead, "TRACE", "PROPFIND"} {
		t.Run(m, func(t *testing.T) {
			logged := m
			if m == "PROPFIND" {
				logged = "other"
			}
			before := e.log.String()
			res, body := e.do(req{method: m})
			if res.StatusCode != http.StatusMethodNotAllowed {
				t.Errorf("status %d", res.StatusCode)
			}
			if m != http.MethodHead {
				e.checkFail(res, body, http.StatusMethodNotAllowed, "method not allowed")
			}
			if got := res.Header.Get("Allow"); got != "POST, GET, DELETE" {
				t.Errorf("Allow %q", got)
			}
			if got := strings.TrimPrefix(e.log.String(), before); got != "mcp: deny "+logged+" atlassian method\n" {
				t.Errorf("log %q", got)
			}
		})
	}
	if n := len(e.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
}

func TestRequestHeaders(t *testing.T) {
	e := newEnv(t, envOpt{})
	tok, err := e.store.Read(testName, e.mcp.URL())
	if err != nil {
		t.Fatal(err)
	}
	drop := http.Header{
		"Authorization":       {"Bearer client-token"},
		"Cookie":              {"a=b"},
		"Forwarded":           {"for=1.2.3.4"},
		"X-Forwarded-For":     {"1.2.3.4"},
		"X-Forwarded-Host":    {"evil.example"},
		"X-Forwarded-Proto":   {"http"},
		"X-Forwarded-Other":   {"x"},
		"Proxy-Authorization": {"Basic eDp5"},
		"Proxy-Connection":    {"keep-alive"},
		"Proxy-Other":         {"x"},
		"Keep-Alive":          {"timeout=5"},
		"Te":                  {"trailers"},
		"Trailer":             {"X-Late"},
		"Upgrade":             {"websocket"},
		"Connection":          {"X-Hop, Upgrade"},
		"X-Hop":               {"1"},
	}
	pass := http.Header{
		"Mcp-Session-Id":       {fakemcp.SessionID},
		"Mcp-Protocol-Version": {"2025-06-18"},
		"Accept":               {"application/json, text/event-stream"},
		"Last-Event-Id":        {"7"},
		"Content-Type":         {"application/json"},
		"User-Agent":           {"claude-code/2.0"},
		"X-Other":              {"a", "b"},
	}
	h := http.Header{}
	for k, v := range drop {
		h[k] = v
	}
	for k, v := range pass {
		h[k] = v
	}
	res, body := e.do(req{header: h})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d, body %q", res.StatusCode, body)
	}
	rs := e.requests()
	if len(rs) != 1 {
		t.Fatalf("%d requests", len(rs))
	}
	got := rs[0]
	if got.Method != http.MethodPost || got.URI != fakemcp.Path || got.Host != e.mcp.Host() {
		t.Errorf("request %s %s Host %s", got.Method, got.URI, got.Host)
	}
	if a := got.Header.Values("Authorization"); len(a) != 1 || a[0] != "Bearer "+tok.AccessToken {
		t.Errorf("Authorization %q", a)
	}
	for k := range drop {
		if k == "Authorization" {
			continue
		}
		if v, ok := got.Header[k]; ok {
			t.Errorf("%s passed: %q", k, v)
		}
	}
	if _, ok := got.Header[KeyHeader]; ok {
		t.Errorf("%s passed", KeyHeader)
	}
	for k, v := range pass {
		if g := got.Header.Values(k); strings.Join(g, "|") != strings.Join(v, "|") {
			t.Errorf("%s = %q, want %q", k, g, v)
		}
	}
	if string(got.Body) != `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` {
		t.Errorf("body %q", got.Body)
	}
	e.checkNoLeak()
}

// The proxy does not send the Go default User-Agent.
func TestNoDefaultUserAgent(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.raw("POST /mcp/atlassian HTTP/1.1\r\nHost: 127.0.0.1\r\n" + KeyHeader + ": " + e.proxy.Key() +
		"\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}")
	rs := e.requests()
	if len(rs) != 1 || rs[0].Header.Get("User-Agent") != "" {
		t.Errorf("requests %+v", rs)
	}
}

func TestResponseHeaders(t *testing.T) {
	e := newEnv(t, envOpt{})
	res, _ := e.do(req{})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
	for _, k := range []string{"Www-Authenticate", "Set-Cookie"} {
		if v, ok := res.Header[k]; ok {
			t.Errorf("%s passed: %q", k, v)
		}
	}
	if res.Header.Get("Mcp-Session-Id") != fakemcp.SessionID || res.Header.Get("Content-Type") != "application/json" {
		t.Errorf("headers %v", res.Header)
	}
}

func TestCopyResponseHeader(t *testing.T) {
	src := http.Header{
		"Www-Authenticate":   {"Bearer"},
		"Set-Cookie":         {"a=b"},
		"Connection":         {"X-Hop"},
		"X-Hop":              {"1"},
		"Keep-Alive":         {"timeout=5"},
		"Proxy-Authenticate": {"Basic"},
		"Upgrade":            {"h2c"},
		"Trailer":            {"X-Late"},
		"Mcp-Session-Id":     {"s"},
		"Content-Type":       {"text/event-stream"},
	}
	dst := http.Header{}
	copyResponseHeader(dst, src)
	if len(dst) != 2 || dst.Get("Mcp-Session-Id") != "s" || dst.Get("Content-Type") != "text/event-stream" {
		t.Errorf("copied %v", dst)
	}
}

// Statuses other than 401 and 3xx pass as they are, 403 included.
func TestStatusPasses(t *testing.T) {
	e := newEnv(t, envOpt{})
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusNotAcceptable,
		http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusAccepted} {
		e.mcp.Set(func(s *fakemcp.Switches) { s.Status = status })
		res, body := e.do(req{})
		if res.StatusCode != status || body != "forced status\n" {
			t.Errorf("status %d, want %d, body %q", res.StatusCode, status, body)
		}
		if _, ok := res.Header["Www-Authenticate"]; ok {
			t.Errorf("%d: WWW-Authenticate passed", status)
		}
		e.logHas(fmt.Sprintf("mcp: allow POST atlassian %d", status))
	}
	if n := e.oauth.Counts().Refreshes; n != 0 {
		t.Errorf("%d refreshes", n)
	}
}

// An upstream 401 becomes 502 and drops the token. The next request
// refreshes and works.
func Test401ThenRefresh(t *testing.T) {
	e := newEnv(t, envOpt{})
	first, err := e.store.Read(testName, e.mcp.URL())
	if err != nil {
		t.Fatal(err)
	}
	e.oauth.Revoke(first.AccessToken)
	res, body := e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "rejected the access token")
	e.logHas("mcp: deny POST atlassian upstream-401")

	res, body = e.do(req{})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("after refresh: status %d, body %q", res.StatusCode, body)
	}
	if n := e.oauth.Counts().Refreshes; n != 1 {
		t.Errorf("%d refreshes", n)
	}
	rs := e.requests()
	if last := rs[len(rs)-1].Token; last == first.AccessToken || !e.oauth.Valid(last) {
		t.Errorf("second request used %q", last)
	}
	e.logHas("mcp: allow POST atlassian 200")
	if !strings.Contains(e.log.String(), "mcp: refresh atlassian ok expires ") {
		t.Errorf("no refresh line in log:\n%s", e.log.String())
	}
	e.checkNoLeak()
}

// A 401 on the token after a 401 logs the server out. Later requests do
// not reach the server, until a new login.
func Test401Twice(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.mcp.Set(func(s *fakemcp.Switches) { s.Status = http.StatusUnauthorized })
	for i := 0; i < 2; i++ {
		res, body := e.do(req{})
		e.checkFail(res, body, http.StatusBadGateway, "rejected the access token")
	}
	if n := e.oauth.Counts().Refreshes; n != 1 {
		t.Errorf("%d refreshes", n)
	}
	n := len(e.requests())
	res, body := e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "is logged out in this session. Run `stillsuit login mcp atlassian` on the host")
	e.logHas("mcp: deny POST atlassian logged-out")
	if len(e.requests()) != n {
		t.Error("a logged out request reached the server")
	}

	// A new login repairs the session.
	e.mcp.Set(func(s *fakemcp.Switches) { s.Status = 0 })
	e.advance(time.Minute)
	e.login()
	if res, _ := e.do(req{}); res.StatusCode != http.StatusOK {
		t.Errorf("after login: status %d", res.StatusCode)
	}
	e.checkNoLeak()
}

// An answer other than 401 resets the count, so a later 401 refreshes
// again.
func Test401AcceptResets(t *testing.T) {
	e := newEnv(t, envOpt{})
	for i := 0; i < 3; i++ {
		tok, err := e.src.Token(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		e.remember(tok)
		e.oauth.Revoke(tok)
		res, _ := e.do(req{})
		if res.StatusCode != http.StatusBadGateway {
			t.Fatalf("round %d: status %d", i, res.StatusCode)
		}
		if res, _ := e.do(req{}); res.StatusCode != http.StatusOK {
			t.Fatalf("round %d: status after refresh %d", i, res.StatusCode)
		}
	}
	if n := e.oauth.Counts().Refreshes; n != 3 {
		t.Errorf("%d refreshes", n)
	}
	e.checkNoLeak()
}

func TestRedirect(t *testing.T) {
	var other atomic.Int32
	elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other.Add(1)
	}))
	defer elsewhere.Close()
	e := newEnv(t, envOpt{})
	for _, status := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusNotModified, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		e.mcp.Set(func(s *fakemcp.Switches) { s.Status, s.Location = status, elsewhere.URL+"/steal" })
		res, body := e.do(req{})
		e.checkFail(res, body, http.StatusBadGateway, "redirect")
		if loc := res.Header.Get("Location"); loc != "" {
			t.Errorf("%d: Location %q passed", status, loc)
		}
		if strings.Contains(body, elsewhere.URL) {
			t.Errorf("%d: body names the target", status)
		}
		e.logHas(fmt.Sprintf("mcp: deny POST atlassian upstream-%d", status))
	}
	if n := other.Load(); n != 0 {
		t.Errorf("the redirect target got %d requests", n)
	}
	// A redirect does not count against the token.
	e.mcp.Set(func(s *fakemcp.Switches) { s.Status, s.Location = 0, "" })
	if res, _ := e.do(req{}); res.StatusCode != http.StatusOK {
		t.Errorf("status %d", res.StatusCode)
	}
	if n := e.oauth.Counts().Refreshes; n != 0 {
		t.Errorf("%d refreshes", n)
	}
}

// An upstream 101 becomes 502. It counts as a pass for the token, so a
// later 401 refreshes again and does not log out.
func TestSwitchProtocols(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.mcp.Set(func(s *fakemcp.Switches) { s.Status = http.StatusUnauthorized })
	res, body := e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "rejected the access token")

	// The next token gets a 101.
	e.mcp.Set(func(s *fakemcp.Switches) { s.Status = http.StatusSwitchingProtocols })
	res, body = e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "switched protocols")
	e.logHas("mcp: deny POST atlassian upstream-101")
	if _, ok := res.Header["Upgrade"]; ok {
		t.Error("answer has Upgrade")
	}

	// Without the pass this 401 would log the server out.
	e.mcp.Set(func(s *fakemcp.Switches) { s.Status = http.StatusUnauthorized })
	res, body = e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "rejected the access token")
	e.mcp.Set(func(s *fakemcp.Switches) { s.Status = 0 })
	if res, body := e.do(req{}); res.StatusCode != http.StatusOK {
		t.Errorf("status %d, body %q", res.StatusCode, body)
	}
	if n := e.oauth.Counts().Refreshes; n != 2 {
		t.Errorf("%d refreshes", n)
	}
	e.checkNoLeak()
}

// Upstream trailers are dropped. The body passes.
func TestTrailerDropped(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.mcp.Set(func(s *fakemcp.Switches) { s.Trailer = true })
	res, body := e.do(req{})
	if res.StatusCode != http.StatusOK || body != `{"jsonrpc":"2.0","id":1,"result":{}}` {
		t.Fatalf("status %d, body %q", res.StatusCode, body)
	}
	if len(res.Trailer) != 0 {
		t.Errorf("trailers %v", res.Trailer)
	}
	if _, ok := res.Header["Trailer"]; ok {
		t.Error("answer has Trailer")
	}
	if _, ok := res.Header["X-Late"]; ok {
		t.Error("answer has X-Late")
	}
}

func TestNoLogin(t *testing.T) {
	e := newEnv(t, envOpt{noLogin: true})
	res, body := e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "stillsuit login mcp atlassian")
	e.logHas("mcp: deny POST atlassian logged-out")
	if n := len(e.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
	e.login()
	if res, _ := e.do(req{}); res.StatusCode != http.StatusOK {
		t.Errorf("after login: status %d", res.StatusCode)
	}
}

func TestRefreshFails(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.advance(56 * time.Minute)
	e.oauth.Set(func(s *fakeoauth.Switches) { s.TokenStatus = http.StatusInternalServerError })
	res, body := e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "refreshing the access token of atlassian failed (http-500). The next request tries again")
	e.logHas("mcp: refresh atlassian fail http-500")
	e.logHas("mcp: deny POST atlassian refresh-http-500")
	if n := len(e.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}

	// The next request tries again.
	e.oauth.Set(func(s *fakeoauth.Switches) { s.TokenStatus = 0 })
	if res, _ := e.do(req{}); res.StatusCode != http.StatusOK {
		t.Errorf("status %d", res.StatusCode)
	}
	e.checkNoLeak()
}

func TestRefreshRejected(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.advance(56 * time.Minute)
	e.oauth.Set(func(s *fakeoauth.Switches) { s.TokenStatus, s.TokenError = http.StatusBadRequest, "invalid_grant" })
	res, body := e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "stillsuit login mcp atlassian")
	e.logHas("mcp: refresh atlassian fail invalid_grant")
	e.logHas("mcp: deny POST atlassian logged-out")
	e.checkNoLeak()
}

func TestUpstreamTLS(t *testing.T) {
	e := newEnv(t, envOpt{cfg: func(_ *env, c *Config) {
		// Trusts no one, so the fake server's certificate fails.
		c.HTTP.Roots = x509.NewCertPool()
	}})
	res, body := e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "TLS to the MCP server atlassian failed")
	e.logHas("mcp: deny POST atlassian upstream-tls")
	if n := len(e.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
	e.checkNoLeak()
}

func TestUnreachable(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.mcp.Close()
	res, body := e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "could not reach the MCP server atlassian")
	e.logHas("mcp: deny POST atlassian upstream-network")
	e.checkNoLeak()
}

func TestUpstreamHeaderTimeout(t *testing.T) {
	e := newEnv(t, envOpt{cfg: func(_ *env, c *Config) { c.upstreamHeaderTimeout = 100 * time.Millisecond }})
	e.mcp.Set(func(s *fakemcp.Switches) { s.Delay = 5 * time.Second })
	res, body := e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "did not answer in time")
	e.logHas("mcp: deny POST atlassian upstream-timeout")
}

// The container must send the request headers within the header timeout.
func TestRequestHeaderTimeout(t *testing.T) {
	e := newEnv(t, envOpt{cfg: func(_ *env, c *Config) { c.headerTimeout = 100 * time.Millisecond }})
	c, err := net.Dial("tcp", e.base()[len("http://"):])
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "POST /mcp/atlassian HTTP/1.1\r\nHost: 127.0.0.1\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	b, _ := io.ReadAll(c)
	if time.Since(start) > 4*time.Second {
		t.Errorf("the proxy kept the connection open")
	}
	if n := len(e.requests()); n != 0 {
		t.Errorf("the server got %d requests, answer %q", n, b)
	}
}

// Each server-sent event arrives before the next is sent.
func TestStreamPOST(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.mcp.Set(func(s *fakemcp.Switches) { s.Stream = true })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := e.open(ctx, req{header: http.Header{"Accept": {"application/json, text/event-stream"}}})
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d, headers %v", res.StatusCode, res.Header)
	}
	br := bufio.NewReader(res.Body)
	for i := 0; i < 3; i++ {
		ev := fmt.Sprintf(`{"n":%d}`, i)
		e.mcp.Send(ev)
		if got := readEvent(t, br); got != ev {
			t.Fatalf("event %q, want %q", got, ev)
		}
	}
	e.mcp.EndStreams()
	if b, err := io.ReadAll(br); err != nil || len(b) != 0 {
		t.Errorf("after the end: %q, %v", b, err)
	}
	e.logHas("mcp: allow POST atlassian 200")
}

// A GET stream stays open past every timeout of the proxy, as long as both
// sides keep it.
func TestStreamGET(t *testing.T) {
	e := newEnv(t, envOpt{cfg: func(_ *env, c *Config) {
		c.headerTimeout = 50 * time.Millisecond
		c.upstreamHeaderTimeout = 50 * time.Millisecond
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := e.open(ctx, req{method: http.MethodGet, header: http.Header{"Accept": {"text/event-stream"}, "Last-Event-Id": {"3"}}})
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
	br := bufio.NewReader(res.Body)
	e.mcp.Send("one")
	if got := readEvent(t, br); got != "one" {
		t.Fatalf("event %q", got)
	}
	time.Sleep(300 * time.Millisecond)
	e.mcp.Send("two")
	if got := readEvent(t, br); got != "two" {
		t.Fatalf("event %q", got)
	}
	e.logHas("mcp: allow GET atlassian 200")
	// The client ends the stream. The server sees it go.
	cancel()
	rs := e.requests()
	if rs[0].Header.Get("Last-Event-Id") != "3" {
		t.Errorf("Last-Event-ID %q", rs[0].Header.Get("Last-Event-Id"))
	}
}

// When the server breaks a stream, the client sees a broken stream, not
// a short one that ends cleanly.
func TestStreamBreak(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.mcp.Set(func(s *fakemcp.Switches) { s.Stream, s.Break = true, true })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := e.open(ctx, req{header: http.Header{"Accept": {"application/json, text/event-stream"}}})
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
	br := bufio.NewReader(res.Body)
	e.mcp.Send("one")
	if got := readEvent(t, br); got != "one" {
		t.Fatalf("event %q", got)
	}
	if _, err := io.ReadAll(br); err == nil {
		t.Error("the stream ended cleanly")
	}
}

// readEvent reads one "data:" event.
func readEvent(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read event: %v", err)
	}
	if blank, err := br.ReadString('\n'); err != nil || blank != "\n" {
		t.Fatalf("event end %q, %v", blank, err)
	}
	return strings.TrimSuffix(strings.TrimPrefix(line, "data: "), "\n")
}

// The request body streams to the server while the answer streams back.
func TestStreamBody(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.mcp.Set(func(s *fakemcp.Switches) { s.Echo = true })
	pr, pw := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan *http.Response)
	go func() { done <- e.open(ctx, req{body: pr}) }()
	pw.Write([]byte("first"))
	res := <-done
	defer res.Body.Close()
	buf := make([]byte, 5)
	for _, chunk := range []string{"first", "secnd", "third"} {
		if chunk != "first" {
			pw.Write([]byte(chunk))
		}
		if _, err := io.ReadFull(res.Body, buf); err != nil || string(buf) != chunk {
			t.Fatalf("echo %q, %v, want %q", buf, err, chunk)
		}
	}
	pw.Close()
	if b, _ := io.ReadAll(res.Body); len(b) != 0 {
		t.Errorf("rest %q", b)
	}
}

// Bodies have no size limit.
func TestLargeBody(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.mcp.Set(func(s *fakemcp.Switches) { s.Echo = true })
	const size = 40 << 20
	res, body := e.do(req{body: io.LimitReader(zeros{}, size)})
	if res.StatusCode != http.StatusOK || len(body) != size {
		t.Errorf("status %d, %d bytes", res.StatusCode, len(body))
	}
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) {
	clear(b)
	return len(b), nil
}

// The requests to the server go through the upstream proxy of the host.
func TestUpstreamProxy(t *testing.T) {
	up := newConnectProxy(t)
	e := newEnv(t, envOpt{cfg: func(_ *env, c *Config) {
		c.HTTP.Proxy = func(*url.URL) (*url.URL, error) { return url.Parse(up.URL) }
	}})
	res, body := e.do(req{})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d, body %q", res.StatusCode, body)
	}
	if got := up.targets(); len(got) != 1 || got[0] != e.mcp.Host() {
		t.Errorf("CONNECT targets %q, want %s", got, e.mcp.Host())
	}
	e.checkNoLeak()
}

// The log never holds a token or the key, also not when they are sent
// where they do not belong.
func TestNoLeak(t *testing.T) {
	e := newEnv(t, envOpt{})
	tok, err := e.store.Read(testName, e.mcp.URL())
	if err != nil {
		t.Fatal(err)
	}
	key := e.proxy.Key()
	e.do(req{key: tok.AccessToken})
	e.do(req{path: "/mcp/" + key})
	e.do(req{method: key})
	e.raw("POST /mcp/" + tok.AccessToken + " HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")
	// The fake quotes the token in a 401 body. The proxy drops it.
	e.oauth.Revoke(tok.AccessToken)
	e.do(req{})
	e.checkNoLeak()
}

func TestClose(t *testing.T) {
	e := newEnv(t, envOpt{})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := e.open(ctx, req{method: http.MethodGet})
	defer res.Body.Close()
	start := time.Now()
	if err := e.proxy.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Close took %s", d)
	}
	if _, err := io.ReadAll(res.Body); err == nil {
		t.Error("the stream did not break")
	}
	if err := e.proxy.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if c, err := net.Dial("tcp", e.base()[len("http://"):]); err == nil {
		c.Close()
		t.Error("the proxy still listens")
	}
}

// A request on an open connection after Close starts gets 503.
func TestShuttingDown(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.proxy.Close()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/mcp/"+testName, nil)
	r.Header.Set(KeyHeader, e.proxy.Key())
	e.proxy.serve(w, r)
	if w.Code != http.StatusServiceUnavailable || !strings.HasPrefix(w.Body.String(), "stillsuit: MCP proxy: the proxy is shutting down") {
		t.Errorf("status %d, body %q", w.Code, w.Body.String())
	}
	if n := len(e.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
	e.logHas("mcp: deny POST atlassian shutting-down")
	e.checkNoLeak()
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
