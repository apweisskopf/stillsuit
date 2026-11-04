package gitlab

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"stillsuit/internal/config"
	"stillsuit/internal/session"
)

// newRootFake is a fake that serves the API under the context root git.
func newRootFake(t *testing.T) *fakeGitLab {
	t.Helper()
	f := newFakeGitLab(t)
	f.root = "git"
	f.addNamed(project{4, "team/app"})
	return f
}

// With a context root every REST call goes to <base>/api/v4. The dial,
// SNI and the proxy lookup use the host name only.
func TestContextRootCalls(t *testing.T) {
	f := newRootFake(t)
	cfg := f.testConfig(t, nil, rule("**", "read"))
	// A pending record of a dead session, so the cleanup looks it up by
	// name.
	writeRecord(cfg.Home, record{Session: "dead", Host: "gitlab.test/git", Name: "stillsuit-dead", ExpiresAt: "2026-03-12"})
	var mu sync.Mutex
	var proxied []string
	cfg.proxy = func(u *url.URL) (*url.URL, error) {
		mu.Lock()
		proxied = append(proxied, u.Host)
		mu.Unlock()
		return nil, nil
	}
	// Only the exact "<host>:443" key is redirected to the fake, so a
	// dial of any other address fails.
	if !reflect.DeepEqual(cfg.dialOverride, map[string]string{testHost + ":443": f.srv.Listener.Addr().String()}) {
		t.Fatalf("dial override %v", cfg.dialOverride)
	}
	startAndClose(t, cfg)

	want := []string{
		"GET /git/api/v4/personal_access_tokens",
		"GET /git/api/v4/projects",
		"POST /git/api/v4/user/personal_access_tokens",
		"DELETE /git/api/v4/personal_access_tokens/901",
	}
	var got []string
	for _, r := range f.requests() {
		got = append(got, r.Method+" "+r.Path)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("requests:\n got %q\nwant %q", got, want)
	}
	f.mu.Lock()
	snis := slices.Clone(f.snis)
	f.mu.Unlock()
	if len(snis) == 0 {
		t.Error("no TLS handshake")
	}
	for _, s := range snis {
		if s != testHost {
			t.Errorf("SNI %q, want %q", s, testHost)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(proxied) == 0 {
		t.Error("no proxy lookup")
	}
	for _, h := range proxied {
		// The resolve check in newClient names the port, a request URL
		// does not.
		if h != testHost && h != testHost+":443" {
			t.Errorf("proxy lookup for %q", h)
		}
	}
}

// The upstream proxy gets a CONNECT to the host name on 443, without the
// context root.
func TestContextRootUpstreamProxy(t *testing.T) {
	f := newRootFake(t)
	addr, connected := connectProxy(t, f)
	cfg := f.testConfig(t, nil)
	c, err := newClient(clientOptions{
		host: testHost, root: "git", token: fakeHostToken, extraCAFile: cfg.ExtraCAFile, roots: cfg.roots,
		proxy: func(u *url.URL) (*url.URL, error) {
			return &url.URL{Scheme: "http", Host: addr}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := listProjects(context.Background(), c); err != nil || len(got) != 1 {
		t.Fatalf("got %d %v", len(got), err)
	}
	if h := connected(); h != testHost+":443" {
		t.Errorf("CONNECT %q", h)
	}
	if n := len(f.requestsTo(http.MethodGet, "/git/api/v4/projects")); n != 1 {
		t.Errorf("%d project list requests under the root", n)
	}
}

// Errors show the path with the context root.
func TestContextRootErrorPath(t *testing.T) {
	f := newRootFake(t)
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "bad"})
		return true
	})
	cfg := f.testConfig(t, nil, rule("**", "read"))
	tok, err := Start(context.Background(), cfg)
	if tok != nil {
		defer tok.Close(context.Background())
	}
	if err == nil || !strings.Contains(err.Error(), "gitlab: POST /git/api/v4/user/personal_access_tokens: 422") {
		t.Errorf("got %v", err)
	}
}

// A 404 or a redirect on the first project page adds the context root
// hint, with or without a root. A later page does not.
func TestContextRootHint(t *testing.T) {
	const hint = "Check the context root in gitlab.host"
	for _, tc := range []struct {
		name, root string
		status     int
		page       string
		hint       bool
	}{
		{"404 first page", "git", 404, "", true},
		{"302 first page", "git", 302, "", true},
		{"301 first page", "git", 301, "", true},
		{"404 first page without root", "", 404, "", true},
		{"500 first page", "git", 500, "", false},
		{"404 later page", "git", 404, "100", false},
		{"302 later page", "git", 302, "100", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeGitLab(t)
			f.root = tc.root
			f.addProjects(idRange(1, 150)...)
			f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Query().Get("id_after") != tc.page {
					return false
				}
				if tc.status/100 == 3 {
					http.Redirect(w, r, "/elsewhere", tc.status)
					return true
				}
				writeJSON(w, tc.status, map[string]string{"message": http.StatusText(tc.status)})
				return true
			})
			cfg := f.testConfig(t, nil, rule("**", "read"))
			tok, err := Start(context.Background(), cfg)
			if tok != nil || err == nil {
				t.Fatalf("got %v %v", tok, err)
			}
			base := "https://gitlab.test"
			if tc.root != "" {
				base += "/" + tc.root
			}
			got := strings.Contains(err.Error(), hint) && strings.Contains(err.Error(), "GitLab may not be at "+base)
			if got != tc.hint {
				t.Errorf("hint %v, want %v: %v", got, tc.hint, err)
			}
			if tc.status/100 == 3 {
				if n := len(f.requestsTo(http.MethodGet, "/elsewhere")); n != 0 {
					t.Errorf("redirect was followed, %d requests to /elsewhere", n)
				}
			}
		})
	}
}

// glab is asked for the host name only. The login hint names host/root,
// the status hint the host name only.
func TestContextRootGlab(t *testing.T) {
	g := config.GitLab{Host: "gitlab.test", Root: "git"}
	dir := fakeGlab(t, `echo ""`)
	_, err := HostToken(context.Background(), g, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "glab has no token for gitlab.test, run glab auth login --hostname gitlab.test/git") {
		t.Errorf("got %v", err)
	}
	if got := strings.TrimSpace(readFile(t, filepath.Join(dir, "args"))); got != "config get token --host gitlab.test" {
		t.Errorf("args %q", got)
	}

	f := newRootFake(t)
	f.mu.Lock()
	f.hostToken = "glpat-fake-other"
	f.mu.Unlock()
	cfg := f.testConfig(t, nil, rule("**", "read"))
	_, err = Start(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "Run glab auth status --hostname gitlab.test, which") {
		t.Errorf("got %v", err)
	}
}

// The 401 retry at exit asks glab for the host name only.
func TestContextRootClose401Reread(t *testing.T) {
	dir := fakeGlab(t, `echo glpat-fake-reread`)
	f := newRootFake(t)
	cfg := f.testConfig(t, nil, rule("**", "read"))
	tok, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.hostToken = "glpat-fake-reread"
	f.mu.Unlock()
	if err := tok.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(readFile(t, filepath.Join(dir, "args"))); got != "config get token --host gitlab.test" {
		t.Errorf("args %q", got)
	}
	if n := len(f.requestsTo(http.MethodDelete, "/git/api/v4/personal_access_tokens/901")); n != 2 {
		t.Errorf("%d deletes under the root", n)
	}
}

// The record host is the host as loaded, root included.
func TestContextRootRecordHost(t *testing.T) {
	for root, want := range map[string]string{"git": "gitlab.test/git", "": "gitlab.test"} {
		f := newFakeGitLab(t)
		f.root = root
		f.addNamed(project{4, "team/app"})
		cfg := f.testConfig(t, nil, rule("**", "read"))
		var pending record
		f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPost {
				pending, _ = readRecord(recordPath(cfg.Home, "s1"), "s1")
			}
			return false
		})
		tok, err := Start(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if pending.Host != want {
			t.Errorf("root %q: pending record host %q, want %q", root, pending.Host, want)
		}
		if r := readRecordFile(t, cfg.Home, "s1"); r.Host != want {
			t.Errorf("root %q: record host %q, want %q", root, r.Host, want)
		}
		tok.Close(context.Background())
	}
}

// The cleanup revokes only a record whose host equals the host as loaded.
// A record with another root, without a root or with the root in other
// case is skipped. An old record without a root matches a config without
// one.
func TestContextRootCleanup(t *testing.T) {
	records := map[string]string{
		"same":   "gitlab.test/git",
		"other":  "gitlab.test/other",
		"deeper": "gitlab.test/git/sub",
		"none":   "gitlab.test",
		"case":   "gitlab.test/GIT",
	}
	for root, revoked := range map[string]string{"git": "same", "": "none"} {
		t.Run("root="+root, func(t *testing.T) {
			f := newFakeGitLab(t)
			f.root = root
			f.addNamed(project{4, "team/app"})
			cfg := f.testConfig(t, nil, rule("**", "read"))
			var id int64 = 10
			ids := map[string]int64{}
			for name, host := range records {
				id++
				ids[name] = id
				otherRecord(t, f, cfg.Home, name, id, "2026-03-12")
				r := readRecordFile(t, cfg.Home, name)
				r.Host = host
				if err := writeRecord(cfg.Home, r); err != nil {
					t.Fatal(err)
				}
			}
			startAndClose(t, cfg)
			for name := range records {
				if name == revoked {
					if activeToken(f, ids[name]) || recordExists(cfg.Home, name) {
						t.Errorf("%s: not revoked", name)
					}
					continue
				}
				if !activeToken(f, ids[name]) || !recordExists(cfg.Home, name) {
					t.Errorf("%s: revoked, the record host does not match", name)
				}
			}
			// One revoke of the matching record plus the session token.
			var dels int
			for _, r := range f.requests() {
				if r.Method == http.MethodDelete {
					dels++
				}
			}
			if dels != 2 {
				t.Errorf("%d revokes, want 2", dels)
			}
		})
	}
}

// With a context root the git config keys hold <base> and
// STILLSUIT_GITLAB_ROOT is set.
func TestWriteTokenContextRoot(t *testing.T) {
	s := newSession(t)
	c, err := WriteToken(s, config.GitLab{Host: "gitlab.example.com", Root: "git/sub"}, fakeToken)
	if err != nil {
		t.Fatal(err)
	}
	wantEnv := map[string]string{"STILLSUIT_GITLAB_HOST": "gitlab.example.com", "STILLSUIT_GITLAB_ROOT": "git/sub"}
	if !reflect.DeepEqual(c.Env, wantEnv) {
		t.Errorf("env %v, want %v", c.Env, wantEnv)
	}
	if session.EnvGitLabRoot != "STILLSUIT_GITLAB_ROOT" {
		t.Errorf("EnvGitLabRoot = %q", session.EnvGitLabRoot)
	}
	want := []session.GitConfigEntry{
		{Key: "credential.https://gitlab.example.com/git/sub.helper", Value: ""},
		{Key: "credential.https://gitlab.example.com/git/sub.helper", Value: credentialHelper},
		{Key: "http.https://gitlab.example.com/git/sub/.followRedirects", Value: "false"},
		{Key: "url.https://gitlab.example.com/git/sub/.insteadOf", Value: "git@gitlab.example.com:"},
		{Key: "url.https://gitlab.example.com/git/sub/.insteadOf", Value: "ssh://git@gitlab.example.com/"},
	}
	if !reflect.DeepEqual(c.GitConfig, want) {
		t.Errorf("git config:\n got %+v\nwant %+v", c.GitConfig, want)
	}
}
