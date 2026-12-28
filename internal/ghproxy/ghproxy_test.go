package ghproxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/session"
)

const testToken = "gho_testTOKENvalue1234567890"

// syncBuffer is a goroutine-safe log sink.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type seenReq struct {
	Method, Host, URI string
	Header, Trailer   http.Header
	Body              []byte
}

// upstream is a fake github.com, api.github.com and uploads.github.com.
// It answers the node lookup from nodes.
type upstream struct {
	srv   *httptest.Server
	mu    sync.Mutex
	seen  []seenReq
	nodes map[string]fakeNode
	// hook, if set, serves a request instead of the default answer. The
	// body is not read before.
	hook func(w http.ResponseWriter, r *http.Request) bool
}

// fakeNode is a node as the fake upstream knows it.
type fakeNode struct {
	Type, Repo string
}

func (u *upstream) setNode(id, typ, repo string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.nodes[id] = fakeNode{typ, repo}
}

// lookups returns the node lookups the upstream got.
func (u *upstream) lookups() []seenReq {
	var out []seenReq
	for _, r := range u.requests() {
		if r.URI == "/graphql" && strings.Contains(string(r.Body), "__typename") {
			out = append(out, r)
		}
	}
	return out
}

func (u *upstream) requests() []seenReq {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]seenReq(nil), u.seen...)
}

type harness struct {
	t       *testing.T
	p       *Proxy
	log     *syncBuffer
	up      *upstream
	proxyCA *ca.CA
}

func newUpstream(t *testing.T, upCA *ca.CA) *upstream {
	u := &upstream{nodes: map[string]fakeNode{}}
	u.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u.hook != nil && u.hook(w, r) {
			return
		}
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.seen = append(u.seen, seenReq{Method: r.Method, Host: r.Host, URI: r.RequestURI, Header: r.Header.Clone(), Trailer: r.Trailer.Clone(), Body: body})
		u.mu.Unlock()
		if r.URL.Path == "/graphql" && strings.Contains(string(body), "__typename") {
			u.answerLookup(w, body)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/redirect") {
			http.Redirect(w, r, "https://example.com/elsewhere", http.StatusFound)
			return
		}
		io.WriteString(w, "upstream ok "+r.Host)
	}))
	// Handshake errors are expected in the TLS verify tests.
	u.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	u.srv.TLS = &tls.Config{GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		return upCA.IssueLeaf(h.ServerName)
	}}
	u.srv.StartTLS()
	t.Cleanup(u.srv.Close)
	return u
}

// answerLookup answers the fixed node query from u.nodes.
func (u *upstream) answerLookup(w http.ResponseWriter, body []byte) {
	var q struct {
		Query     string
		Variables struct {
			ID  string
			IDs []string
		} `json:"variables"`
	}
	json.Unmarshal(body, &q)
	if strings.Contains(q.Query, "nodes(ids: $ids)") {
		u.answerNodes(w, q.Variables.IDs)
		return
	}
	u.mu.Lock()
	n, ok := u.nodes[q.Variables.ID]
	u.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if !ok {
		io.WriteString(w, `{"data":{"node":null}}`)
		return
	}
	node := map[string]any{"__typename": n.Type}
	if n.Type == "Repository" {
		node["nameWithOwner"] = n.Repo
	} else {
		node["repository"] = map[string]string{"nameWithOwner": n.Repo}
	}
	json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"node": node}})
}

// answerNodes answers the fixed nodes(ids) query, null for an unknown id.
func (u *upstream) answerNodes(w http.ResponseWriter, ids []string) {
	list := []any{}
	u.mu.Lock()
	for _, id := range ids {
		n, ok := u.nodes[id]
		if !ok {
			list = append(list, nil)
			continue
		}
		node := map[string]any{"id": id, "__typename": n.Type}
		if n.Type == "Issue" || n.Type == "PullRequest" {
			node["repository"] = map[string]string{"nameWithOwner": n.Repo}
		}
		list = append(list, node)
	}
	u.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"nodes": list}})
}

// readAll is the access rule the harness uses unless a test sets others.
var readAll = rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "*/*", Permission: rules.PermRead}}}

func newHarness(t *testing.T, mod func(*Config)) *harness {
	t.Helper()
	proxyCA, err := ca.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	upCA, err := ca.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	up := newUpstream(t, upCA)
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(upCA.CertPEM())
	addr := up.srv.Listener.Addr().String()

	lg := &syncBuffer{}
	cfg := Config{
		CA:           proxyCA,
		Token:        testToken,
		Log:          lg,
		Rules:        readAll,
		dialOverride: map[string]string{"github.com:443": addr, "api.github.com:443": addr, "uploads.github.com:443": addr},
		proxy:        func(*url.URL) (*url.URL, error) { return nil, nil },
		roots:        roots,
	}
	if mod != nil {
		mod(&cfg)
	}
	p, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return &harness{t: t, p: p, log: lg, up: up, proxyCA: proxyCA}
}

func (h *harness) client() *http.Client {
	pu, err := url.Parse(h.p.localURL())
	if err != nil {
		h.t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(h.proxyCA.CertPEM())
	return &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(pu), TLSClientConfig: &tls.Config{RootCAs: pool}},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: 10 * time.Second,
	}
}

// denyJSON is the body of a deny with this reason.
func denyJSON(reason string) string {
	b, _ := json.Marshal(map[string]string{"message": reason})
	return string(b) + "\n"
}

// denyBody is the deny body for a request to url. git on github.com gets
// the plain reason, everything else gets JSON.
func denyBody(url, reason string) string {
	if strings.HasPrefix(url, "https://github.com/") {
		return reason + "\n"
	}
	return denyJSON(reason)
}

func (h *harness) do(req *http.Request) (int, string) {
	h.t.Helper()
	resp, err := h.client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (h *harness) proxyAddr() string { return h.p.ln.Addr().String() }

func (h *harness) basic() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte("stillsuit:"+h.p.password))
}

// rawConnect sends a CONNECT and returns the connection and response.
func (h *harness) rawConnect(target, auth string) (net.Conn, *bufio.Reader, *http.Response) {
	h.t.Helper()
	c, err := net.Dial("tcp", h.proxyAddr())
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if auth != "" {
		req += "Proxy-Authorization: " + auth + "\r\n"
	}
	req += "\r\n"
	if _, err := io.WriteString(c, req); err != nil {
		h.t.Fatal(err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		h.t.Fatal(err)
	}
	return c, br, resp
}

// innerTLS opens a TLS connection inside a CONNECT to host.
func (h *harness) innerTLS(host string) (*tls.Conn, *bufio.Reader) {
	h.t.Helper()
	c, br, resp := h.rawConnect(host+":443", h.basic())
	if resp.StatusCode != 200 {
		h.t.Fatalf("CONNECT status %d", resp.StatusCode)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(h.proxyCA.CertPEM())
	tc := tls.Client(&prefixConn{Conn: c, pre: drain(br)}, &tls.Config{ServerName: host, RootCAs: pool})
	if err := tc.Handshake(); err != nil {
		h.t.Fatal(err)
	}
	return tc, bufio.NewReader(tc)
}

func drain(br *bufio.Reader) []byte {
	b, _ := br.Peek(br.Buffered())
	return b
}

func TestURLAndContribution(t *testing.T) {
	h := newHarness(t, nil)
	u, err := url.Parse(h.p.URL())
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	if u.Scheme != "http" || u.Hostname() != "host.containers.internal" || u.User.Username() != "stillsuit" || pw != h.p.password {
		t.Errorf("bad URL %s", u.Redacted())
	}
	if raw, _ := base64.RawURLEncoding.DecodeString(pw); len(raw) != 32 {
		t.Errorf("password is not 32 random bytes")
	}
	if url.QueryEscape(pw) != pw {
		t.Errorf("password is not URL-safe")
	}
	if !strings.HasPrefix(h.proxyAddr(), "127.0.0.1:") {
		t.Errorf("listens on %s", h.proxyAddr())
	}
	c := h.p.Contribution()
	if len(c.Env) != 1 || c.Env[session.EnvGitHubProxy] != h.p.URL() || len(c.Mounts) != 0 {
		t.Errorf("bad contribution %+v", c)
	}
}

func TestAllowedGitGetsToken(t *testing.T) {
	h := newHarness(t, nil)
	req, _ := http.NewRequest("GET", "https://github.com/cli/cli.git/info/refs?service=git-upload-pack", nil)
	req.Header.Set("Authorization", "Basic Y2xpZW50OnNlY3JldA==")
	req.Header.Set("Cookie", "session=abc")
	req.Header.Set("Proxy-Authorization", "Basic leak")
	req.Header.Set("Git-Protocol", "version=2")
	code, body := h.do(req)
	if code != 200 || body != "upstream ok github.com" {
		t.Fatalf("got %d %q", code, body)
	}
	seen := h.up.requests()
	if len(seen) != 1 {
		t.Fatalf("upstream saw %d requests", len(seen))
	}
	s := seen[0]
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+testToken))
	if got := s.Header.Values("Authorization"); len(got) != 1 || got[0] != want {
		t.Errorf("Authorization upstream = %q", got)
	}
	if s.Header.Get("Cookie") != "" || s.Header.Get("Proxy-Authorization") != "" {
		t.Errorf("client headers leaked upstream: %v", s.Header)
	}
	if s.Header.Get("Git-Protocol") != "version=2" {
		t.Errorf("Git-Protocol header lost")
	}
	if s.Host != "github.com" || s.URI != "/cli/cli.git/info/refs?service=git-upload-pack" {
		t.Errorf("upstream saw host %q uri %q", s.Host, s.URI)
	}
}

func TestAllowedAPIGetsToken(t *testing.T) {
	h := newHarness(t, nil)
	req, _ := http.NewRequest("GET", "https://api.github.com/user?secret=queryvalue", nil)
	req.Header.Set("Authorization", "token dummy")
	code, _ := h.do(req)
	if code != 200 {
		t.Fatalf("got %d", code)
	}
	s := h.up.requests()[0]
	if got := s.Header.Values("Authorization"); len(got) != 1 || got[0] != "token "+testToken {
		t.Errorf("Authorization upstream = %q", got)
	}
	if s.Host != "api.github.com" {
		t.Errorf("host %q", s.Host)
	}
	if strings.Contains(h.log.String(), "queryvalue") {
		t.Errorf("query in log: %s", h.log.String())
	}
	if !strings.Contains(h.log.String(), "allow GET api.github.com /user rule=rest-read") {
		t.Errorf("log line missing: %s", h.log.String())
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	h := newHarness(t, nil)
	req, _ := http.NewRequest("GET", "https://api.github.com/repos/o/r/redirect", nil)
	code, _ := h.do(req)
	if code != http.StatusFound || len(h.up.requests()) != 1 {
		t.Errorf("got %d, upstream saw %d", code, len(h.up.requests()))
	}
}

func TestDeniedNeverReachesUpstream(t *testing.T) {
	h := newHarness(t, nil)
	cases := []struct {
		method, url, body, want string
	}{
		{"GET", "https://github.com/o/r.git/info/refs?service=git-receive-pack", "", "needs permission write, rule 1 (*/*) grants read"},
		{"POST", "https://github.com/o/r.git/git-receive-pack", "data", "needs permission write, rule 1 (*/*) grants read"},
		{"POST", "https://api.github.com/repos/o/r/issues", `{"title":"x"}`, "no rule allows POST"},
		{"DELETE", "https://api.github.com/repos/o/r", "", "DELETE /repos/o/r is never allowed"},
		{"POST", "https://api.github.com/graphql", `{"query":"mutation { addStar(input:{}) { clientMutationId } }"}`, "mutation addStar is not allowed"},
		{"POST", "https://uploads.github.com/repos/o/r/releases/1/assets?name=a", "data", "needs permission write, rule 1 (*/*) grants read"},
	}
	for _, c := range cases {
		var body io.Reader
		if c.body != "" {
			body = strings.NewReader(c.body)
		}
		req, _ := http.NewRequest(c.method, c.url, body)
		if c.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := h.client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 403 || !strings.Contains(string(b), c.want) {
			t.Errorf("%s %s: got %d %q", c.method, c.url, resp.StatusCode, b)
		}
		if strings.HasPrefix(c.url, "https://github.com/") {
			// git prints a 403 body only when it is text/plain.
			if ct := resp.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" || !strings.HasPrefix(string(b), "stillsuit: denied by GitHub proxy") || !strings.HasSuffix(string(b), "\n") {
				t.Errorf("%s %s: want a text/plain reason, got %q %q", c.method, c.url, ct, b)
			}
			continue
		}
		var m struct{ Message string }
		if err := json.Unmarshal(b, &m); err != nil || !strings.HasPrefix(m.Message, "stillsuit: denied by GitHub proxy") || !strings.Contains(m.Message, c.want) {
			t.Errorf("%s %s: body is not a JSON message with the reason: %q (%v)", c.method, c.url, b, err)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
			t.Errorf("%s %s: content type %q", c.method, c.url, ct)
		}
	}
	if n := len(h.up.requests()); n != 0 {
		t.Errorf("upstream saw %d requests", n)
	}
}

// TestDeniedSearchAndCrossRepoNeverReachUpstream checks that a search
// that is not tied to one rule repo and a read that shows other repos
// are denied in the proxy, and that an allowed search goes upstream
// with its query intact.
func TestDeniedSearchAndCrossRepoNeverReachUpstream(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		c.Rules = rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "o/r", Permission: rules.PermRead}}}
	})
	cases := []struct {
		url, want string
	}{
		{"https://api.github.com/search/issues?q=secret", "no rule allows GET /search/issues: search needs exactly one repo: qualifier"},
		{"https://api.github.com/search/issues?q=repo:o/r+OR+secret", "no rule allows GET /search/issues: search text has OR outside a group"},
		{"https://api.github.com/search/issues?q=repo:o/other", "GET /search/issues, no github rule matches o/other"},
		{"https://api.github.com/search/users?q=repo:o/r", "no rule allows GET /search/users"},
		{"https://api.github.com/repos/o/r/forks", "no rule allows GET /repos/o/r/forks: reads other repos"},
		{"https://api.github.com/repos/o/r/compare/main...x%3Ay", "no rule allows GET /repos/o/r/compare/main...x%3Ay: reads other repos"},
		{"https://api.github.com/orgs/o/repos", "GET /orgs/o/repos, could not tie the request to a repo"},
	}
	for _, c := range cases {
		req, _ := http.NewRequest("GET", c.url, nil)
		code, body := h.do(req)
		if code != 403 || !strings.Contains(body, c.want) {
			t.Errorf("%s: got %d %q", c.url, code, body)
		}
	}
	if n := len(h.up.requests()); n != 0 {
		t.Fatalf("upstream saw %d requests", n)
	}

	req, _ := http.NewRequest("GET", "https://api.github.com/search/issues?q=%28+fix+crash+%29+repo%3Ao%2Fr+type%3Apr&per_page=30", nil)
	if code, body := h.do(req); code != 200 {
		t.Fatalf("allowed search: got %d %q", code, body)
	}
	seen := h.up.requests()
	if len(seen) != 1 || seen[0].URI != "/search/issues?q=%28+fix+crash+%29+repo%3Ao%2Fr+type%3Apr&per_page=30" {
		t.Errorf("upstream saw %+v", seen)
	}
	if !strings.Contains(h.log.String(), "allow GET api.github.com /search/issues rule=rest-read cfg=1") {
		t.Errorf("log line missing: %s", h.log.String())
	}
}

// TestEncodedSlashForwardedRaw checks that the upstream gets the path
// bytes of the client, not the decoded form the rules check.
func TestEncodedSlashForwardedRaw(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		c.Rules = rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "o/r", Permission: rules.PermRead}}}
	})
	const uri = "/repos/o/r/contents/a%2Fb%2fc%20d?ref=x%2Fy"
	req, _ := http.NewRequest("GET", "https://api.github.com"+uri, nil)
	if code, body := h.do(req); code != 200 {
		t.Fatalf("got %d %q", code, body)
	}
	if seen := h.up.requests(); len(seen) != 1 || seen[0].URI != uri {
		t.Errorf("upstream saw %+v", seen)
	}
}

// TestRESTReadWithBodyNeverReachesUpstream checks that a REST read with
// a body is denied, with a known length and with a chunked body.
func TestRESTReadWithBodyNeverReachesUpstream(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		c.Rules = rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "o/r", Permission: rules.PermRead}}}
	})
	want := "no rule allows GET /search/issues: a read must not have a body"

	req, _ := http.NewRequest("GET", "https://api.github.com/search/issues?q=repo:o/r", strings.NewReader(`{"q":"secret"}`))
	req.Header.Set("Content-Type", "application/json")
	if code, body := h.do(req); code != 403 || !strings.Contains(body, want) {
		t.Errorf("length: got %d %q", code, body)
	}

	// An io.MultiReader hides the length. The test also sets ContentLength
	// and TransferEncoding itself to force the chunked case.
	req, _ = http.NewRequest("GET", "https://api.github.com/search/issues?q=repo:o/r", io.MultiReader(strings.NewReader("q=secret")))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.ContentLength = -1
	req.TransferEncoding = []string{"chunked"}
	if code, body := h.do(req); code != 403 || !strings.Contains(body, want) {
		t.Errorf("chunked: got %d %q", code, body)
	}

	if n := len(h.up.requests()); n != 0 {
		t.Fatalf("upstream saw %d requests", n)
	}
	if !strings.Contains(h.log.String(), "deny GET api.github.com /search/issues rule=rest") {
		t.Errorf("log line missing: %s", h.log.String())
	}
}

func TestGraphQLQueryForwardsSameBody(t *testing.T) {
	h := newHarness(t, nil)
	body := `{"query":"query { viewer { login } }","variables":{}}`
	req, _ := http.NewRequest("POST", "https://api.github.com/graphql", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	code, _ := h.do(req)
	if code != 200 {
		t.Fatalf("got %d", code)
	}
	s := h.up.requests()[0]
	if string(s.Body) != body {
		t.Errorf("upstream body %q", s.Body)
	}
}

// TestGraphQLQueryLogsCfgPerRoot checks that a query tied to several
// repos logs one config rule number per root.
func TestGraphQLQueryLogsCfgPerRoot(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{HasSection: true, Rules: []rules.Rule{
		{Match: "o/x", Permission: rules.PermWrite},
		{Match: "o/*", Permission: rules.PermRead},
	}}))
	two := `{"query":"{ a: repository(owner: \"o\", name: \"r\") { name } b: repository(owner: \"o\", name: \"s\") { name } }"}`
	if code, body := h.send("POST", gqlURL, "application/json", two); code != 200 {
		t.Fatalf("got %d %q", code, body)
	}
	other := `{"query":"{ a: repository(owner: \"o\", name: \"r\") { name } b: repository(owner: \"p\", name: \"s\") { name } }"}`
	code, body := h.send("POST", gqlURL, "application/json", other)
	if code != 403 || body != denyJSON("stillsuit: denied by GitHub proxy: POST /graphql, no github rule matches p/s") {
		t.Errorf("other repo: got %d %q", code, body)
	}
	h.wantLog(
		"ghproxy: allow POST api.github.com /graphql rule=graphql-query cfg=2,2",
		"ghproxy: deny POST api.github.com /graphql rule=graphql-query cfg=none",
	)
}

// TestGraphQLProjectDenySuffix checks that a query denied for a project
// field gets a message gh ignores, and that any other deny has the plain
// reason without the suffix.
func TestGraphQLProjectDenySuffix(t *testing.T) {
	h := newHarness(t, withRules(rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "o/*", Permission: rules.PermRead}}}))
	post := func(query string) (*http.Response, string) {
		b, _ := json.Marshal(map[string]string{"query": query})
		req, _ := http.NewRequest("POST", gqlURL, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		resp, err := h.client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	for _, field := range []string{"projectItems", "projectCards"} {
		resp, body := post(`{ repository(owner: "o", name: "r") { issue(number: 1) { ` + field + `(first: 1) { totalCount } } } }`)
		if resp.StatusCode != 403 || resp.Header.Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatalf("%s: got %d %q", field, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		var m struct{ Message string }
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			t.Fatalf("%s: body %q: %v", field, body, err)
		}
		want := "stillsuit: denied by GitHub proxy: no rule allows POST /graphql: field Issue." + field + " is not allowed, Resource not accessible by proxy rules"
		if m.Message != want {
			t.Errorf("%s: message %q, want %q", field, m.Message, want)
		}
	}
	resp, body := post(`{ repository(owner: "o", name: "r") { forks { totalCount } } }`)
	if resp.StatusCode != 403 || resp.Header.Get("Content-Type") != "application/json; charset=utf-8" ||
		body != `{"message":"stillsuit: denied by GitHub proxy: no rule allows POST /graphql: field Repository.forks is not allowed"}`+"\n" {
		t.Errorf("other deny: got %d %q %q", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if n := len(h.up.requests()); n != 0 {
		t.Errorf("upstream saw %d requests", n)
	}
}

func TestGraphQLContentTypeDenied(t *testing.T) {
	h := newHarness(t, nil)
	body := `{"query":"{ viewer { login } } #&query=mutation%7BaddStar%7D&x="}`
	for _, ct := range [][]string{
		nil,
		{"application/x-www-form-urlencoded"},
		{"multipart/form-data; boundary=x"},
		{"application/json", "application/json"},
	} {
		req, _ := http.NewRequest("POST", "https://api.github.com/graphql", strings.NewReader(body))
		req.Header["Content-Type"] = ct
		code, resp := h.do(req)
		if code != 403 || !strings.Contains(resp, "Content-Type") {
			t.Errorf("Content-Type %q: got %d %q", ct, code, resp)
		}
	}
	if len(h.up.requests()) != 0 {
		t.Error("upstream contacted")
	}
}

func TestGraphQLContentEncodingDenied(t *testing.T) {
	h := newHarness(t, nil)
	req, _ := http.NewRequest("POST", "https://api.github.com/graphql", strings.NewReader("\x1f\x8b garbage"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	code, body := h.do(req)
	if code != 403 || !strings.Contains(body, "Content-Encoding") {
		t.Errorf("got %d %q", code, body)
	}
	if len(h.up.requests()) != 0 {
		t.Error("upstream contacted")
	}
}

func TestGraphQLTooLargeDenied(t *testing.T) {
	h := newHarness(t, nil)
	big := `{"query":"query { viewer { login } }","variables":{"x":"` + strings.Repeat("a", maxGraphQLBody) + `"}}`
	req, _ := http.NewRequest("POST", "https://api.github.com/graphql", strings.NewReader(big))
	code, _ := h.do(req)
	if code != 403 || len(h.up.requests()) != 0 {
		t.Errorf("got %d, upstream saw %d", code, len(h.up.requests()))
	}
}

func TestHostMismatchDenied(t *testing.T) {
	h := newHarness(t, nil)
	req, _ := http.NewRequest("GET", "https://github.com/cli/cli.git/info/refs?service=git-upload-pack", nil)
	req.Host = "api.github.com"
	code, body := h.do(req)
	if code != 403 || !strings.Contains(body, "does not match") {
		t.Errorf("got %d %q", code, body)
	}
	if len(h.up.requests()) != 0 {
		t.Error("upstream contacted")
	}
}

func TestHostWithPortAllowed(t *testing.T) {
	h := newHarness(t, nil)
	req, _ := http.NewRequest("GET", "https://api.github.com/user", nil)
	req.Host = "API.github.com:443"
	if code, _ := h.do(req); code != 200 {
		t.Errorf("got %d", code)
	}
}

func TestAbsoluteFormDenied(t *testing.T) {
	h := newHarness(t, nil)
	tc, br := h.innerTLS("github.com")
	io.WriteString(tc, "GET https://github.com/cli/cli.git/info/refs?service=git-upload-pack HTTP/1.1\r\nHost: github.com\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 403 {
		t.Errorf("got %d", resp.StatusCode)
	}
	if len(h.up.requests()) != 0 {
		t.Error("upstream contacted")
	}
}

func TestUpgradeDenied(t *testing.T) {
	h := newHarness(t, nil)
	tc, br := h.innerTLS("api.github.com")
	io.WriteString(tc, "GET /user HTTP/1.1\r\nHost: api.github.com\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 403 || len(h.up.requests()) != 0 {
		t.Errorf("got %d, upstream saw %d", resp.StatusCode, len(h.up.requests()))
	}
}

func TestMethodOverrideDenied(t *testing.T) {
	h := newHarness(t, nil)
	for _, k := range []string{"X-HTTP-Method-Override", "x-http-method", "X-Method-Override", "X_HTTP_METHOD_OVERRIDE", "x_http_method", "X_Method_Override"} {
		for _, u := range []string{"https://api.github.com/repos/o/r", "https://github.com/o/r.git/git-upload-pack"} {
			method := "GET"
			if strings.HasPrefix(u, "https://github.com") {
				method = "POST"
			}
			req, _ := http.NewRequest(method, u, nil)
			req.Header[k] = []string{"DELETE"}
			code, body := h.do(req)
			if code != 403 || !strings.Contains(body, "method override") {
				t.Errorf("%s %s with %s: got %d %q", method, u, k, code, body)
			}
		}
	}
	// A raw request, so the header name keeps its case on the wire.
	tc, br := h.innerTLS("api.github.com")
	io.WriteString(tc, "GET /user HTTP/1.1\r\nHost: api.github.com\r\nx-HTTP-method-OVERRIDE: POST\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 403 {
		t.Errorf("raw request got %d", resp.StatusCode)
	}
	if n := len(h.up.requests()); n != 0 {
		t.Errorf("upstream saw %d requests", n)
	}
	if !strings.Contains(h.log.String(), "rule=method-override") {
		t.Errorf("no deny line in log:\n%s", h.log.String())
	}
}

func TestNoHTTP2(t *testing.T) {
	h := newHarness(t, nil)
	c, br, resp := h.rawConnect("api.github.com:443", h.basic())
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(h.proxyCA.CertPEM())
	tc := tls.Client(&prefixConn{Conn: c, pre: drain(br)}, &tls.Config{
		ServerName: "api.github.com", RootCAs: pool, NextProtos: []string{"h2", "http/1.1"},
	})
	if err := tc.Handshake(); err != nil {
		t.Fatal(err)
	}
	if p := tc.ConnectionState().NegotiatedProtocol; p != "http/1.1" {
		t.Errorf("negotiated %q", p)
	}
}

// TestUpstreamTLSVerified checks that the token is sent only over TLS with
// a verified upstream certificate.
func TestUpstreamTLSVerified(t *testing.T) {
	t.Run("untrusted CA", func(t *testing.T) {
		// The roots lack the CA of the fake upstream.
		h := newHarness(t, func(c *Config) { c.roots = x509.NewCertPool() })
		checkUpstreamRefused(t, h.log, h.do, func() int { return len(h.up.requests()) })
	})
	t.Run("wrong name", func(t *testing.T) {
		// A trusted CA, but the cert is for another name.
		otherCA, err := ca.LoadOrCreate(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		seen := 0
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen++
			mu.Unlock()
		}))
		srv.Config.ErrorLog = log.New(io.Discard, "", 0)
		srv.TLS = &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return otherCA.IssueLeaf("evil.example")
		}}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(otherCA.CertPEM())
		addr := srv.Listener.Addr().String()
		h := newHarness(t, func(c *Config) {
			c.roots = roots
			c.dialOverride = map[string]string{"github.com:443": addr, "api.github.com:443": addr, "uploads.github.com:443": addr}
		})
		checkUpstreamRefused(t, h.log, h.do, func() int { mu.Lock(); defer mu.Unlock(); return seen })
	})
}

func checkUpstreamRefused(t *testing.T, lg *syncBuffer, do func(*http.Request) (int, string), seen func() int) {
	t.Helper()
	for _, u := range []string{"https://api.github.com/user", "https://github.com/o/r.git/info/refs?service=git-upload-pack"} {
		req, _ := http.NewRequest("GET", u, nil)
		code, body := do(req)
		if code != 502 || !strings.HasPrefix(body, "stillsuit: GitHub proxy could not reach ") {
			t.Errorf("%s: got %d %q", u, code, body)
		}
	}
	if n := seen(); n != 0 {
		t.Errorf("upstream saw %d requests", n)
	}
	if !strings.Contains(lg.String(), "upstream-error") {
		t.Errorf("no upstream-error in log:\n%s", lg.String())
	}
}

func TestSNIMismatchClosed(t *testing.T) {
	h := newHarness(t, nil)
	c, br, resp := h.rawConnect("api.github.com:443", h.basic())
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	// The proxy serves a leaf for api.github.com. Skip verification so the
	// handshake completes and the proxy's own SNI check runs.
	tc := tls.Client(&prefixConn{Conn: c, pre: drain(br)}, &tls.Config{
		ServerName: "github.com", InsecureSkipVerify: true,
	})
	if err := tc.Handshake(); err != nil {
		t.Fatal(err)
	}
	io.WriteString(tc, "GET /user HTTP/1.1\r\nHost: api.github.com\r\n\r\n")
	if _, err := http.ReadResponse(bufio.NewReader(tc), nil); err == nil {
		t.Error("got a response, want a closed connection")
	}
	if !strings.Contains(h.log.String(), "rule=sni") {
		t.Errorf("no rule=sni in log:\n%s", h.log.String())
	}
	if len(h.up.requests()) != 0 {
		t.Error("upstream contacted")
	}
}

func TestProxyAuth(t *testing.T) {
	h := newHarness(t, nil)
	wrong := "Basic " + base64.StdEncoding.EncodeToString([]byte("stillsuit:wrong"))
	for name, auth := range map[string]string{"missing": "", "wrong": wrong, "bearer": "Bearer " + h.p.password, "garbage": "Basic !!!"} {
		_, _, resp := h.rawConnect("github.com:443", auth)
		if resp.StatusCode != 407 {
			t.Errorf("%s: got %d", name, resp.StatusCode)
		}
		if !strings.HasPrefix(resp.Header.Get("Proxy-Authenticate"), "Basic") {
			t.Errorf("%s: no Proxy-Authenticate", name)
		}
		_, _, resp = h.rawConnect("example.com:443", auth)
		if resp.StatusCode != 407 {
			t.Errorf("%s tunnel: got %d", name, resp.StatusCode)
		}
	}
	// Plain proxy request without auth: 407 before 405.
	req, _ := http.NewRequest("GET", "http://"+h.proxyAddr()+"/", nil)
	req.URL.Path = "/"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 407 {
		t.Errorf("plain without auth: got %d", resp.StatusCode)
	}
	if len(h.up.requests()) != 0 {
		t.Error("upstream contacted")
	}
}

func TestNonConnect405(t *testing.T) {
	h := newHarness(t, nil)
	c, err := net.Dial("tcp", h.proxyAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "GET http://github.com/ HTTP/1.1\r\nHost: github.com\r\nProxy-Authorization: "+h.basic()+"\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 405 || !strings.Contains(string(b), "only CONNECT") {
		t.Errorf("got %d %q", resp.StatusCode, b)
	}
}

// echoServer echoes raw bytes. It proves the tunnel does not terminate TLS.
func echoServer(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	return ln.Addr().String()
}

func checkEcho(t *testing.T, c net.Conn, br *bufio.Reader) {
	t.Helper()
	msg := "not TLS, just bytes\n"
	if _, err := io.WriteString(c, msg); err != nil {
		t.Fatal(err)
	}
	got, err := br.ReadString('\n')
	if err != nil || got != msg {
		t.Errorf("echo got %q, %v", got, err)
	}
}

func TestTunnelHosts(t *testing.T) {
	echo := echoServer(t)
	h := newHarness(t, func(c *Config) { c.dialOverride["objects.example.com:443"] = echo })
	for _, target := range []string{"codeload.github.com:443", "Release-Assets.githubusercontent.com:443"} {
		h.p.cfg.dialOverride[target] = echo
		c, br, resp := h.rawConnect(target, h.basic())
		if resp.StatusCode != 200 {
			t.Fatalf("%s: got %d", target, resp.StatusCode)
		}
		checkEcho(t, c, br)
		if !strings.Contains(h.log.String(), "ghproxy: tunnel "+target) {
			t.Errorf("log: %s", h.log.String())
		}
	}
	// Every other target is refused before a dial, even one that would
	// connect.
	for _, target := range []string{"objects.example.com:443", "github.com:22", "codeload.github.com:80",
		"codeload.github.com.example.com:443", "127.0.0.1:443", "[::1]:443"} {
		_, _, resp := h.rawConnect(target, h.basic())
		if resp.StatusCode != 403 {
			t.Errorf("%s: got %d", target, resp.StatusCode)
		}
		if !strings.Contains(h.log.String(), "deny tunnel "+target+" rule=tunnel-target") {
			t.Errorf("%s: log: %s", target, h.log.String())
		}
	}
}

// TestTunnelAddrCheck covers the check after DNS. A name of the tunnel
// list cannot be pointed at loopback in a test without a fake resolver.
func TestTunnelAddrCheck(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:443": false, "[::1]:443": false, "169.254.169.254:443": false, "0.0.0.0:443": false,
		"[::ffff:127.0.0.1]:443": false, "224.0.0.1:443": false, "[fe80::1]:443": false, "140.82.121.4:443": true,
	} {
		if err := checkDialAddr("tcp4", addr, nil); (err == nil) != ok {
			t.Errorf("%s: got %v", addr, err)
		}
	}
}

func TestTunnelIdleTimeout(t *testing.T) {
	echo := echoServer(t)
	h := newHarness(t, func(c *Config) {
		c.dialOverride["codeload.github.com:443"] = echo
		c.tunnelIdle = 200 * time.Millisecond
	})
	c, br, resp := h.rawConnect("codeload.github.com:443", h.basic())
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := br.ReadByte(); err == nil {
		t.Error("idle tunnel still open")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Error("idle tunnel not closed by proxy")
	}
}

// fakeUpstreamProxy accepts CONNECT with the given auth and routes it.
func fakeUpstreamProxy(t *testing.T, auth string, routes map[string]string) (string, *[]string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	targets := &[]string{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				mu.Lock()
				*targets = append(*targets, req.Host)
				mu.Unlock()
				if req.Header.Get("Proxy-Authorization") != auth {
					io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\nContent-Length: 0\r\n\r\n")
					return
				}
				to, ok := routes[req.Host]
				if !ok {
					io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
					return
				}
				up, err := net.Dial("tcp", to)
				if err != nil {
					return
				}
				defer up.Close()
				io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
				go io.Copy(up, br)
				io.Copy(c, up)
			}()
		}
	}()
	return ln.Addr().String(), targets
}

func TestUpstreamProxy(t *testing.T) {
	echo := echoServer(t)
	var routes = map[string]string{"release-assets.githubusercontent.com:443": echo}
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("puser:ppass"))
	paddr, targets := fakeUpstreamProxy(t, auth, routes)
	h := newHarness(t, func(c *Config) {
		c.proxy = func(*url.URL) (*url.URL, error) { return url.Parse("http://puser:ppass@" + paddr) }
	})
	// The fake upstream proxy forwards GitHub to the fake upstream.
	routes["github.com:443"] = h.up.srv.Listener.Addr().String()
	// Only the proxy address may be dialed directly.
	h.p.cfg.dialOverride = nil

	c, br, resp := h.rawConnect("release-assets.githubusercontent.com:443", h.basic())
	if resp.StatusCode != 200 {
		t.Fatalf("tunnel got %d", resp.StatusCode)
	}
	checkEcho(t, c, br)

	req, _ := http.NewRequest("GET", "https://github.com/cli/cli/info/refs?service=git-upload-pack", nil)
	if code, _ := h.do(req); code != 200 {
		t.Fatalf("github via upstream proxy got %d", code)
	}
	if len(h.up.requests()) != 1 {
		t.Errorf("upstream saw %d", len(h.up.requests()))
	}
	got := strings.Join(*targets, ",")
	if !strings.Contains(got, "release-assets.githubusercontent.com:443") || !strings.Contains(got, "github.com:443") {
		t.Errorf("upstream proxy saw %s", got)
	}
	if strings.Contains(h.log.String(), "ppass") {
		t.Error("upstream proxy password in log")
	}
}

// badProxyErr is shaped like the error Go returns for a proxy URL that does
// not parse. It holds the password.
var badProxyErr = errors.New(`invalid proxy address "http://puser:s3cret%zz@proxy.example:3128": bad escape`)

func TestBadProxySettingFailsStart(t *testing.T) {
	c, _ := ca.LoadOrCreate(t.TempDir())
	_, err := Start(context.Background(), Config{CA: c, proxy: func(*url.URL) (*url.URL, error) { return nil, badProxyErr }})
	if err == nil || strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), "bad upstream proxy setting") {
		t.Errorf("got %v", err)
	}
}

func TestProxySchemeRefused(t *testing.T) {
	c, _ := ca.LoadOrCreate(t.TempDir())
	for _, raw := range []string{"socks5://u:s3cret@127.0.0.1:1080", "ftp://127.0.0.1:21"} {
		pu, _ := url.Parse(raw)
		_, err := Start(context.Background(), Config{CA: c, proxy: func(*url.URL) (*url.URL, error) { return pu, nil }})
		if err == nil || strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), "use http or https") {
			t.Errorf("%s: got %v", pu.Scheme, err)
		}
	}
}

// TestBadProxySettingNotLogged covers a bad setting that Start cannot see,
// for example when NO_PROXY covers the GitHub hosts at start.
func TestBadProxySettingNotLogged(t *testing.T) {
	var broken atomic.Bool
	h := newHarness(t, func(c *Config) {
		c.proxy = func(*url.URL) (*url.URL, error) {
			if broken.Load() {
				return nil, badProxyErr
			}
			return nil, nil
		}
	})
	broken.Store(true)
	req, _ := http.NewRequest("GET", "https://api.github.com/user", nil)
	if code, body := h.do(req); code != 502 || strings.Contains(body, "s3cret") {
		t.Errorf("forward got %d %q", code, body)
	}
	_, _, resp := h.rawConnect("codeload.github.com:443", h.basic())
	if resp.StatusCode != 502 {
		t.Errorf("tunnel got %d", resp.StatusCode)
	}
	lg := h.log.String()
	if strings.Contains(lg, "s3cret") || strings.Contains(lg, "puser") {
		t.Errorf("proxy URL in log:\n%s", lg)
	}
	if n := strings.Count(lg, "bad upstream proxy setting"); n != 2 {
		t.Errorf("want 2 fixed error lines, got %d:\n%s", n, lg)
	}
}

func TestTokenNeverInLog(t *testing.T) {
	h := newHarness(t, nil)
	for _, u := range []string{
		"https://github.com/cli/cli.git/info/refs?service=git-upload-pack",
		"https://github.com/o/r.git/info/refs?service=git-receive-pack",
		"https://api.github.com/user",
		"https://api.github.com/" + testToken,
	} {
		req, _ := http.NewRequest("GET", u, nil)
		h.do(req)
	}
	// An upstream error path.
	h.p.cfg.dialOverride["api.github.com:443"] = "127.0.0.1:1"
	h.p.transport.CloseIdleConnections()
	req, _ := http.NewRequest("GET", "https://api.github.com/user", nil)
	code, body := h.do(req)
	if code != 502 || strings.Contains(body, testToken) {
		t.Errorf("got %d %q", code, body)
	}
	lg := h.log.String()
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + testToken))
	if strings.Contains(lg, testToken) || strings.Contains(lg, basic) {
		t.Errorf("token in log:\n%s", lg)
	}
	if !strings.Contains(lg, "upstream-error") {
		t.Errorf("no upstream error logged:\n%s", lg)
	}
}

func TestExtraCAFile(t *testing.T) {
	extra, err := ca.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "extra.pem")
	os.WriteFile(f, extra.CertPEM(), 0o600)
	pool, err := upstreamRoots(Config{roots: x509.NewCertPool(), ExtraCAFile: f})
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := extra.IssueLeaf("github.com")
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "github.com"}); err != nil {
		t.Errorf("extra CA not trusted: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.pem")
	os.WriteFile(bad, []byte("nope"), 0o600)
	if _, err := upstreamRoots(Config{roots: x509.NewCertPool(), ExtraCAFile: bad}); err == nil {
		t.Error("want error for a file without certs")
	}
}

func TestStartValidation(t *testing.T) {
	c, _ := ca.LoadOrCreate(t.TempDir())
	if _, err := Start(context.Background(), Config{}); err == nil {
		t.Error("want error without CA")
	}
	_, err := Start(context.Background(), Config{CA: c, Token: "bad token\r\nX: y"})
	if err == nil || strings.Contains(err.Error(), "bad token") {
		t.Errorf("got %v", err)
	}
}

func TestEmptyTokenSendsNoAuth(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Token = "" })
	req, _ := http.NewRequest("GET", "https://api.github.com/user", nil)
	req.Header.Set("Authorization", "token dummy")
	if code, _ := h.do(req); code != 200 {
		t.Fatalf("got %d", code)
	}
	if a := h.up.requests()[0].Header.Get("Authorization"); a != "" {
		t.Errorf("Authorization %q", a)
	}
}

func TestCloseClosesConnections(t *testing.T) {
	echo := echoServer(t)
	h := newHarness(t, func(c *Config) { c.dialOverride["codeload.github.com:443"] = echo })
	c, br, resp := h.rawConnect("codeload.github.com:443", h.basic())
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	tc, _ := h.innerTLS("github.com")
	if err := h.p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.p.Close(); err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := br.ReadByte(); err == nil {
		t.Error("tunnel still open")
	}
	tc.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := tc.Read(make([]byte, 1)); err == nil {
		t.Error("intercepted connection still open")
	}
	if _, err := net.DialTimeout("tcp", h.proxyAddr(), time.Second); err == nil {
		t.Error("listener still open")
	}
}

func TestContextCancelCloses(t *testing.T) {
	c, _ := ca.LoadOrCreate(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	p, err := Start(ctx, Config{CA: c})
	if err != nil {
		t.Fatal(err)
	}
	addr := p.ln.Addr().String()
	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := net.DialTimeout("tcp", addr, 100*time.Millisecond); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("listener still open after cancel")
}

func TestTrailerAuthorizationDropped(t *testing.T) {
	h := newHarness(t, nil)
	tc, br := h.innerTLS("github.com")
	io.WriteString(tc, "POST /cli/cli.git/git-upload-pack HTTP/1.1\r\nHost: github.com\r\n"+
		"Transfer-Encoding: chunked\r\nTrailer: Authorization\r\n\r\n"+
		"4\r\ndata\r\n0\r\nAuthorization: token evil\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("got %d", resp.StatusCode)
	}
	s := h.up.requests()[0]
	if len(s.Trailer) != 0 || string(s.Body) != "data" {
		t.Errorf("trailer %v body %q", s.Trailer, s.Body)
	}
	if got := s.Header.Values("Authorization"); len(got) != 1 || !strings.HasPrefix(got[0], "Basic ") {
		t.Errorf("Authorization %q", got)
	}
}

func TestTokenFromGH(t *testing.T) {
	dir := t.TempDir()
	write := func(script string) {
		f := filepath.Join(dir, "gh")
		os.WriteFile(f, []byte("#!/bin/sh\n"+script+"\n"), 0o700)
		ghCmd = f
	}
	t.Cleanup(func() { ghCmd = "gh" })

	write(`[ "$*" = "auth token --hostname github.com" ] || exit 9; echo gho_abc123`)
	tok, err := TokenFromGH(context.Background())
	if err != nil || tok != "gho_abc123" {
		t.Errorf("got %q %v", tok, err)
	}

	write(`echo gho_partial; echo "no oauth token found for github.com" >&2; exit 1`)
	_, err = TokenFromGH(context.Background())
	if err == nil || strings.Contains(err.Error(), "gho_partial") || !strings.Contains(err.Error(), "no oauth token") {
		t.Errorf("got %v", err)
	}

	write(`echo ""`)
	if _, err := TokenFromGH(context.Background()); err == nil {
		t.Error("want error for empty token")
	}
}
