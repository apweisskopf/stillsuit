// Package fakegithub is a fake github.com, api.github.com and
// uploads.github.com for tests. It never contacts the real GitHub.
//
// It serves:
//   - git smart HTTP for a local bare repo through git http-backend.
//     Fetch always works. Push (receive-pack) works only in write mode.
//     In read mode it is recorded and refused.
//     After SetPublic, fetch also works without a token.
//   - GET /user on api.github.com, with the login fake-user
//   - POST /graphql on api.github.com: the node lookups of the GitHub
//     proxy, a small fixed answer for other queries, and a generic
//     answer for mutations
//   - the release routes on api.github.com: create, update, update an
//     asset and generate-notes
//   - the release asset upload on uploads.github.com
//
// All other endpoints need the fake token, in the form the GitHub proxy
// sends it. Every request is recorded, so tests can check what arrived. In
// read mode every write is refused.
package fakegithub

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
	// Repo is the fake repo as "owner/repo".
	Repo = "fake-owner/fake-repo"

	// Node ids that the node lookup knows from the start. They all
	// belong to Repo.
	RepoNodeID        = "R_fakeRepo"
	PullRequestNodeID = "PR_fakePullRequest"
	IssueNodeID       = "I_fakeIssue"
	CommentNodeID     = "IC_fakeComment"

	repoPath    = "/" + Repo + ".git"
	hostGit     = "github.com"
	hostAPI     = "api.github.com"
	hostUploads = "uploads.github.com"
	gqlAnswer   = `{"data":{"viewer":{"login":"` + Login + `"}}}`
	userAnswer  = `{"login":"` + Login + `"}`
)

// Request is one request the fake server got.
type Request struct {
	Method        string
	Host          string
	Path          string
	Query         string
	Authorization string
	// Write is true for a request that changes something on GitHub: a
	// push, a release write, an asset upload or a GraphQL mutation.
	Write bool
	// Lookup is true for the node lookup of the GitHub proxy.
	Lookup bool
	// Size is the length of the body.
	Size int
}

// Node is what the node lookup answers for an id.
type Node struct {
	// Type is the GraphQL type, for example Repository or Issue.
	Type string
	// Repo is "owner/repo".
	Repo string
}

// Server is a running fake GitHub on 127.0.0.1.
type Server struct {
	// Addr is the host:port to dial for all GitHub hosts.
	Addr string
	// Roots trusts the server certificates.
	Roots *x509.CertPool
	// Head is the commit of the main branch in the fake repo.
	Head string

	write  bool
	srv    *httptest.Server
	git    http.Handler
	gitBin string
	bare   string
	gitEnv []string

	mu          sync.Mutex
	reqs        []Request
	receivePack []Request
	graphql     []string
	nodes       map[string]Node
	public      bool
}

// New starts a fake GitHub in read mode. It refuses every write. It
// stops when the test ends.
func New(t testing.TB) *Server {
	t.Helper()
	return start(t, false)
}

// NewWrite starts a fake GitHub in write mode. It serves pushes to the
// fake repo, the release routes, asset uploads and mutations. It stops
// when the test ends.
func NewWrite(t testing.TB) *Server {
	t.Helper()
	return start(t, true)
}

func start(t testing.TB, write bool) *Server {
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
	s := &Server{write: write, gitBin: gitBin, bare: bare, gitEnv: gitEnv}
	s.gitRun(t, "init", "-q", "--bare", bare)
	tree := s.gitRun(t, "--git-dir", bare, "mktree")
	head := s.gitRun(t, "--git-dir", bare, "commit-tree", tree, "-m", "fake commit")
	s.gitRun(t, "--git-dir", bare, "update-ref", "refs/heads/main", head)
	s.gitRun(t, "--git-dir", bare, "symbolic-ref", "HEAD", "refs/heads/main")
	if write {
		s.gitRun(t, "--git-dir", bare, "config", "http.receivepack", "true")
	}

	fakeCA, err := ca.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var certs []tls.Certificate
	for _, h := range []string{hostGit, hostAPI, hostUploads} {
		leaf, err := fakeCA.IssueLeaf(h)
		if err != nil {
			t.Fatal(err)
		}
		certs = append(certs, *leaf)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(fakeCA.CertPEM())

	s.Roots = roots
	s.Head = head
	s.nodes = map[string]Node{
		RepoNodeID:        {"Repository", Repo},
		PullRequestNodeID: {"PullRequest", Repo},
		IssueNodeID:       {"Issue", Repo},
		CommentNodeID:     {"IssueComment", Repo},
	}
	s.git = &cgi.Handler{
		Path: gitBin,
		Args: []string{"http-backend"},
		// git http-backend runs other git commands.
		InheritEnv: []string{"PATH"},
		Env: append([]string{
			"GIT_PROJECT_ROOT=" + root,
			"GIT_HTTP_EXPORT_ALL=1",
		}, gitEnv...),
	}
	s.srv = httptest.NewUnstartedServer(s)
	s.srv.TLS = &tls.Config{Certificates: certs, MinVersion: tls.VersionTLS12}
	s.srv.StartTLS()
	t.Cleanup(s.srv.Close)
	s.Addr = s.srv.Listener.Addr().String()
	return s
}

func (s *Server) gitRun(t testing.TB, args ...string) string {
	t.Helper()
	cmd := exec.Command(s.gitBin, args...)
	cmd.Env = append(os.Environ(), s.gitEnv...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fakegithub: git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// Ref returns the commit of ref in the fake repo, or "" if it does not
// exist.
func (s *Server) Ref(t testing.TB, ref string) string {
	t.Helper()
	cmd := exec.Command(s.gitBin, "--git-dir", s.bare, "rev-parse", "--verify", "-q", ref)
	cmd.Env = append(os.Environ(), s.gitEnv...)
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

// SetNode sets what the node lookup answers for id. An empty Type
// removes the node, so the lookup finds nothing.
func (s *Server) SetNode(id string, n Node) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n.Type == "" {
		delete(s.nodes, id)
		return
	}
	s.nodes[id] = n
}

// SetPublic makes the fake repo public, so a fetch needs no token.
func (s *Server) SetPublic() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.public = true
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
	// The git handler reads the body itself. Other bodies are small,
	// except uploads, which are counted.
	var body []byte
	if host != hostGit {
		b, _ := io.ReadAll(r.Body)
		body = b
		rec.Size = len(b)
	}
	switch host {
	case hostGit:
		rec.Write = strings.HasSuffix(r.URL.Path, "/git-receive-pack") || r.URL.Query().Get("service") == "git-receive-pack"
	case hostAPI:
		if r.URL.Path == "/graphql" {
			rec.Lookup = isLookup(body)
			rec.Write = isMutation(body)
		} else {
			rec.Write = r.Method != http.MethodGet && r.Method != http.MethodHead
		}
	default:
		rec.Write = r.Method != http.MethodGet && r.Method != http.MethodHead
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, rec)
	if host == hostGit && rec.Write {
		s.receivePack = append(s.receivePack, rec)
	}
	anonymous := s.public && host == hostGit && !rec.Write && rec.Authorization == ""
	s.mu.Unlock()

	if rec.Authorization != wantAuth(host) && !anonymous {
		if host == hostGit {
			w.Header().Set("WWW-Authenticate", `Basic realm="fakegithub"`)
			http.Error(w, "fakegithub: bad credentials", http.StatusUnauthorized)
			return
		}
		writeJSON(w, http.StatusUnauthorized, `{"message":"Bad credentials"}`)
		return
	}
	if rec.Write && !s.write {
		http.Error(w, "fakegithub: writes are not served in read mode", http.StatusForbidden)
		return
	}
	switch host {
	case hostGit:
		s.git.ServeHTTP(w, r)
	case hostAPI:
		s.serveAPI(w, r, body)
	case hostUploads:
		s.serveUploads(w, r, body)
	default:
		http.NotFound(w, r)
	}
}

var (
	releasePath   = regexp.MustCompile(`^/repos/[^/]+/[^/]+/releases$`)
	releaseIDPath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/releases/([0-9]+)$`)
	assetIDPath   = regexp.MustCompile(`^/repos/[^/]+/[^/]+/releases/assets/([0-9]+)$`)
	notesPath     = regexp.MustCompile(`^/repos/[^/]+/[^/]+/releases/generate-notes$`)
	uploadPath    = regexp.MustCompile(`^/repos/[^/]+/[^/]+/releases/[0-9]+/assets$`)
	repoOf        = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/`)
)

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request, body []byte) {
	p := r.URL.Path
	switch {
	case r.Method == http.MethodGet && p == "/user":
		writeJSON(w, http.StatusOK, userAnswer)
	case r.Method == http.MethodPost && p == "/graphql":
		s.mu.Lock()
		s.graphql = append(s.graphql, string(body))
		s.mu.Unlock()
		switch {
		case isLookup(body):
			s.answerLookup(w, body)
		case isNodesLookup(body):
			s.answerNodesLookup(w, body)
		case isMutation(body):
			writeJSON(w, http.StatusOK, `{"data":{"result":{"clientMutationId":null}}}`)
		default:
			writeJSON(w, http.StatusOK, gqlAnswer)
		}
	case r.Method == http.MethodPost && releasePath.MatchString(p):
		writeJSON(w, http.StatusCreated, release(r, "1"))
	case r.Method == http.MethodPatch && releaseIDPath.MatchString(p):
		writeJSON(w, http.StatusOK, release(r, releaseIDPath.FindStringSubmatch(p)[1]))
	case r.Method == http.MethodPatch && assetIDPath.MatchString(p):
		writeJSON(w, http.StatusOK, fmt.Sprintf(`{"id":%s,"name":"asset"}`, assetIDPath.FindStringSubmatch(p)[1]))
	case r.Method == http.MethodPost && notesPath.MatchString(p):
		writeJSON(w, http.StatusOK, `{"name":"fake release","body":"fake notes"}`)
	default:
		http.NotFound(w, r)
	}
}

// release is a minimal release object.
func release(r *http.Request, id string) string {
	repo := repoOf.FindStringSubmatch(r.URL.Path)[1]
	b, _ := json.Marshal(map[string]any{
		"id":         json.Number(id),
		"tag_name":   "v1",
		"html_url":   "https://github.com/" + repo + "/releases/tag/v1",
		"upload_url": "https://uploads.github.com/repos/" + repo + "/releases/" + id + "/assets{?name,label}",
		"assets":     []any{},
	})
	return string(b)
}

func (s *Server) serveUploads(w http.ResponseWriter, r *http.Request, body []byte) {
	if r.Method != http.MethodPost || !uploadPath.MatchString(r.URL.Path) || r.URL.Query().Get("name") == "" {
		http.NotFound(w, r)
		return
	}
	b, _ := json.Marshal(map[string]any{"id": 2, "name": r.URL.Query().Get("name"), "size": len(body), "state": "uploaded"})
	writeJSON(w, http.StatusCreated, string(b))
}

// answerLookup answers the node lookup of the GitHub proxy.
func (s *Server) answerLookup(w http.ResponseWriter, body []byte) {
	var q struct {
		Variables struct {
			ID string `json:"id"`
		} `json:"variables"`
	}
	json.Unmarshal(body, &q)
	s.mu.Lock()
	n, ok := s.nodes[q.Variables.ID]
	s.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusOK, `{"data":{"node":null}}`)
		return
	}
	node := map[string]any{"__typename": n.Type}
	if n.Type == "Repository" {
		node["nameWithOwner"] = n.Repo
	} else {
		node["repository"] = map[string]string{"nameWithOwner": n.Repo}
	}
	b, _ := json.Marshal(map[string]any{"data": map[string]any{"node": node}})
	writeJSON(w, http.StatusOK, string(b))
}

// answerNodesLookup answers the fixed nodes(ids) query of the GitHub
// proxy. An id the fake does not know answers null.
func (s *Server) answerNodesLookup(w http.ResponseWriter, body []byte) {
	var q struct {
		Variables struct {
			IDs []string `json:"ids"`
		} `json:"variables"`
	}
	json.Unmarshal(body, &q)
	list := make([]any, 0, len(q.Variables.IDs))
	s.mu.Lock()
	for _, id := range q.Variables.IDs {
		n, ok := s.nodes[id]
		if !ok {
			list = append(list, nil)
			continue
		}
		node := map[string]any{"id": id, "__typename": n.Type}
		if n.Type != "Repository" {
			node["repository"] = map[string]string{"nameWithOwner": n.Repo}
		}
		list = append(list, node)
	}
	s.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"data": map[string]any{"nodes": list}})
	writeJSON(w, http.StatusOK, string(b))
}

// gqlQuery returns the query string of a GraphQL body.
func gqlQuery(body []byte) string {
	var q struct {
		Query string `json:"query"`
	}
	json.Unmarshal(body, &q)
	return strings.TrimSpace(q.Query)
}

// mutationWord finds the word mutation anywhere in a document, in any
// case. Comments and strings count too.
var mutationWord = regexp.MustCompile(`(?i)(^|[^_0-9a-z])mutation([^_0-9a-z]|$)`)

// isLookup reports whether body is the node lookup of the GitHub proxy.
// A document that may hold a mutation is never a lookup.
func isLookup(body []byte) bool {
	q := gqlQuery(body)
	return !isMutation(body) && strings.HasPrefix(q, "query") && strings.Contains(q, "node(id: $id)")
}

// isNodesLookup reports whether body is the nodes(ids) lookup of the
// GitHub proxy. A document that may hold a mutation is never a lookup.
func isNodesLookup(body []byte) bool {
	q := gqlQuery(body)
	return !isMutation(body) && strings.HasPrefix(q, "query") && strings.Contains(q, "nodes(ids: $ids)")
}

// isMutation reports whether body may hold a mutation. It flags any
// GraphQL body whose raw text has the word mutation, also after a
// comment or a query operation, and any body that is not a JSON object
// with a string query. False positives are fine in a fake, a missed
// mutation is not.
func isMutation(body []byte) bool {
	var q struct {
		Query *string `json:"query"`
	}
	if json.Unmarshal(body, &q) != nil || q.Query == nil {
		return true
	}
	return mutationWord.MatchString(*q.Query) || mutationWord.Match(body)
}

func writeJSON(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	io.WriteString(w, body)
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

// Writes returns the requests that change something on GitHub.
func (s *Server) Writes() []Request {
	var out []Request
	for _, r := range s.Requests() {
		if r.Write {
			out = append(out, r)
		}
	}
	return out
}

// ReceivePack returns the requests that asked for receive-pack.
func (s *Server) ReceivePack() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.receivePack...)
}

// GraphQLBodies returns the bodies of all POST /graphql requests,
// lookups included.
func (s *Server) GraphQLBodies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.graphql...)
}

var (
	allowLine  = regexp.MustCompile(`ghproxy: allow (\S+) (\S+) (\S+) rule=\S+([^\n]*)`)
	lookupLine = regexp.MustCompile(`ghproxy: lookup [^\n]*`)
	tunnelLine = regexp.MustCompile(`ghproxy: (tunnel|upstream-error) `)
)

// noToken ends the proxy log line of a request sent without the token.
const noToken = " token=none"

// Verify checks the fake server against the proxy log:
//   - every request the proxy allowed or sent as a node lookup reached the
//     fake server, and nothing else did. So nothing went to the real
//     GitHub.
//   - the proxy opened no tunnel to any other host
//   - every request carried the fake token, not a header from the client.
//     Only the requests logged with token=none carried no token.
//   - in read mode, no write reached the fake server. In write mode, the
//     writes it saw are the ones the proxy allowed, by the check above.
//
// It waits up to a few seconds for the server to record late requests.
func (s *Server) Verify(t testing.TB, proxyLog string) {
	t.Helper()
	for _, m := range tunnelLine.FindAllString(proxyLog, -1) {
		t.Errorf("proxy log has %q, nothing may leave the host but to the fake GitHub", m)
	}

	want := map[string]int{}
	for _, m := range allowLine.FindAllStringSubmatch(proxyLog, -1) {
		key := m[1] + " " + m[2] + " " + m[3]
		if strings.HasSuffix(m[4], noToken) {
			key += noToken
		}
		want[key]++
	}
	// nodes lines: one upstream call serves all the ids of a document,
	// so a number of calls from 1 to the number of lines is right.
	nodeLines := 0
	for _, m := range lookupLine.FindAllString(proxyLog, -1) {
		// A cached lookup and one that never got an answer did not reach
		// the fake.
		if strings.HasSuffix(m, " cached") || strings.Contains(m, "failed: upstream error") {
			continue
		}
		if strings.HasPrefix(m, "ghproxy: lookup nodes ") {
			nodeLines++
			continue
		}
		want["POST "+hostAPI+" /graphql"]++
	}
	lookupKey := "POST " + hostAPI + " /graphql"
	matches := func(got map[string]int) bool {
		k := got[lookupKey] - want[lookupKey]
		if nodeLines == 0 {
			return equalCounts(want, got)
		}
		g := map[string]int{}
		for key, v := range got {
			g[key] = v
		}
		g[lookupKey] = want[lookupKey]
		return k >= 1 && k <= nodeLines && equalCounts(want, g)
	}
	var got map[string]int
	var reqs []Request
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		reqs = s.Requests()
		got = map[string]int{}
		for _, r := range reqs {
			key := r.Method + " " + r.Host + " " + r.Path
			if r.Authorization == "" {
				key += noToken
			}
			got[key]++
		}
		if matches(got) || time.Now().After(deadline) {
			break
		}
	}
	if !matches(got) {
		t.Errorf("allowed by proxy %v, seen by fake GitHub %v", want, got)
	}
	for _, r := range reqs {
		// The counts above cover a missing token.
		if r.Authorization != "" && r.Authorization != wantAuth(r.Host) {
			t.Errorf("%s %s %s: Authorization is not the fake token", r.Method, r.Host, r.Path)
		}
		if r.Write && !s.write {
			t.Errorf("a write reached the fake GitHub in read mode: %s %s %s", r.Method, r.Host, r.Path)
		}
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
