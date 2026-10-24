// Package fakegithub is a fake github.com and api.github.com for tests. It
// never contacts the real GitHub.
//
// It serves:
//   - git smart HTTP for a local bare repo, fetch only, through
//     git http-backend. Any receive-pack request is recorded and refused.
//   - GET /user on api.github.com, with the login fake-user
//   - POST /graphql on api.github.com, with a small fixed answer
//
// All endpoints need the fake token, in the form the GitHub proxy sends
// it. Every request is recorded, so tests can check what arrived.
package fakegithub

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"stillsuit/internal/ca"
)

const (
	// Token is the fake GitHub token. Give it to the proxy as Config.Token.
	Token = "fake-github-token-for-stillsuit-tests"
	// Login is what GET /user returns.
	Login = "fake-user"
	// RepoURL is the URL of the fake repo, as a client uses it.
	RepoURL = "https://github.com/fake-owner/fake-repo.git"

	repoPath   = "/fake-owner/fake-repo.git"
	hostGit    = "github.com"
	hostAPI    = "api.github.com"
	gqlAnswer  = `{"data":{"viewer":{"login":"` + Login + `"}}}`
	userAnswer = `{"login":"` + Login + `"}`
)

// Request is one request the fake server got.
type Request struct {
	Method        string
	Host          string
	Path          string
	Query         string
	Authorization string
}

// Server is a running fake GitHub on 127.0.0.1.
type Server struct {
	// Addr is the host:port to dial for both GitHub hosts.
	Addr string
	// Roots trusts the server certificates.
	Roots *x509.CertPool
	// Head is the commit of the main branch in the fake repo.
	Head string

	srv *httptest.Server
	git http.Handler

	mu          sync.Mutex
	reqs        []Request
	receivePack []Request
	graphql     []string
}

// New starts a fake GitHub. It stops when the test ends.
func New(t testing.TB) *Server {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("no git: %v", err)
	}

	root := t.TempDir()
	home := t.TempDir()
	bare := filepath.Join(root, filepath.FromSlash(repoPath))
	gitEnv := []string{
		"HOME=" + home,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=fake", "GIT_AUTHOR_EMAIL=fake@example.com",
		"GIT_COMMITTER_NAME=fake", "GIT_COMMITTER_EMAIL=fake@example.com",
	}
	gitRun := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Env = append(os.Environ(), gitEnv...)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("fakegithub: git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	gitRun("", "init", "-q", "--bare", bare)
	tree := gitRun("", "--git-dir", bare, "mktree")
	head := gitRun("", "--git-dir", bare, "commit-tree", tree, "-m", "fake commit")
	gitRun("", "--git-dir", bare, "update-ref", "refs/heads/main", head)
	gitRun("", "--git-dir", bare, "symbolic-ref", "HEAD", "refs/heads/main")

	fakeCA, err := ca.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var certs []tls.Certificate
	for _, h := range []string{hostGit, hostAPI} {
		leaf, err := fakeCA.IssueLeaf(h)
		if err != nil {
			t.Fatal(err)
		}
		certs = append(certs, *leaf)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(fakeCA.CertPEM())

	s := &Server{
		Roots: roots,
		Head:  head,
		git: &cgi.Handler{
			Path: gitBin,
			Args: []string{"http-backend"},
			// git http-backend runs other git commands.
			InheritEnv: []string{"PATH"},
			Env: append([]string{
				"GIT_PROJECT_ROOT=" + root,
				"GIT_HTTP_EXPORT_ALL=1",
			}, gitEnv...),
		},
	}
	s.srv = httptest.NewUnstartedServer(s)
	s.srv.TLS = &tls.Config{Certificates: certs, MinVersion: tls.VersionTLS12}
	s.srv.StartTLS()
	t.Cleanup(s.srv.Close)
	s.Addr = s.srv.Listener.Addr().String()
	return s
}

// ServeHTTP records the request and serves it.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := strings.TrimSuffix(strings.ToLower(r.Host), ":443")
	rec := Request{
		Method:        r.Method,
		Host:          host,
		Path:          r.URL.EscapedPath(),
		Query:         r.URL.RawQuery,
		Authorization: r.Header.Get("Authorization"),
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, rec)
	s.mu.Unlock()

	switch host {
	case hostGit:
		s.serveGit(w, r, rec)
	case hostAPI:
		s.serveAPI(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) serveGit(w http.ResponseWriter, r *http.Request, rec Request) {
	if strings.HasSuffix(r.URL.Path, "/git-receive-pack") || r.URL.Query().Get("service") == "git-receive-pack" {
		s.mu.Lock()
		s.receivePack = append(s.receivePack, rec)
		s.mu.Unlock()
		http.Error(w, "fakegithub: receive-pack is not served", http.StatusForbidden)
		return
	}
	if r.Header.Get("Authorization") != wantAuth(hostGit) {
		w.Header().Set("WWW-Authenticate", `Basic realm="fakegithub"`)
		http.Error(w, "fakegithub: bad credentials", http.StatusUnauthorized)
		return
	}
	s.git.ServeHTTP(w, r)
}

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != wantAuth(hostAPI) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"message":"Bad credentials"}`)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/user":
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, userAnswer)
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		s.mu.Lock()
		s.graphql = append(s.graphql, string(body))
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, gqlAnswer)
	default:
		http.NotFound(w, r)
	}
}

// wantAuth is the Authorization header the proxy sends for host.
func wantAuth(host string) string {
	if host == hostGit {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+Token))
	}
	return "token " + Token
}

// Requests returns all requests so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.reqs...)
}

// ReceivePack returns the requests that asked for receive-pack. A test
// fails if there is any.
func (s *Server) ReceivePack() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.receivePack...)
}

// GraphQLBodies returns the bodies of all POST /graphql requests.
func (s *Server) GraphQLBodies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.graphql...)
}

var (
	allowLine  = regexp.MustCompile(`ghproxy: allow (\S+) (\S+) (\S+) rule=`)
	tunnelLine = regexp.MustCompile(`ghproxy: (tunnel|upstream-error) `)
)

// Verify checks the fake server against the proxy log:
//   - every request the proxy allowed reached the fake server, and nothing
//     else did. So nothing allowed went to the real GitHub.
//   - the proxy opened no tunnel to any other host
//   - every request carried the fake token, not a header from the client
//   - no request asked for receive-pack
//
// It waits up to a few seconds for the server to record late requests.
func (s *Server) Verify(t testing.TB, proxyLog string) {
	t.Helper()
	for _, m := range tunnelLine.FindAllString(proxyLog, -1) {
		t.Errorf("proxy log has %q, nothing may leave the host but to the fake GitHub", m)
	}

	want := map[string]int{}
	for _, m := range allowLine.FindAllStringSubmatch(proxyLog, -1) {
		want[m[1]+" "+m[2]+" "+m[3]]++
	}
	var got map[string]int
	var reqs []Request
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		reqs = s.Requests()
		got = map[string]int{}
		for _, r := range reqs {
			got[r.Method+" "+r.Host+" "+r.Path]++
		}
		if equalCounts(want, got) || time.Now().After(deadline) {
			break
		}
	}
	if !equalCounts(want, got) {
		t.Errorf("allowed by proxy %v, seen by fake GitHub %v", want, got)
	}
	for _, r := range reqs {
		if r.Authorization != wantAuth(r.Host) {
			t.Errorf("%s %s %s: Authorization is not the fake token", r.Method, r.Host, r.Path)
		}
	}
	for _, r := range s.ReceivePack() {
		t.Errorf("receive-pack reached the fake GitHub: %s %s?%s", r.Method, r.Path, r.Query)
	}
}

func equalCounts(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
