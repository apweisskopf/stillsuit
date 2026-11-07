package gitlab

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/config"
	"stillsuit/internal/logscrub"
)

const (
	testHost      = "gitlab.test"
	fakeHostToken = "glpat-fake-host-token"
)

// fakeRequest is one request the fake saw.
type fakeRequest struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
	Body   []byte
}

// fakePAT is a personal access token the fake knows.
type fakePAT struct {
	ID     int64
	Name   string
	Active bool
}

// fakeGitLab is a GitLab REST API on a TLS server with a test CA. It
// serves the project list, the mint, the token lookup by name and the
// revoke, and records every request. It answers 401 to any other token
// than hostToken. With a root it serves the API under /<root> only and
// answers 404 to every other path.
type fakeGitLab struct {
	t      *testing.T
	srv    *httptest.Server
	caFile string

	mu        sync.Mutex
	hostToken string
	// root is the context root without a leading or trailing "/". It is
	// empty without one. testConfig puts it into the config.
	root string
	reqs []fakeRequest
	// snis are the server names of the TLS handshakes.
	snis []string
	// projects is the project list, sorted by id.
	projects []project
	// endless serves full pages forever.
	endless bool
	tokens  []fakePAT
	nextID  int64
	// override answers a request instead of the fake, if it returns true.
	override func(w http.ResponseWriter, r *http.Request) bool
}

func newFakeGitLab(t *testing.T) *fakeGitLab {
	t.Helper()
	authority, err := ca.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := authority.IssueLeaf(testHost)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeGitLab{t: t, hostToken: fakeHostToken, nextID: 900}
	f.caFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(f.caFile, authority.CertPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{*leaf},
		MinVersion:   tls.VersionTLS12,
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			f.mu.Lock()
			f.snis = append(f.snis, h.ServerName)
			f.mu.Unlock()
			return nil, nil
		},
	}
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

// addProjects adds projects with these ids, named group/p<id>.
func (f *fakeGitLab) addProjects(ids ...int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range ids {
		f.projects = append(f.projects, project{ID: id, Path: fmt.Sprintf("group/p%d", id)})
	}
}

func (f *fakeGitLab) setOverride(o func(w http.ResponseWriter, r *http.Request) bool) {
	f.mu.Lock()
	f.override = o
	f.mu.Unlock()
}

func (f *fakeGitLab) requests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRequest(nil), f.reqs...)
}

// requestsTo returns the requests with this method and path.
func (f *fakeGitLab) requestsTo(method, path string) []fakeRequest {
	var out []fakeRequest
	for _, r := range f.requests() {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeGitLab) token(id int64) (fakePAT, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, tk := range f.tokens {
		if tk.ID == id {
			return tk, true
		}
	}
	return fakePAT{}, false
}

func (f *fakeGitLab) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.reqs = append(f.reqs, fakeRequest{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Header: r.Header.Clone(), Body: body,
	})
	override := f.override
	want := "Bearer " + f.hostToken
	root := f.root
	f.mu.Unlock()
	r.Body = io.NopCloser(bytes.NewReader(body))
	if override != nil && override(w, r) {
		return
	}
	if r.Header.Get("Authorization") != want {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "401 Unauthorized"})
		return
	}
	path := r.URL.Path
	if root != "" {
		var ok bool
		if path, ok = strings.CutPrefix(path, "/"+root+"/"); !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "404 Not Found"})
			return
		}
		path = "/" + path
	}
	switch {
	case r.Method == http.MethodGet && path == "/api/v4/projects":
		f.serveProjects(w, r)
	case r.Method == http.MethodPost && path == "/api/v4/user/personal_access_tokens":
		f.serveMint(w, body)
	case r.Method == http.MethodGet && path == "/api/v4/personal_access_tokens":
		f.serveLookup(w, r)
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/api/v4/personal_access_tokens/"):
		f.serveRevoke(w, strings.TrimPrefix(path, "/api/v4/personal_access_tokens/"))
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "404 Not Found"})
	}
}

func (f *fakeGitLab) serveProjects(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after, _ := strconv.ParseInt(q.Get("id_after"), 10, 64)
	per, _ := strconv.Atoi(q.Get("per_page"))
	f.mu.Lock()
	var page []project
	if f.endless {
		for i := range int64(per) {
			id := after + 1 + i
			page = append(page, project{ID: id, Path: fmt.Sprintf("group/p%d", id)})
		}
	} else {
		for _, p := range f.projects {
			if p.ID > after && len(page) < per {
				page = append(page, p)
			}
		}
	}
	f.mu.Unlock()
	if page == nil {
		page = []project{}
	}
	writeJSON(w, http.StatusOK, page)
}

func (f *fakeGitLab) serveMint(w http.ResponseWriter, body []byte) {
	var req mintRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
		return
	}
	f.mu.Lock()
	f.nextID++
	id := f.nextID
	f.tokens = append(f.tokens, fakePAT{ID: id, Name: req.Name, Active: true})
	f.mu.Unlock()
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": id, "name": req.Name, "token": sessionTokenFor(id), "expires_at": req.ExpiresAt,
	})
}

// sessionTokenFor is the fake session token of a token id.
func sessionTokenFor(id int64) string {
	return fmt.Sprintf("glpat-fake-session-%d", id)
}

func (f *fakeGitLab) serveLookup(w http.ResponseWriter, r *http.Request) {
	search := r.URL.Query().Get("search")
	f.mu.Lock()
	out := []map[string]any{}
	for _, tk := range f.tokens {
		if tk.Active && strings.Contains(tk.Name, search) {
			out = append(out, map[string]any{"id": tk.ID, "name": tk.Name, "active": true})
		}
	}
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (f *fakeGitLab) serveRevoke(w http.ResponseWriter, idText string) {
	id, _ := strconv.ParseInt(idText, 10, 64)
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.tokens {
		if f.tokens[i].ID == id {
			f.tokens[i].Active = false
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"message": "404 Not Found"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// testConfig returns a Config that reaches the fake as testHost. Only the
// test CA is trusted and no env proxy is used.
func (f *fakeGitLab) testConfig(t *testing.T, log io.Writer, rs ...config.GitLabRule) Config {
	t.Helper()
	if rs == nil {
		rs = []config.GitLabRule{}
	}
	if log == nil {
		log = io.Discard
	}
	return Config{
		GitLab:       &config.GitLab{Host: testHost, Root: f.root, Rules: rs},
		HostToken:    fakeHostToken,
		SessionID:    "s1",
		Home:         t.TempDir(),
		ExtraCAFile:  f.caFile,
		Log:          logscrub.NewWriter(log),
		dialOverride: map[string]string{testHost + ":443": f.srv.Listener.Addr().String()},
		proxy:        func(*url.URL) (*url.URL, error) { return nil, nil },
		roots:        x509.NewCertPool(),
		now:          func() time.Time { return testNow },
	}
}

// testNow is the fixed clock of the tests. It is 2026-03-10 in UTC and
// 2026-03-11 in its own zone, so a date not taken in UTC shows.
var testNow = time.Date(2026, 3, 11, 0, 30, 0, 0, time.FixedZone("UTC+1", 3600))
