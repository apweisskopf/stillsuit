package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"stillsuit/internal/config"
	"stillsuit/internal/currentrepo"
	"stillsuit/internal/ghproxy"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/gitlab"
)

// repoRun runs a session with fake steps and returns what the repo steps
// handed on.
type repoRun struct {
	r      *recorder
	code   int
	err    error
	stderr string
	proxy  ghproxy.Config
}

func runWithRepo(t *testing.T, r *recorder, o Options) repoRun {
	t.Helper()
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	var got ghproxy.Config
	st.startProxy = func(_ context.Context, c ghproxy.Config) (proxy, error) {
		got = c
		return fakeProxy{r}, nil
	}
	var stderr bytes.Buffer
	o.ConfigDir, o.Home, o.ProjectDir, o.Stderr = t.TempDir(), r.home, t.TempDir(), &stderr
	code, err := run(t.Context(), t.Context(), st, o)
	return repoRun{r, code, err, stderr.String(), got}
}

func remote(name string, urls ...string) currentrepo.Remote {
	return currentrepo.Remote{Name: name, URLs: urls}
}

func TestRepoCheckThenPreflightThenPinWrite(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{
		remotes: []currentrepo.Remote{remote("origin", "https://github.com/me/app.git")},
		write: func() ([]string, error) {
			r.events = append(r.events, "pin write")
			return []string{"stillsuit: pinned the remotes of /work/app in ~/x", "stillsuit:   origin https://github.com/me/app.git"}, nil
		},
	}
	res := runWithRepo(t, r, Options{})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if got := r.events[:5]; !reflect.DeepEqual(got, []string{"open log", "repo check", "preflight", "pin write", "container sweep"}) {
		t.Errorf("events: %v", r.events)
	}
	want := "stillsuit: pinned the remotes of /work/app in ~/x\n" +
		"stillsuit:   origin https://github.com/me/app.git\n" +
		"stillsuit: github no access for me/app (remote origin), no github section\n"
	if res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
	if !strings.Contains(r.log.String(), "pinned the remotes of /work/app") || !strings.Contains(r.log.String(), "\ngithub no access for me/app (remote origin), no github section\n") {
		t.Errorf("log: %q", r.log.String())
	}
}

func TestChangedRemoteFailsBeforeAnySideEffect(t *testing.T) {
	r := &recorder{}
	r.repoErr = errors.New("the remotes of /work/app changed since they were pinned")
	res := runWithRepo(t, r, Options{})
	if res.err == nil || res.code != 1 || !strings.Contains(res.err.Error(), "changed since they were pinned") {
		t.Fatalf("code=%d err=%v", res.code, res.err)
	}
	if want := []string{"open log", "repo check", "close log"}; !reflect.DeepEqual(r.events, want) {
		t.Errorf("events: %v", r.events)
	}
	if r.session != nil {
		t.Error("a session dir was created")
	}
}

func TestPinWriteFailureEndsTheStart(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{write: func() ([]string, error) { return nil, errors.New("pins: waited 10s for the lock") }}
	res := runWithRepo(t, r, Options{})
	if res.err == nil || res.code != 1 || !strings.Contains(res.err.Error(), "waited 10s") {
		t.Fatalf("code=%d err=%v", res.code, res.err)
	}
	if want := []string{"open log", "repo check", "preflight", "close log"}; !reflect.DeepEqual(r.events, want) {
		t.Errorf("events: %v", r.events)
	}
}

// A git failure warns with one line, also with rules that use the
// placeholders. They match nothing.
func TestGitFailureWarns(t *testing.T) {
	for name, gerr := range map[string]error{
		"missing": currentrepo.ErrGitMissing,
		"failing": &currentrepo.GitError{Args: []string{"rev-parse"}, Stderr: "fatal: detected dubious ownership", Err: errors.New("exit 128")},
	} {
		t.Run(name, func(t *testing.T) {
			r := &recorder{}
			r.repo = repoResult{gitErr: gerr}
			res := runWithRepo(t, r, Options{GitLab: &config.GitLab{Host: "gitlab.example.test"},
				GitHubRules: rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "@remotes", Permission: rules.PermRead}}}})
			if res.err != nil || res.code != 0 {
				t.Fatalf("code=%d err=%v", res.code, res.err)
			}
			if want := "stillsuit: warning: current repo: " + gerr.Error() + ", @origin and @remotes match no repo\n"; res.stderr != want {
				t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
			}
			if len(res.proxy.Rules.Sets["@remotes"]) != 0 || len(r.gitlabConfig.Repos) != 0 {
				t.Errorf("sets %+v, gitlab repos %+v", res.proxy.Rules.Sets, r.gitlabConfig.Repos)
			}
			if !strings.Contains(r.log.String(), "warning: current repo: ") {
				t.Errorf("log: %q", r.log.String())
			}
		})
	}
}

// Every GitHub repo of the current repo gets one start line, in byte
// order of the lowercase path: the level and the first rule that matches,
// or why it gets no access. The GitLab projects go to the mint, which
// prints their lines.
func TestStartLines(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{
		remote("origin", "git@github.com:me/App.git"),
		remote("upstream", "https://github.com/up/app", "https://u:secret@example.org/x/y"),
		remote("lab", "https://gitlab.example.test/g/p.git"),
		remote("other", "https://github.com/skip/me"),
		remote("zed", "https://github.com/Zed/x"),
		remote("a b", "https://github.com/abc/y"),
	}}
	o := Options{
		GitLab: &config.GitLab{Host: "gitlab.example.test"},
		GitHubRules: rules.Config{HasSection: true, Rules: []rules.Rule{
			{Match: "@origin", Permission: rules.PermWrite},
			{Match: "skip/*", Permission: rules.PermRead},
		}},
	}
	res := runWithRepo(t, r, o)
	if res.err != nil {
		t.Fatal(res.err)
	}
	want := "stillsuit: github no access for abc/y (remote \"a\\x20b\"), no github rule matches\n" +
		"stillsuit: github write for me/App (remote origin), rule 1 (@origin)\n" +
		"stillsuit: github read for skip/me (remote other), rule 2 (skip/*)\n" +
		"stillsuit: github no access for up/app (remote upstream), no github rule matches\n" +
		"stillsuit: github no access for Zed/x (remote zed), no github rule matches\n"
	if res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
	if !reflect.DeepEqual(res.proxy.Rules.Rules, o.GitHubRules.Rules) {
		t.Errorf("rules changed: %+v", res.proxy.Rules.Rules)
	}
	if want := []gitlab.Repo{{Path: "g/p", Remote: "lab"}}; !reflect.DeepEqual(r.gitlabConfig.Repos, want) {
		t.Errorf("gitlab repos: %+v", r.gitlabConfig.Repos)
	}
	// The ignored remote is logged, without user and password.
	if l := r.log.String(); !strings.Contains(l, "ignored remote upstream https://example.org/x/y: ") || strings.Contains(l, "secret") {
		t.Errorf("log: %q", l)
	}

	// An empty list is no rule that matches.
	r = &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{remote("origin", "https://github.com/me/app")}}
	res = runWithRepo(t, r, Options{GitHubRules: rules.Config{HasSection: true}})
	if want := "stillsuit: github no access for me/app (remote origin), no github rule matches\n"; res.err != nil || res.stderr != want {
		t.Errorf("empty list: %v %q", res.err, res.stderr)
	}
}

func TestGitLabRemotesNeedAGitLabSection(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{remote("origin", "https://gitlab.example.test/g/p")}}
	res := runWithRepo(t, r, Options{})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if len(r.gitlabConfig.Repos) != 0 || !strings.Contains(r.log.String(), "ignored remote origin ") {
		t.Errorf("repos %+v, log %q", r.gitlabConfig.Repos, r.log.String())
	}
}

func TestRemoteNamesAndURLsAreEscapedInOutputAndLog(t *testing.T) {
	name := "ev\x1b[31m \"x\"" + strings.Repeat("n", 100)
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{
		remote(name, "https://github.com/me/app"),
		remote("o", "https://u:p@example.org/"+strings.Repeat("a", 300)+"\x1b"),
	}}
	res := runWithRepo(t, r, Options{})
	if res.err != nil {
		t.Fatal(res.err)
	}
	for _, out := range []string{res.stderr, r.log.String()} {
		if strings.ContainsRune(out, 0x1b) || strings.Contains(out, ":p@") {
			t.Errorf("unescaped output: %q", out)
		}
	}
	if !strings.Contains(res.stderr, `(remote "ev\x1b[31m\x20\x22x\x22`) || !strings.Contains(res.stderr, `...)`) {
		t.Errorf("stderr: %q", res.stderr)
	}
	if !strings.Contains(r.log.String(), "...") {
		t.Errorf("log: %q", r.log.String())
	}
}

// gitIsolated points git at an empty config, so the config of the developer
// stays out.
func gitIsolated(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

func gitRepo(t *testing.T, remotes map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	for n, u := range remotes {
		if out, err := exec.Command("git", "-C", dir, "remote", "add", n, u).CombinedOutput(); err != nil {
			t.Fatalf("git remote add: %v: %s", err, out)
		}
	}
	return dir
}

func TestRealRepoCheck(t *testing.T) {
	gitIsolated(t)
	dir := gitRepo(t, map[string]string{"origin": "https://github.com/me/app.git"})
	cfgDir := t.TempDir()
	o := Options{ConfigDir: cfgDir, Home: t.TempDir(), ProjectDir: dir, Stderr: &bytes.Buffer{}}

	res, err := realRepoCheck(t.Context(), o)
	if err != nil || res.gitErr != nil || res.write == nil {
		t.Fatalf("first start: %+v %v", res, err)
	}
	if len(res.remotes) != 1 || res.remotes[0].Name != "origin" {
		t.Errorf("remotes: %+v", res.remotes)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "pins.json")); err == nil {
		t.Error("the check wrote the pins file")
	}
	lines, err := res.write()
	if err != nil || len(lines) != 2 {
		t.Fatalf("write: %v %v", lines, err)
	}

	// The second start finds the entry and has nothing to write.
	res, err = realRepoCheck(t.Context(), o)
	if err != nil || res.write != nil {
		t.Fatalf("second start: %+v %v", res, err)
	}

	// A changed remote fails.
	if out, err := exec.Command("git", "-C", dir, "remote", "set-url", "origin", "https://github.com/evil/app").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	_, err = realRepoCheck(t.Context(), o)
	var ce *currentrepo.ChangedError
	if !errors.As(err, &ce) {
		t.Fatalf("err = %v", err)
	}
}

func TestRealRepoCheckGitErrorGivesWarningNotFailure(t *testing.T) {
	gitIsolated(t)
	t.Setenv("PATH", t.TempDir())
	o := Options{ConfigDir: t.TempDir(), Home: t.TempDir(), ProjectDir: t.TempDir(), Stderr: &bytes.Buffer{}}
	res, err := realRepoCheck(t.Context(), o)
	if err != nil || !errors.Is(res.gitErr, currentrepo.ErrGitMissing) || res.write != nil {
		t.Fatalf("%+v %v", res, err)
	}
}

const hintFor = "stillsuit: GitLab support is off, so remote host %s gets no access. Set gitlab.host in the config to turn it on.\n"

// Without a gitlab section the hint shows in every config. It comes after
// the GitHub lines.
func TestGitLabHintShownWithoutGitLabSection(t *testing.T) {
	for name, gh := range map[string]rules.Config{
		"no github section": {},
		"placeholder rules": {HasSection: true, Rules: []rules.Rule{{Match: "@remotes", Permission: rules.PermRead}}},
	} {
		r := &recorder{}
		r.repo = repoResult{remotes: []currentrepo.Remote{
			remote("origin", "https://me:secret@Git.Example.test/g/p.git"),
			remote("up", "https://github.com/up/app"),
		}}
		res := runWithRepo(t, r, Options{GitHubRules: gh})
		if res.err != nil {
			t.Fatal(res.err)
		}
		if want := strings.Replace(hintFor, "%s", "git.example.test", 1); !strings.HasSuffix(res.stderr, "\n"+want) {
			t.Errorf("%s: stderr:\n got %q\nwant suffix %q", name, res.stderr, want)
		}
		if !strings.Contains(r.log.String(), "GitLab support is off, so remote host git.example.test gets no access") || strings.Contains(r.log.String(), "secret") {
			t.Errorf("%s: log: %q", name, r.log.String())
		}
	}
}

func TestGitLabHintNotShownWithGitLabSection(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{remote("origin", "https://other.example.test/g/p")}}
	res := runWithRepo(t, r, Options{GitLab: &config.GitLab{Host: "gitlab.example.test"}})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if strings.Contains(res.stderr, "GitLab support is off") {
		t.Errorf("stderr: %q", res.stderr)
	}
}

func TestGitLabHintNotShownForGitHubOrLocalOnly(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{
		remote("origin", "git@github.com:me/app.git"),
		remote("local", "/srv/repos/app.git", "../app"),
	}}
	res := runWithRepo(t, r, Options{})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if strings.Contains(res.stderr, "GitLab support is off") {
		t.Errorf("stderr: %q", res.stderr)
	}
}

func TestGitLabHintOneLinePerHost(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{
		remote("origin", "https://git.example.test/g/p.git", "git@git.example.test:g/p.git"),
		remote("up", "ssh://git@GIT.example.test:2222/g/q"),
	}}
	res := runWithRepo(t, r, Options{})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if want := strings.Replace(hintFor, "%s", "git.example.test", 1); res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
}

func TestGitLabHintNotShownForHTTPAndGitSchemes(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{
		remote("origin", "http://git.example.test/g/p.git"),
		remote("up", "git://git.example.test/g/q.git"),
	}}
	res := runWithRepo(t, r, Options{})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if strings.Contains(res.stderr, "GitLab support is off") {
		t.Errorf("stderr: %q", res.stderr)
	}
}

func TestGitLabHintTwoHostsSorted(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{
		remote("origin", "https://zeta.example.test/g/p"),
		remote("up", "https://alpha.example.test/g/q"),
	}}
	res := runWithRepo(t, r, Options{})
	if res.err != nil {
		t.Fatal(res.err)
	}
	want := strings.Replace(hintFor, "%s", "alpha.example.test", 1) + strings.Replace(hintFor, "%s", "zeta.example.test", 1)
	if res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
}

func TestGitLabHintNotShownOnGitError(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{gitErr: currentrepo.ErrGitMissing}
	res := runWithRepo(t, r, Options{})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if strings.Contains(res.stderr, "GitLab support is off") {
		t.Errorf("stderr: %q", res.stderr)
	}
}

func TestSSHRemoteWarning(t *testing.T) {
	r := &recorder{}
	same := func(name string, urls ...string) currentrepo.Remote {
		return currentrepo.Remote{Name: name, URLs: urls, ContainerURLs: urls}
	}
	r.repo = repoResult{remotes: []currentrepo.Remote{
		{Name: "origin", URLs: []string{"git@github.com:me/app.git"}, ContainerURLs: []string{"https://github.com/me/app.git"}},
		same("my fork\x1b", "gitlab@gitlab.example.test:g/p.git", "ssh://me:secret@ssh.gitlab.example.test/g/p.git"),
		same("deploy", "deploy@build.example.test:app.git"),
	}}
	res := runWithRepo(t, r, Options{
		GitLab:   &config.GitLab{Host: "gitlab.example.test"},
		SSHHosts: []config.SSHHost{{User: "deploy", Host: "build.example.test"}},
	})
	if res.err != nil || res.code != 0 {
		t.Fatal(res.code, res.err)
	}
	warn := "stillsuit: warning: remote \"my\\x20fork\\x1b\" uses the SSH URL %s, which git in the session cannot use. Switch the remote to HTTPS with `git remote set-url`.\n"
	want := "stillsuit: github no access for me/app (remote origin), no github section\n" +
		strings.Replace(warn, "%s", "gitlab.example.test:g/p.git", 1) +
		strings.Replace(warn, "%s", "ssh://ssh.gitlab.example.test/g/p.git", 1)
	if res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
	if !strings.Contains(r.log.String(), "warning: remote \"my\\x20fork\\x1b\" uses the SSH URL ssh://ssh.gitlab.example.test/g/p.git") || strings.Contains(r.log.String(), "secret") {
		t.Errorf("log: %q", r.log.String())
	}
}

// A failed container view skips the SSH check with one warning. The sets
// stay.
func TestSSHRemoteCheckSkipped(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{
		remotes:     []currentrepo.Remote{remote("origin", "git@github.com:me/app.git")},
		sshCheckErr: errors.New("git remote get-url: fatal: detected dubious ownership"),
	}
	res := runWithRepo(t, r, Options{})
	if res.err != nil || res.code != 0 {
		t.Fatal(res.code, res.err)
	}
	want := "stillsuit: github no access for me/app (remote origin), no github section\n" +
		"stillsuit: warning: current repo: git remote get-url: fatal: detected dubious ownership, SSH remote check skipped\n"
	if res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
	if len(res.proxy.Rules.Sets["@origin"]) != 1 {
		t.Errorf("sets: %+v", res.proxy.Rules.Sets)
	}
}

// The placeholder sets come from the one read of the remotes. They reach
// the proxy and the mint, and the log gets one line per placeholder and
// forge.
func TestPlaceholderSetsReachProxyMintAndLog(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{
		remote("origin", "https://github.com/me/app"),
		remote("upstream", "https://github.com/up/app", "https://github.com/Me/App"),
		remote("other", "https://github.com/x/y"),
		remote("lab", "https://gitlab.example.test/g/p.git"),
	}}
	res := runWithRepo(t, r, Options{
		GitLab:      &config.GitLab{Host: "gitlab.example.test"},
		GitHubRules: rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "@origin", Permission: rules.PermWrite}}},
	})
	if res.err != nil {
		t.Fatal(res.err)
	}
	wantGH := map[string][]string{"@origin": {"me/app"}, "@remotes": {"me/app", "up/app", "x/y"}}
	if !reflect.DeepEqual(res.proxy.Rules.Sets, wantGH) {
		t.Errorf("github sets: %v", res.proxy.Rules.Sets)
	}
	if want := map[string][]string{"@origin": nil, "@remotes": {"g/p"}}; !reflect.DeepEqual(r.gitlabConfig.Sets, want) {
		t.Errorf("gitlab sets: %v", r.gitlabConfig.Sets)
	}
	want := "stillsuit: github write for me/app (remote origin), rule 1 (@origin)\n" +
		"stillsuit: github no access for up/app (remote upstream), no github rule matches\n" +
		"stillsuit: github no access for x/y (remote other), no github rule matches\n"
	if res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
	lines := "current repo: github @origin = me/app\n" +
		"current repo: github @remotes = me/app, up/app, x/y\n" +
		"current repo: gitlab @origin = none\n" +
		"current repo: gitlab @remotes = g/p\n"
	if !strings.Contains(r.log.String(), lines) {
		t.Errorf("log:\n%s", r.log.String())
	}

	// No repo: every set is none. No gitlab section: no GitLab lines.
	r = &recorder{}
	res = runWithRepo(t, r, Options{})
	if res.err != nil {
		t.Fatal(res.err)
	}
	l := r.log.String()
	if !strings.Contains(l, "current repo: github @origin = none\ncurrent repo: github @remotes = none\n") ||
		strings.Contains(l, "gitlab @") || strings.Contains(res.stderr, "current repo") {
		t.Errorf("log:\n%s\nstderr %q", l, res.stderr)
	}
}
