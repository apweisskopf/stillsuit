package gitlab

import (
	"bufio"
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestClient(t *testing.T, f *fakeGitLab) *client {
	t.Helper()
	cfg := f.testConfig(t, io.Discard)
	c, err := newClient(clientOptions{
		host: testHost, token: fakeHostToken, extraCAFile: cfg.ExtraCAFile,
		dialOverride: cfg.dialOverride, proxy: cfg.proxy, roots: cfg.roots,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// projectQueries returns the id_after of each project list request, "-"
// for none.
func projectQueries(f *fakeGitLab) []string {
	var out []string
	for _, r := range f.requestsTo(http.MethodGet, "/api/v4/projects") {
		if v, ok := r.Query["id_after"]; ok {
			out = append(out, v[0])
		} else {
			out = append(out, "-")
		}
	}
	return out
}

func idRange(from, to int64) []int64 {
	var ids []int64
	for i := from; i <= to; i++ {
		ids = append(ids, i)
	}
	return ids
}

func TestListProjectsPaging(t *testing.T) {
	f := newFakeGitLab(t)
	f.addProjects(idRange(1, 120)...)
	f.addProjects(idRange(500, 629)...)
	got, err := listProjects(context.Background(), newTestClient(t, f))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 250 || got[0].ID != 1 || got[249].ID != 629 {
		t.Errorf("got %d projects", len(got))
	}
	if q := strings.Join(projectQueries(f), " "); q != "- 100 579" {
		t.Errorf("id_after %q", q)
	}
	r := f.requestsTo(http.MethodGet, "/api/v4/projects")[1]
	want := url.Values{
		"membership": {"true"}, "simple": {"true"}, "order_by": {"id"}, "sort": {"asc"},
		"per_page": {"100"}, "id_after": {"100"},
	}
	if r.Query.Encode() != want.Encode() {
		t.Errorf("query %s, want %s", r.Query.Encode(), want.Encode())
	}
}

func TestListProjectsLastPageFull(t *testing.T) {
	f := newFakeGitLab(t)
	f.addProjects(idRange(1, 200)...)
	got, err := listProjects(context.Background(), newTestClient(t, f))
	if err != nil || len(got) != 200 {
		t.Fatalf("got %d %v", len(got), err)
	}
	if q := strings.Join(projectQueries(f), " "); q != "- 100 200" {
		t.Errorf("id_after %q", q)
	}
}

func TestListProjectsIDNotAboveIDAfter(t *testing.T) {
	for name, page2 := range map[string]string{
		"equal":     `[{"id":100,"path_with_namespace":"a/b"}]`,
		"below":     `[{"id":7,"path_with_namespace":"a/b"}]`,
		"unordered": `[{"id":150,"path_with_namespace":"a/b"},{"id":120,"path_with_namespace":"a/c"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeGitLab(t)
			f.addProjects(idRange(1, 100)...)
			f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Query().Get("id_after") != "100" {
					return false
				}
				w.Write([]byte(page2))
				return true
			})
			_, err := listProjects(context.Background(), newTestClient(t, f))
			if err == nil || !strings.Contains(err.Error(), "not above") {
				t.Errorf("got %v", err)
			}
		})
	}
}

// Page URLs come from stillsuit only. Link and x-next-page are ignored.
func TestListProjectsIgnoresNextHeaders(t *testing.T) {
	var other atomic.Int32
	otherSrv := newFakeGitLab(t)
	otherSrv.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		other.Add(1)
		return false
	})
	f := newFakeGitLab(t)
	f.addProjects(idRange(1, 150)...)
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Link", `<https://evil.test/api/v4/projects?page=2>; rel="next", <`+otherSrv.srv.URL+`/next>; rel="next"`)
		w.Header().Set("X-Next-Page", otherSrv.srv.URL+"/x")
		w.Header().Set("X-Page", "1")
		return false
	})
	got, err := listProjects(context.Background(), newTestClient(t, f))
	if err != nil || len(got) != 150 {
		t.Fatalf("got %d %v", len(got), err)
	}
	if q := strings.Join(projectQueries(f), " "); q != "- 100" {
		t.Errorf("id_after %q", q)
	}
	if other.Load() != 0 {
		t.Error("a header URL was followed")
	}
	for _, r := range f.requests() {
		if r.Path != "/api/v4/projects" || r.Query.Has("page") {
			t.Errorf("unexpected request %s %s?%s", r.Method, r.Path, r.Query.Encode())
		}
	}
}

func TestRedirectIsError(t *testing.T) {
	f := newFakeGitLab(t)
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/moved" {
			return false
		}
		http.Redirect(w, r, "/moved", http.StatusFound)
		return true
	})
	_, err := listProjects(context.Background(), newTestClient(t, f))
	if err == nil || !strings.Contains(err.Error(), "302") {
		t.Errorf("got %v", err)
	}
	if n := len(f.requestsTo(http.MethodGet, "/moved")); n != 0 {
		t.Errorf("redirect followed %d times", n)
	}
}

func TestStatusErrorText(t *testing.T) {
	f := newFakeGitLab(t)
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"message": map[string]any{"name": []string{"is " + strings.Repeat("x", 300)}},
		})
		return true
	})
	c := newTestClient(t, f)
	q := url.Values{"search": {"secret-query"}}
	_, err := c.call(context.Background(), http.MethodGet, apiPrefix+"/personal_access_tokens", q, nil, http.StatusOK)
	var se *statusError
	if !errors.As(err, &se) || se.Status != 422 {
		t.Fatalf("got %v", err)
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "gitlab: GET /api/v4/personal_access_tokens: 422 Unprocessable Entity: {") {
		t.Errorf("got %q", msg)
	}
	if strings.Contains(msg, "secret-query") || strings.Contains(msg, fakeHostToken) || len(se.Message) != 200 {
		t.Errorf("got %q (%d bytes of message)", msg, len(se.Message))
	}

	for body, want := range map[string]string{
		`{"message":"403 Forbidden"}`:            "403 Forbidden",
		`{"error":"insufficient_scope"}`:         "insufficient_scope",
		`{"message":"line\nbreak"}`:              "line?break",
		`not json`:                               "",
		`{"message":null,"error":"invalid_tok"}`: "invalid_tok",
	} {
		if got := gitlabMessage([]byte(body)); got != want {
			t.Errorf("gitlabMessage(%s) = %q, want %q", body, got, want)
		}
	}
}

func TestCallTimeout(t *testing.T) {
	f := newFakeGitLab(t)
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		return true
	})
	old := callTimeout
	callTimeout = 200 * time.Millisecond
	t.Cleanup(func() { callTimeout = old })
	start := time.Now()
	_, err := listProjects(context.Background(), newTestClient(t, f))
	if err == nil || !strings.Contains(err.Error(), "GET /api/v4/projects") {
		t.Errorf("got %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %s", d)
	}
}

// The timeout covers the body too.
func TestCallTimeoutSlowBody(t *testing.T) {
	f := newFakeGitLab(t)
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("["))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		return true
	})
	old := callTimeout
	callTimeout = 300 * time.Millisecond
	t.Cleanup(func() { callTimeout = old })
	if _, err := listProjects(context.Background(), newTestClient(t, f)); err == nil {
		t.Error("want a timeout")
	}
}

func TestBodyCap(t *testing.T) {
	f := newFakeGitLab(t)
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(strings.Repeat(" ", maxBody+1)))
		return true
	})
	_, err := listProjects(context.Background(), newTestClient(t, f))
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("got %v", err)
	}
}

func TestPageCap(t *testing.T) {
	f := newFakeGitLab(t)
	f.endless = true
	_, err := listProjects(context.Background(), newTestClient(t, f))
	if err == nil || !strings.Contains(err.Error(), "more than 100 pages") {
		t.Errorf("got %v", err)
	}
	if n := len(f.requestsTo(http.MethodGet, "/api/v4/projects")); n != maxPages+1 {
		t.Errorf("%d pages fetched", n)
	}
}

func TestPageCapExactlyFull(t *testing.T) {
	f := newFakeGitLab(t)
	f.addProjects(idRange(1, maxPages*perPage)...)
	got, err := listProjects(context.Background(), newTestClient(t, f))
	if err != nil || len(got) != maxPages*perPage {
		t.Fatalf("got %d %v", len(got), err)
	}
	if n := len(f.requestsTo(http.MethodGet, "/api/v4/projects")); n != maxPages+1 {
		t.Errorf("%d pages fetched", n)
	}
}

func TestPageCapOneMore(t *testing.T) {
	f := newFakeGitLab(t)
	f.addProjects(idRange(1, maxPages*perPage+1)...)
	_, err := listProjects(context.Background(), newTestClient(t, f))
	if err == nil || !strings.Contains(err.Error(), "more than 100 pages") {
		t.Errorf("got %v", err)
	}
}

func TestListTimeCap(t *testing.T) {
	f := newFakeGitLab(t)
	f.endless = true
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		time.Sleep(50 * time.Millisecond)
		return false
	})
	old := listTimeout
	listTimeout = 300 * time.Millisecond
	t.Cleanup(func() { listTimeout = old })
	_, err := listProjects(context.Background(), newTestClient(t, f))
	if err == nil || !strings.Contains(err.Error(), "took longer than") {
		t.Errorf("got %v", err)
	}
}

// Every request carries the host token as Bearer and no other credential.
func checkAuth(t *testing.T, f *fakeGitLab, tokens ...string) {
	t.Helper()
	if len(tokens) == 0 {
		tokens = []string{fakeHostToken}
	}
	reqs := f.requests()
	if len(reqs) == 0 {
		t.Fatal("no requests")
	}
	for _, r := range reqs {
		auth := r.Header.Values("Authorization")
		ok := len(auth) == 1
		if ok {
			ok = false
			for _, tok := range tokens {
				if auth[0] == "Bearer "+tok {
					ok = true
				}
			}
		}
		if !ok {
			t.Errorf("%s %s: Authorization %q", r.Method, r.Path, auth)
		}
		for _, h := range []string{"Private-Token", "Job-Token", "Cookie", "Proxy-Authorization"} {
			if r.Header.Get(h) != "" {
				t.Errorf("%s %s: has %s", r.Method, r.Path, h)
			}
		}
		for _, tok := range tokens {
			if strings.Contains(r.Query.Encode(), tok) || strings.Contains(string(r.Body), tok) {
				t.Errorf("%s %s: token outside the header", r.Method, r.Path)
			}
		}
	}
}

func TestTLSNeedsTheCA(t *testing.T) {
	f := newFakeGitLab(t)
	cfg := f.testConfig(t, io.Discard)
	c, err := newClient(clientOptions{
		host: testHost, token: fakeHostToken,
		dialOverride: cfg.dialOverride, proxy: cfg.proxy, roots: x509.NewCertPool(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := listProjects(context.Background(), c); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("got %v", err)
	}
}

// The extra CA file adds to the roots and does not change them.
func TestHostRootsAdds(t *testing.T) {
	f := newFakeGitLab(t)
	base := x509.NewCertPool()
	pool, err := hostRoots(base, f.caFile)
	if err != nil {
		t.Fatal(err)
	}
	if pool.Equal(base) || !base.Equal(x509.NewCertPool()) {
		t.Error("the base pool must stay as it is")
	}
	if _, err := hostRoots(base, f.srv.Listener.Addr().String()); err == nil {
		t.Error("want an error for a missing file")
	}
}

func TestBadProxy(t *testing.T) {
	for name, tc := range map[string]struct {
		proxy func(*url.URL) (*url.URL, error)
		want  string
	}{
		"error": {func(*url.URL) (*url.URL, error) {
			return nil, errors.New("parse http://user:pw@proxy: bad")
		}, "check HTTPS_PROXY"},
		"socks": {func(*url.URL) (*url.URL, error) {
			return &url.URL{Scheme: "socks5", Host: "proxy:1080"}, nil
		}, `scheme "socks5"`},
	} {
		_, err := newClient(clientOptions{host: testHost, token: fakeHostToken, proxy: tc.proxy, roots: x509.NewCertPool()})
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "pw@") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// connectProxy starts an upstream proxy that tunnels every CONNECT to the
// fake. It returns the proxy address and the host of the last CONNECT.
func connectProxy(t *testing.T, f *fakeGitLab) (string, func() string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var connects atomic.Value
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				br := bufio.NewReader(conn)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				connects.Store(req.Host)
				up, err := net.Dial("tcp", f.srv.Listener.Addr().String())
				if err != nil {
					return
				}
				defer up.Close()
				io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
				go io.Copy(up, br)
				io.Copy(conn, up)
			}()
		}
	}()
	return ln.Addr().String(), func() string {
		h, _ := connects.Load().(string)
		return h
	}
}

// With an upstream proxy, the call goes through a CONNECT tunnel to the
// host on port 443.
func TestUpstreamProxy(t *testing.T) {
	f := newFakeGitLab(t)
	f.addProjects(1, 2)
	addr, connected := connectProxy(t, f)
	cfg := f.testConfig(t, io.Discard)
	c, err := newClient(clientOptions{
		host: testHost, token: fakeHostToken, extraCAFile: cfg.ExtraCAFile, roots: cfg.roots,
		proxy: func(u *url.URL) (*url.URL, error) {
			return &url.URL{Scheme: "http", Host: addr}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := listProjects(context.Background(), c)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %d %v", len(got), err)
	}
	if h := connected(); h != testHost+":443" {
		t.Errorf("CONNECT %q", h)
	}
}

// envProxyCase is the env var that tells a child test process which case
// of TestUpstreamProxyFromEnv to run.
const envProxyCase = "STILLSUIT_TEST_PROXY_CASE"

// Without the test hook, the client reads HTTPS_PROXY and NO_PROXY from
// the env. HTTP_PROXY alone is not used, every URL is https. The standard
// library reads the env once per process, so each case runs in a child
// process of the test binary.
func TestUpstreamProxyFromEnv(t *testing.T) {
	cases := map[string]struct {
		https, http, no string
		tunnel          bool
	}{
		"https_proxy": {https: "proxy", http: "", no: "", tunnel: true},
		"no_proxy":    {https: "proxy", http: "", no: testHost, tunnel: false},
		"http_proxy":  {https: "", http: "proxy", no: "", tunnel: false},
	}
	name := os.Getenv(envProxyCase)
	if name == "" {
		for name := range cases {
			t.Run(name, func(t *testing.T) {
				t.Setenv(envProxyCase, name)
				cmd := exec.Command(os.Args[0], "-test.run=^TestUpstreamProxyFromEnv$", "-test.count=1")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("%v\n%s", err, out)
				}
			})
		}
		return
	}
	tc, ok := cases[name]
	if !ok {
		t.Fatalf("unknown case %q", name)
	}
	f := newFakeGitLab(t)
	f.addProjects(1, 2)
	addr, connected := connectProxy(t, f)
	proxyURL := map[string]string{"": "", "proxy": "http://" + addr}
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy", "REQUEST_METHOD"} {
		t.Setenv(k, "")
	}
	t.Setenv("HTTPS_PROXY", proxyURL[tc.https])
	t.Setenv("HTTP_PROXY", proxyURL[tc.http])
	t.Setenv("NO_PROXY", tc.no)
	cfg := f.testConfig(t, io.Discard)
	c, err := newClient(clientOptions{
		host: testHost, token: fakeHostToken, extraCAFile: cfg.ExtraCAFile, roots: cfg.roots,
		dialOverride: cfg.dialOverride,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := listProjects(context.Background(), c)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %d %v", len(got), err)
	}
	h := connected()
	if tc.tunnel && h != testHost+":443" {
		t.Errorf("CONNECT %q, want %q", h, testHost+":443")
	}
	if !tc.tunnel && h != "" {
		t.Errorf("CONNECT %q, want a direct call", h)
	}
}
