package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// mintedIDs returns the project ids of the read and write scopes of the
// one mint request.
func mintedIDs(t *testing.T, f *fakeGitLab) (read, write []int64) {
	t.Helper()
	mints := f.requestsTo(http.MethodPost, "/api/v4/user/personal_access_tokens")
	if root := f.root; root != "" {
		mints = f.requestsTo(http.MethodPost, "/"+root+"/api/v4/user/personal_access_tokens")
	}
	if len(mints) != 1 {
		t.Fatalf("%d mints", len(mints))
	}
	var body mintRequest
	if err := json.Unmarshal(mints[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	for _, s := range body.GranularScopes {
		if s.Access != "selected_memberships" {
			continue
		}
		if slices.Contains(s.Permissions, "push_code") {
			write = s.ProjectIDs
		} else {
			read = s.ProjectIDs
		}
	}
	return read, write
}

func noMint(t *testing.T, f *fakeGitLab) {
	t.Helper()
	if n := len(f.requestsTo(http.MethodPost, "/api/v4/user/personal_access_tokens")); n != 0 {
		t.Errorf("%d mints", n)
	}
}

func TestDefaultFillsUnmatchedOnly(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{3, "team/secret"}, project{5, "team/app"}, project{8, "other/tool"}, project{9, "g/p"})
	var log syncBuffer
	var stderr bytes.Buffer
	cfg := f.testConfig(t, &log, rule("team/secret", "read"), rule("team/**", "write"))
	cfg.Stderr = &stderr
	cfg.Defaults = []DefaultGrant{
		{Path: "team/secret", Level: "write", Remote: "origin"}, // a rule matches, the rule wins
		{Path: "g/p", Level: "write", Remote: "origin"},
	}
	if _, err := Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	read, write := mintedIDs(t, f)
	if !slices.Equal(read, []int64{3}) || !slices.Equal(write, []int64{5, 9}) {
		t.Errorf("read %v write %v", read, write)
	}
	// other/tool has no rule and no default, so it is out.
	want := "stillsuit: default gitlab write for g/p (remote origin)\n"
	if stderr.String() != want {
		t.Errorf("stderr %q", stderr.String())
	}
	if !strings.Contains(log.String(), "gitlab: default write for g/p (remote origin)\n") {
		t.Errorf("log:\n%s", log.String())
	}
	if strings.Contains(log.String(), "default write for team/secret") {
		t.Errorf("log has a default line for a rule match:\n%s", log.String())
	}
}

func TestDefaultWithoutRules(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"}, project{7, "g/p"})
	var stderr bytes.Buffer
	cfg := f.testConfig(t, nil)
	cfg.Stderr = &stderr
	cfg.Defaults = []DefaultGrant{{Path: "g/p", Level: "read", Remote: "origin"}}
	tok, err := Start(context.Background(), cfg)
	if err != nil || tok == nil {
		t.Fatalf("got %v %v", tok, err)
	}
	read, write := mintedIDs(t, f)
	if !slices.Equal(read, []int64{7}) || len(write) != 0 {
		t.Errorf("read %v write %v", read, write)
	}
	if stderr.String() != "stillsuit: default gitlab read for g/p (remote origin)\n" {
		t.Errorf("stderr %q", stderr.String())
	}
}

func TestDefaultNoLeavesProjectOut(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "g/p"})
	var stderr bytes.Buffer
	var log syncBuffer
	cfg := f.testConfig(t, &log)
	cfg.Stderr = &stderr
	cfg.Defaults = []DefaultGrant{{Path: "g/p", Level: "no", Remote: "origin"}}
	tok, err := Start(context.Background(), cfg)
	if tok != nil || err != nil {
		t.Fatalf("got %v %v", tok, err)
	}
	noMint(t, f)
	// No rules and no grant of read or write: no list, no output at all.
	if n := len(f.requestsTo(http.MethodGet, "/api/v4/projects")); n != 0 {
		t.Errorf("%d project lists", n)
	}
	if stderr.String() != "" || strings.Contains(log.String(), "default") {
		t.Errorf("stderr %q log %q", stderr.String(), log.String())
	}
}

func TestDefaultNoKeepsRuleAndOthers(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "g/p"}, project{5, "g/q"})
	var stderr bytes.Buffer
	cfg := f.testConfig(t, nil, rule("g/p", "write"))
	cfg.Stderr = &stderr
	cfg.Defaults = []DefaultGrant{
		{Path: "g/p", Level: "no", Remote: "origin"},
		{Path: "g/q", Level: "no", Remote: "up"},
	}
	if _, err := Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	read, write := mintedIDs(t, f)
	if len(read) != 0 || !slices.Equal(write, []int64{4}) {
		t.Errorf("read %v write %v", read, write)
	}
	if stderr.String() != "" {
		t.Errorf("stderr %q", stderr.String())
	}
}

func TestDefaultPathWithoutCase(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "Team/Sub/App"})
	var stderr bytes.Buffer
	cfg := f.testConfig(t, nil)
	cfg.Stderr = &stderr
	cfg.Defaults = []DefaultGrant{{Path: "team/sub/app", Level: "read", Remote: "origin"}}
	if _, err := Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	read, _ := mintedIDs(t, f)
	if !slices.Equal(read, []int64{4}) {
		t.Errorf("read %v", read)
	}
}

// The default path has no context root. The project list has none either.
func TestDefaultWithContextRoot(t *testing.T) {
	f := newFakeGitLab(t)
	f.root = "git"
	f.addNamed(project{4, "g/p"}, project{5, "git/g"})
	cfg := f.testConfig(t, nil)
	cfg.Defaults = []DefaultGrant{{Path: "g/p", Level: "write", Remote: "origin"}}
	if _, err := Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	_, write := mintedIDs(t, f)
	if !slices.Equal(write, []int64{4}) {
		t.Errorf("write %v", write)
	}
}

func TestDefaultNotInProjectList(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"}, project{6, "g/q"})
	var stderr bytes.Buffer
	var log syncBuffer
	cfg := f.testConfig(t, &log)
	cfg.Stderr = &stderr
	cfg.Defaults = []DefaultGrant{
		{Path: "g/missing", Level: "write", Remote: "origin"},
		{Path: "g/q", Level: "read", Remote: "up"},
	}
	tok, err := Start(context.Background(), cfg)
	if err != nil || tok == nil {
		t.Fatalf("got %v %v", tok, err)
	}
	read, write := mintedIDs(t, f)
	if !slices.Equal(read, []int64{6}) || len(write) != 0 {
		t.Errorf("read %v write %v", read, write)
	}
	want := "stillsuit: warning: gitlab: default not in project list for g/missing (remote origin)\n" +
		"stillsuit: default gitlab read for g/q (remote up)\n"
	if stderr.String() != want {
		t.Errorf("stderr %q", stderr.String())
	}
	if !strings.Contains(log.String(), "gitlab: default not in project list for g/missing (remote origin)\n") {
		t.Errorf("log:\n%s", log.String())
	}
}

func TestDefaultOnlyNotInProjectList(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	var stderr bytes.Buffer
	cfg := f.testConfig(t, nil)
	cfg.Stderr = &stderr
	cfg.Defaults = []DefaultGrant{{Path: "g/missing", Level: "read", Remote: "origin"}}
	tok, err := Start(context.Background(), cfg)
	if tok != nil || err != nil {
		t.Fatalf("got %v %v", tok, err)
	}
	noMint(t, f)
	want := "stillsuit: warning: gitlab: default not in project list for g/missing (remote origin)\n" +
		"stillsuit: warning: gitlab: no project matches any rule or default grant, no token minted\n"
	if stderr.String() != want {
		t.Errorf("stderr %q", stderr.String())
	}
}

func TestNoRulesNoDefault(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	var stderr bytes.Buffer
	cfg := f.testConfig(t, nil)
	cfg.Stderr = &stderr
	tok, err := Start(context.Background(), cfg)
	if tok != nil || err != nil {
		t.Fatalf("got %v %v", tok, err)
	}
	noMint(t, f)
	if stderr.String() != "" {
		t.Errorf("stderr %q", stderr.String())
	}
}

func TestDefaultUnknownLevel(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "g/p"})
	cfg := f.testConfig(t, nil)
	cfg.Defaults = []DefaultGrant{{Path: "g/p", Level: "admin", Remote: "origin"}}
	if _, err := Start(context.Background(), cfg); err == nil {
		t.Fatal("no error")
	}
	noMint(t, f)
}

// The first default of a project wins. A second one that differs only in
// case is ignored.
func TestDefaultTwoForOneProject(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "g/p"})
	var stderr bytes.Buffer
	var log syncBuffer
	cfg := f.testConfig(t, &log)
	cfg.Stderr = &stderr
	cfg.Defaults = []DefaultGrant{
		{Path: "g/p", Level: "read", Remote: "origin"},
		{Path: "G/P", Level: "write", Remote: "up"},
	}
	if _, err := Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	read, write := mintedIDs(t, f)
	if !slices.Equal(read, []int64{4}) || len(write) != 0 {
		t.Errorf("read %v write %v", read, write)
	}
	want := "stillsuit: default gitlab read for g/p (remote origin)\n"
	if stderr.String() != want {
		t.Errorf("stderr %q", stderr.String())
	}
	if n := strings.Count(log.String(), "gitlab: default "); n != 1 {
		t.Errorf("%d default log lines:\n%s", n, log.String())
	}
}

// Two defaults for one project that is not in the list warn once.
func TestDefaultTwoNotInProjectList(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	var stderr bytes.Buffer
	cfg := f.testConfig(t, nil)
	cfg.Stderr = &stderr
	cfg.Defaults = []DefaultGrant{
		{Path: "g/missing", Level: "read", Remote: "origin"},
		{Path: "G/Missing", Level: "read", Remote: "up"},
	}
	if _, err := Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(stderr.String(), "default not in project list"); n != 1 {
		t.Errorf("%d warnings:\n%s", n, stderr.String())
	}
}

// The remote arrives escaped and cut. It is never cut again, so the
// closing quote and the marker stay.
func TestDefaultLongRemoteNotCut(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "g/p"})
	var stderr bytes.Buffer
	var log syncBuffer
	cfg := f.testConfig(t, &log)
	cfg.Stderr = &stderr
	remote := `"` + strings.Repeat(`\x80`, 64) + `"...`
	if len(remote) <= 200 {
		t.Fatalf("remote too short: %d", len(remote))
	}
	cfg.Defaults = []DefaultGrant{{Path: "g/p", Level: "read", Remote: remote}}
	if _, err := Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	want := "stillsuit: default gitlab read for g/p (remote " + remote + ")\n"
	if stderr.String() != want {
		t.Errorf("stderr %q", stderr.String())
	}
	if !strings.Contains(log.String(), "gitlab: default read for g/p (remote "+remote+")\n") {
		t.Errorf("log:\n%s", log.String())
	}
}

// stderrAfterList records how many project list calls the fake had seen
// when the first stderr line was written.
type stderrAfterList struct {
	f     *fakeGitLab
	lists int
	seen  bool
}

func (w *stderrAfterList) Write(p []byte) (int, error) {
	if !w.seen {
		w.seen = true
		w.lists = len(w.f.requestsTo(http.MethodGet, "/api/v4/projects"))
	}
	return len(p), nil
}

// The default line goes to stderr after the project list is read.
func TestDefaultStderrAfterProjectList(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "g/p"})
	w := &stderrAfterList{f: f}
	cfg := f.testConfig(t, nil)
	cfg.Stderr = w
	cfg.Defaults = []DefaultGrant{{Path: "g/p", Level: "read", Remote: "origin"}}
	if _, err := Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if !w.seen || w.lists == 0 {
		t.Errorf("seen %v, project list calls before the first line %d", w.seen, w.lists)
	}
}
