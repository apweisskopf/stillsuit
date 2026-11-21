package gitlab

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/gitlab/rules"
	"stillsuit/internal/logscrub"
)

// syncBuffer is a bytes.Buffer safe for concurrent use.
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

func rule(match, perm string) config.GitLabRule {
	return config.GitLabRule{Match: match, Permissions: perm}
}

// addNamed adds projects with paths. The list stays sorted by id, as
// GitLab sends it.
func (f *fakeGitLab) addNamed(ps ...project) {
	f.mu.Lock()
	f.projects = append(f.projects, ps...)
	slices.SortFunc(f.projects, func(a, b project) int { return cmp.Compare(a.ID, b.ID) })
	f.mu.Unlock()
}

func readRecordFile(t *testing.T, home, id string) record {
	t.Helper()
	r, err := readRecord(recordPath(home, id), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func recordExists(home, id string) bool {
	_, err := os.Stat(recordPath(home, id))
	return err == nil
}

func TestStartMintBody(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(
		project{3, "team/secret"},
		project{5, "team/app"},
		project{8, "Team/Sub/Lib"},
		project{9, "other/tool"},
		project{12, "solo/x"},
	)
	var log syncBuffer
	cfg := f.testConfig(t, &log,
		rule("team/secret", "read"),
		rule("team/**", "write"),
		rule("other/*", "read"),
	)
	var stderr bytes.Buffer
	cfg.Stderr = &stderr
	tok, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if tok.Value() != sessionTokenFor(901) || tok.Name() != "stillsuit-s1" {
		t.Errorf("token %q name %q", tok.Value(), tok.Name())
	}
	mints := f.requestsTo(http.MethodPost, "/api/v4/user/personal_access_tokens")
	if len(mints) != 1 {
		t.Fatalf("%d mints", len(mints))
	}
	if ct := mints[0].Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	var got any
	if err := json.Unmarshal(mints[0].Body, &got); err != nil {
		t.Fatal(err)
	}
	var want any
	json.Unmarshal([]byte(`{
		"name": "stillsuit-s1",
		"description": "stillsuit session token. Revoked when the session ends.",
		"expires_at": "2026-03-12",
		"granular_scopes": [
			{
				"access": "selected_memberships",
				"project_ids": [3, 9],
				"permissions": [
					"download_code", "read_project", "read_repository", "read_merge_request",
					"read_pipeline", "read_job", "read_branch", "read_commit",
					"read_repository_tag", "read_label", "read_member"
				]
			},
			{
				"access": "selected_memberships",
				"project_ids": [5, 8],
				"permissions": [
					"download_code", "read_project", "read_repository", "read_merge_request",
					"read_pipeline", "read_job", "read_branch", "read_commit",
					"read_repository_tag", "read_label", "read_member",
					"push_code", "create_merge_request", "update_merge_request"
				]
			},
			{"access": "user", "permissions": ["read_user"]}
		]
	}`), &want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mint body\n got %s", mints[0].Body)
	}
	checkScopes(t, mints[0].Body)
	r := readRecordFile(t, cfg.Home, "s1")
	if r != (record{Session: "s1", Host: testHost, Name: "stillsuit-s1", ExpiresAt: "2026-03-12", ID: 901}) {
		t.Errorf("record %+v", r)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr %q", stderr.String())
	}
	for _, line := range []string{
		"gitlab: read team/secret\n",
		"gitlab: read other/tool\n",
		"gitlab: write team/app\n",
		"gitlab: write Team/Sub/Lib\n",
		"gitlab: token minted id=901 name=stillsuit-s1 expires=2026-03-12 read=2 write=2\n",
	} {
		if !strings.Contains(log.String(), line) {
			t.Errorf("log has no %q:\n%s", line, log.String())
		}
	}
	checkAuth(t, f)
	if err := tok.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if tk, _ := f.token(901); tk.Active {
		t.Error("token not revoked")
	}
	if recordExists(cfg.Home, "s1") {
		t.Error("record not deleted")
	}
	if !strings.Contains(log.String(), "gitlab: revoke name=stillsuit-s1 id=901 revoked\n") {
		t.Errorf("log:\n%s", log.String())
	}
	if strings.Contains(log.String(), sessionTokenFor(901)) || strings.Contains(log.String(), fakeHostToken) {
		t.Error("log holds a token")
	}
	// Close again does nothing.
	n := len(f.requests())
	if err := tok.Close(context.Background()); err != nil || len(f.requests()) != n {
		t.Errorf("second Close: %v", err)
	}
}

// A set with no project is left out of the body.
func TestStartEmptySetLeftOut(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"}, project{2, "team/lib"})
	cfg := f.testConfig(t, nil, rule("team/*", "write"), rule("nothing/*", "read"))
	cfg.Log = logscrub.NewWriter(&bytes.Buffer{})
	var stderr bytes.Buffer
	cfg.Stderr = &stderr
	tok, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer tok.Close(context.Background())
	b := f.requestsTo(http.MethodPost, "/api/v4/user/personal_access_tokens")[0].Body
	var got, want any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	json.Unmarshal([]byte(`[
		{
			"access": "selected_memberships",
			"project_ids": [2, 4],
			"permissions": [
				"download_code", "read_project", "read_repository", "read_merge_request",
				"read_pipeline", "read_job", "read_branch", "read_commit",
				"read_repository_tag", "read_label", "read_member",
				"push_code", "create_merge_request", "update_merge_request"
			]
		},
		{"access": "user", "permissions": ["read_user"]}
	]`), &want)
	if !reflect.DeepEqual(got.(map[string]any)["granular_scopes"], want) {
		t.Errorf("mint body\n got %s", b)
	}
	checkScopes(t, b)
	if got := stderr.String(); got != "stillsuit: warning: gitlab: rule 2 (nothing/*) matches no project\n" {
		t.Errorf("stderr %q", got)
	}
}

// checkScopes checks the rules of the granular_scopes on a raw mint body:
// one user entry, last, with read_user only, no project_ids key and no
// project names. read_user in no project entry. No project id in two
// entries.
func checkScopes(t *testing.T, body []byte) {
	t.Helper()
	var b struct {
		GranularScopes []map[string]json.RawMessage `json:"granular_scopes"`
	}
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	n := len(b.GranularScopes)
	if n < 2 {
		t.Fatalf("%d scopes, want a project entry and the user entry", n)
	}
	user := b.GranularScopes[n-1]
	if string(user["access"]) != `"user"` || string(user["permissions"]) != `["read_user"]` || len(user) != 2 {
		t.Errorf("user entry %s", body)
	}
	seen := map[int64]bool{}
	for _, sc := range b.GranularScopes[:n-1] {
		if string(sc["access"]) != `"selected_memberships"` || len(sc) != 3 {
			t.Errorf("project entry %v", sc)
		}
		var perms []string
		json.Unmarshal(sc["permissions"], &perms)
		if slices.Contains(perms, "read_user") {
			t.Errorf("read_user in a project entry: %s", body)
		}
		var ids []int64
		json.Unmarshal(sc["project_ids"], &ids)
		if len(ids) == 0 {
			t.Errorf("project entry without projects: %s", body)
		}
		for _, id := range ids {
			if seen[id] {
				t.Errorf("project %d in two entries: %s", id, body)
			}
			seen[id] = true
		}
	}
}

// The user entry alone is never minted.
func TestMintNoProjects(t *testing.T) {
	for name, sets := range map[string]map[string][]project{
		"nil":   nil,
		"empty": {rules.Read: {}, rules.Write: nil},
	} {
		// A nil client fails the test with a panic if mint calls GitLab.
		id, tok, err := mint(context.Background(), nil, record{Name: "stillsuit-s1"}, sets)
		if err == nil || id != 0 || tok != "" {
			t.Errorf("%s: got %d %q %v", name, id, tok, err)
		}
	}
}

func TestStartNoProjectMatches(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	var log syncBuffer
	cfg := f.testConfig(t, &log, rule("a/b", "read"), rule("c/**", "write"))
	var stderr bytes.Buffer
	cfg.Stderr = &stderr
	tok, err := Start(context.Background(), cfg)
	if tok != nil || err != nil {
		t.Fatalf("got %v %v", tok, err)
	}
	if n := len(f.requestsTo(http.MethodPost, "/api/v4/user/personal_access_tokens")); n != 0 {
		t.Errorf("%d mints", n)
	}
	if _, err := os.Stat(RecordsDir(cfg.Home)); err == nil {
		if ids, _ := recordStems(cfg.Home); len(ids) != 0 {
			t.Errorf("records %v", ids)
		}
	}
	want := "stillsuit: warning: gitlab: rule 1 (a/b) matches no project\n" +
		"stillsuit: warning: gitlab: rule 2 (c/**) matches no project\n" +
		"stillsuit: warning: gitlab: no project matches any rule, no token minted\n"
	if stderr.String() != want {
		t.Errorf("stderr %q", stderr.String())
	}
	if !strings.Contains(log.String(), "gitlab: rule 1 (a/b) matches no project\n") {
		t.Errorf("log:\n%s", log.String())
	}
}

func TestStartEmptyRules(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	var stderr bytes.Buffer
	cfg := f.testConfig(t, nil)
	cfg.Stderr = &stderr
	tok, err := Start(context.Background(), cfg)
	if tok != nil || err != nil {
		t.Fatalf("got %v %v", tok, err)
	}
	if n := len(f.requestsTo(http.MethodPost, "/api/v4/user/personal_access_tokens")); n != 0 {
		t.Errorf("%d mints", n)
	}
	if stderr.String() != "" {
		t.Errorf("stderr %q", stderr.String())
	}
}

func TestStartRejectedHostToken(t *testing.T) {
	for status, hint := range map[int]string{
		401: "Run glab auth status --hostname gitlab.test, which refreshes it, and try again",
		403: "needs the api scope",
	} {
		f := newFakeGitLab(t)
		f.addNamed(project{4, "team/app"})
		f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
			writeJSON(w, status, map[string]string{"message": http.StatusText(status)})
			return true
		})
		cfg := f.testConfig(t, nil, rule("**", "read"))
		tok, err := Start(context.Background(), cfg)
		if tok != nil || err == nil || !strings.Contains(err.Error(), hint) ||
			!strings.Contains(err.Error(), "GET /api/v4/projects") || strings.Contains(err.Error(), fakeHostToken) {
			t.Errorf("%d: got %v %v", status, tok, err)
		}
		if ids, _ := recordStems(cfg.Home); len(ids) != 0 {
			t.Errorf("%d: records %v", status, ids)
		}
	}
}

// The pending record is written before the mint, and gets the id after.
func TestStartPendingRecord(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	cfg := f.testConfig(t, nil, rule("**", "read"))
	var pending record
	var pendingErr error
	var dirMode, fileMode os.FileMode
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost {
			pending, pendingErr = readRecord(recordPath(cfg.Home, "s1"), "s1")
			if st, err := os.Stat(RecordsDir(cfg.Home)); err == nil {
				dirMode = st.Mode().Perm()
			}
			if st, err := os.Stat(recordPath(cfg.Home, "s1")); err == nil {
				fileMode = st.Mode().Perm()
			}
		}
		return false
	})
	tok, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer tok.Close(context.Background())
	if pendingErr != nil || pending != (record{Session: "s1", Host: testHost, Name: "stillsuit-s1", ExpiresAt: "2026-03-12"}) {
		t.Errorf("pending %+v %v", pending, pendingErr)
	}
	if dirMode != 0o700 || fileMode != 0o600 {
		t.Errorf("modes %o %o", dirMode, fileMode)
	}
	if r := readRecordFile(t, cfg.Home, "s1"); r.ID != 901 {
		t.Errorf("record %+v", r)
	}
	b := readFile(t, recordPath(cfg.Home, "s1"))
	if strings.Contains(b, sessionTokenFor(901)) || strings.Contains(b, fakeHostToken) {
		t.Error("record holds a token")
	}
	entries, _ := os.ReadDir(RecordsDir(cfg.Home))
	if len(entries) != 1 {
		t.Errorf("temp files left: %v", entries)
	}
}

func TestStartPendingRecordWriteFails(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	cfg := f.testConfig(t, nil, rule("**", "read"))
	os.MkdirAll(filepath.Dir(RecordsDir(cfg.Home)), 0o700)
	os.WriteFile(RecordsDir(cfg.Home), nil, 0o600)
	tok, err := Start(context.Background(), cfg)
	if tok != nil || err == nil {
		t.Fatalf("got %v %v", tok, err)
	}
	if n := len(f.requestsTo(http.MethodPost, "/api/v4/user/personal_access_tokens")); n != 0 {
		t.Errorf("%d mints", n)
	}
}

// After the mint, a failed record write fails the start. Close revokes
// by the id it knows.
func TestStartRecordWriteAfterMintFails(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	cfg := f.testConfig(t, nil, rule("**", "read"))
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost {
			// A file in place of the dir. A mode change would not stop root.
			dir := RecordsDir(cfg.Home)
			os.Rename(dir, dir+".moved")
			os.WriteFile(dir, nil, 0o600)
		}
		return false
	})
	tok, err := Start(context.Background(), cfg)
	dir := RecordsDir(cfg.Home)
	os.Remove(dir)
	os.Rename(dir+".moved", dir)
	if tok == nil || err == nil {
		t.Fatalf("got %v %v", tok, err)
	}
	if err := tok.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if tk, _ := f.token(901); tk.Active {
		t.Error("token not revoked")
	}
	if n := len(f.requestsTo(http.MethodGet, "/api/v4/personal_access_tokens")); n != 0 {
		t.Error("a known id must not need a lookup")
	}
	if recordExists(cfg.Home, "s1") {
		t.Error("record not deleted")
	}
}

func TestStartMintFails(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	var log syncBuffer
	cfg := f.testConfig(t, &log, rule("**", "read"))
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "500 Internal Server Error"})
			return true
		}
		return false
	})
	tok, err := Start(context.Background(), cfg)
	if tok == nil || err == nil || !strings.Contains(err.Error(), "POST /api/v4/user/personal_access_tokens: 500 Internal Server Error: 500 Internal Server Error") {
		t.Fatalf("got %v %v", tok, err)
	}
	if tok.Value() != "" {
		t.Error("no token after a failed mint")
	}
	// The pending record finds no token and stays.
	if err := tok.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	lookups := f.requestsTo(http.MethodGet, "/api/v4/personal_access_tokens")
	if len(lookups) != 1 {
		t.Fatalf("%d lookups", len(lookups))
	}
	if q := lookups[0].Query.Encode(); q != "per_page=100&search=stillsuit-s1&state=active" {
		t.Errorf("lookup query %q", q)
	}
	if !recordExists(cfg.Home, "s1") {
		t.Error("pending record with no match must stay")
	}
	if !strings.Contains(log.String(), "gitlab: revoke name=stillsuit-s1 id=none no active token found, the record stays until 2026-03-12") {
		t.Errorf("log:\n%s", log.String())
	}
}

// Ctrl-C during the mint aborts the start. GitLab created the token
// anyway, and Close finds it by its name.
func TestStartInterruptedMint(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	cfg := f.testConfig(t, nil, rule("**", "write"))
	ctx, cancel := context.WithCancel(context.Background())
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		f.mu.Lock()
		f.nextID++
		f.tokens = append(f.tokens, fakePAT{ID: f.nextID, Name: "stillsuit-s1", Active: true})
		f.mu.Unlock()
		cancel()
		<-r.Context().Done()
		return true
	})
	tok, err := Start(ctx, cfg)
	if tok == nil || err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v %v", tok, err)
	}
	if !recordExists(cfg.Home, "s1") {
		t.Fatal("no pending record")
	}
	// The stop step gets a fresh context.
	if err := tok.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(f.requestsTo(http.MethodGet, "/api/v4/personal_access_tokens")); n != 1 {
		t.Errorf("%d lookups", n)
	}
	if tk, _ := f.token(901); tk.Active {
		t.Error("token not revoked")
	}
	if recordExists(cfg.Home, "s1") {
		t.Error("record not deleted")
	}
}

// A pending record is revoked by its exact name only.
func TestRevokePendingExactName(t *testing.T) {
	f := newFakeGitLab(t)
	f.tokens = []fakePAT{
		{ID: 10, Name: "stillsuit-abc", Active: true},
		{ID: 11, Name: "stillsuit-abcd", Active: true},
		{ID: 12, Name: "x-stillsuit-abc", Active: true},
		{ID: 13, Name: "Stillsuit-abc", Active: true},
		{ID: 14, Name: "stillsuit-abc", Active: true},
	}
	ids, err := revokeRecord(context.Background(), newTestClient(t, f), record{Session: "abc", Name: "stillsuit-abc"})
	if err != nil || !reflect.DeepEqual(ids, []int64{10, 14}) {
		t.Fatalf("got %v %v", ids, err)
	}
	for id, active := range map[int64]bool{10: false, 11: true, 12: true, 13: true, 14: false} {
		if tk, _ := f.token(id); tk.Active != active {
			t.Errorf("token %d active %v", id, tk.Active)
		}
	}
}

func TestRevokeAnswers(t *testing.T) {
	for status, ok := range map[int]bool{204: true, 404: true, 200: false, 401: false, 500: false} {
		f := newFakeGitLab(t)
		f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
			w.WriteHeader(status)
			return true
		})
		_, err := revokeRecord(context.Background(), newTestClient(t, f), record{Name: "stillsuit-x", ID: 5})
		if (err == nil) != ok {
			t.Errorf("%d: got %v", status, err)
		}
		if r := f.requests(); len(r) != 1 || r[0].Method != http.MethodDelete || r[0].Path != "/api/v4/personal_access_tokens/5" {
			t.Errorf("%d: requests %+v", status, r)
		}
	}
}

// A record already deleted by a parallel start counts as done.
func TestCloseRecordAlreadyGone(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	cfg := f.testConfig(t, nil, rule("**", "read"))
	tok, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(recordPath(cfg.Home, "s1"))
	if err := tok.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// startRevokeStatus starts a session, then makes every revoke answer with
// the statuses in turn.
func startRevokeStatus(t *testing.T, statuses ...int) (*fakeGitLab, Config, *Token, *syncBuffer) {
	t.Helper()
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	var log syncBuffer
	cfg := f.testConfig(t, &log, rule("**", "read"))
	tok, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodDelete {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		if len(statuses) == 0 {
			return false
		}
		s := statuses[0]
		statuses = statuses[1:]
		writeJSON(w, s, map[string]string{"message": http.StatusText(s)})
		return true
	})
	return f, cfg, tok, &log
}

// A 401 at exit reads the host token again and retries once with it.
func TestClose401Reread(t *testing.T) {
	dir := fakeGlab(t, `echo glpat-fake-reread`)
	f, cfg, tok, log := startRevokeStatus(t)
	f.mu.Lock()
	f.hostToken = "glpat-fake-reread"
	f.mu.Unlock()
	if err := tok.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := glabRuns(t, dir); n != 1 {
		t.Errorf("glab ran %d times", n)
	}
	if got := strings.TrimSpace(readFile(t, filepath.Join(dir, "pwd"))); got != cfg.Home {
		if real, _ := filepath.EvalSymlinks(cfg.Home); got != real {
			t.Errorf("glab ran in %q", got)
		}
	}
	dels := f.requestsTo(http.MethodDelete, "/api/v4/personal_access_tokens/901")
	if len(dels) != 2 || dels[0].Header.Get("Authorization") != "Bearer "+fakeHostToken ||
		dels[1].Header.Get("Authorization") != "Bearer glpat-fake-reread" {
		t.Errorf("deletes %d", len(dels))
	}
	if recordExists(cfg.Home, "s1") {
		t.Error("record not deleted")
	}
	checkAuth(t, f, fakeHostToken, "glpat-fake-reread")
	// The token read again is scrubbed from the log.
	cfg.Log.Write([]byte("line glpat-fake-reread " + sessionTokenFor(901) + " " + fakeHostToken + "\n"))
	if s := log.String(); strings.Contains(s, "glpat-fake-reread") || strings.Contains(s, sessionTokenFor(901)) ||
		strings.Contains(s, fakeHostToken) || !strings.Contains(s, "line [redacted] [redacted] [redacted]") {
		t.Errorf("log:\n%s", s)
	}
}

func TestClose401Twice(t *testing.T) {
	dir := fakeGlab(t, `echo glpat-fake-reread`)
	f, cfg, tok, log := startRevokeStatus(t, 401, 401)
	err := tok.Close(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "gitlab: revoke name=stillsuit-s1 id=901 failed") ||
		!strings.Contains(err.Error(), "401") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "\n") {
		t.Error("want one line")
	}
	if n := glabRuns(t, dir); n != 1 {
		t.Errorf("glab ran %d times", n)
	}
	if n := len(f.requestsTo(http.MethodDelete, "/api/v4/personal_access_tokens/901")); n != 2 {
		t.Errorf("%d deletes", n)
	}
	if !recordExists(cfg.Home, "s1") {
		t.Error("record must stay")
	}
	if !strings.Contains(log.String(), err.Error()+"\n") {
		t.Errorf("log:\n%s", log.String())
	}
	if strings.Contains(log.String(), "glpat-fake-reread") {
		t.Error("log holds the token read again")
	}
}

func TestClose401GlabFails(t *testing.T) {
	dir := fakeGlab(t, `echo "keyring locked" >&2; exit 1`)
	f, cfg, tok, _ := startRevokeStatus(t, 401)
	err := tok.Close(context.Background())
	if err == nil || !strings.Contains(err.Error(), "keyring locked") {
		t.Fatalf("got %v", err)
	}
	if n := glabRuns(t, dir); n != 1 {
		t.Errorf("glab ran %d times", n)
	}
	if n := len(f.requestsTo(http.MethodDelete, "/api/v4/personal_access_tokens/901")); n != 1 {
		t.Errorf("%d deletes", n)
	}
	if !recordExists(cfg.Home, "s1") {
		t.Error("record must stay")
	}
}

func TestCloseOtherFailureRunsNoGlab(t *testing.T) {
	for _, status := range []int{403, 500} {
		dir := fakeGlab(t, `echo glpat-fake-reread`)
		f, cfg, tok, _ := startRevokeStatus(t, status)
		if err := tok.Close(context.Background()); err == nil {
			t.Errorf("%d: want an error", status)
		}
		if n := glabRuns(t, dir); n != 0 {
			t.Errorf("%d: glab ran %d times", status, n)
		}
		if n := len(f.requestsTo(http.MethodDelete, "/api/v4/personal_access_tokens/901")); n != 1 {
			t.Errorf("%d: %d deletes", status, n)
		}
		if !recordExists(cfg.Home, "s1") {
			t.Errorf("%d: record must stay", status)
		}
	}
}

// A signal during the revoke at exit aborts it and keeps the record.
func TestCloseInterrupted(t *testing.T) {
	f, cfg, tok, _ := startRevokeStatus(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.setOverride(func(w http.ResponseWriter, r *http.Request) bool {
		cancel()
		<-r.Context().Done()
		return true
	})
	start := time.Now()
	err := tok.Close(ctx)
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("revoke not aborted")
	}
	if !recordExists(cfg.Home, "s1") {
		t.Error("record must stay")
	}
}
