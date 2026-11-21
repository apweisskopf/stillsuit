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
		"stillsuit: default github read for me/app (remote origin)\n"
	if res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
	if !strings.Contains(r.log.String(), "pinned the remotes of /work/app") || !strings.Contains(r.log.String(), "default github read for me/app (remote origin)") {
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

func TestGitFailureWarnsAndGrantsNothing(t *testing.T) {
	for name, gerr := range map[string]error{
		"missing": currentrepo.ErrGitMissing,
		"failing": &currentrepo.GitError{Args: []string{"rev-parse"}, Stderr: "fatal: detected dubious ownership", Err: errors.New("exit 128")},
	} {
		t.Run(name, func(t *testing.T) {
			r := &recorder{}
			r.repo = repoResult{gitErr: gerr}
			res := runWithRepo(t, r, Options{GitLab: &config.GitLab{Host: "gitlab.example.test"}})
			if res.err != nil || res.code != 0 {
				t.Fatalf("code=%d err=%v", res.code, res.err)
			}
			if !strings.Contains(res.stderr, "stillsuit: warning: current repo: ") || !strings.Contains(res.stderr, "no default grant") {
				t.Errorf("stderr: %q", res.stderr)
			}
			if strings.Contains(res.stderr, "default github") || len(res.proxy.Rules.Defaults) != 0 || len(r.gitlabConfig.Defaults) != 0 {
				t.Errorf("a grant was made: %q %+v %+v", res.stderr, res.proxy.Rules.Defaults, r.gitlabConfig.Defaults)
			}
			if !strings.Contains(r.log.String(), "warning: current repo: ") {
				t.Errorf("log: %q", r.log.String())
			}
		})
	}
}

func TestDefaultGrantsReachProxyAndMint(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{
		remote("origin", "git@github.com:me/App.git"),
		remote("upstream", "https://github.com/up/app", "https://u:secret@example.org/x/y"),
		remote("lab", "https://gitlab.example.test/g/p.git"),
		remote("other", "https://github.com/skip/me"),
	}}
	o := Options{
		CurrentRepo: config.CurrentRepo{
			GitHub: config.ForgeLevels{Origin: config.PermWrite, OtherRemotes: config.PermRead},
			GitLab: config.ForgeLevels{Origin: config.PermRead, OtherRemotes: config.PermWrite},
		},
		GitLab: &config.GitLab{Host: "gitlab.example.test"},
		// A config rule matches skip/me: it gets a grant, but no line.
		GitHubRules: rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "skip/*", Permission: rules.PermRead}}},
	}
	res := runWithRepo(t, r, o)
	if res.err != nil {
		t.Fatal(res.err)
	}
	wantGH := []rules.DefaultGrant{
		{Repo: "me/App", Permission: rules.PermWrite, Remote: "origin"},
		{Repo: "skip/me", Permission: rules.PermRead, Remote: "other"},
		{Repo: "up/app", Permission: rules.PermRead, Remote: "upstream"},
	}
	if !reflect.DeepEqual(res.proxy.Rules.Defaults, wantGH) {
		t.Errorf("github defaults: %+v", res.proxy.Rules.Defaults)
	}
	if !reflect.DeepEqual(res.proxy.Rules.Rules, o.GitHubRules.Rules) {
		t.Errorf("rules changed: %+v", res.proxy.Rules.Rules)
	}
	wantGL := []gitlab.DefaultGrant{{Path: "g/p", Level: config.PermWrite, Remote: "lab"}}
	if !reflect.DeepEqual(r.gitlabConfig.Defaults, wantGL) {
		t.Errorf("gitlab defaults: %+v", r.gitlabConfig.Defaults)
	}
	want := "stillsuit: default github write for me/App (remote origin)\n" +
		"stillsuit: default github read for up/app (remote upstream)\n"
	if res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
	// The ignored remote is logged, without user and password.
	if l := r.log.String(); !strings.Contains(l, "ignored remote upstream https://example.org/x/y: ") || strings.Contains(l, "secret") {
		t.Errorf("log: %q", l)
	}
}

func TestLevelNoGivesNoGrantAndNoLine(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{remote("origin", "https://github.com/me/app")}}
	res := runWithRepo(t, r, Options{CurrentRepo: config.CurrentRepo{
		GitHub: config.ForgeLevels{Origin: config.LevelNo, OtherRemotes: config.LevelNo},
	}})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if res.stderr != "" || len(res.proxy.Rules.Defaults) != 0 {
		t.Errorf("stderr %q, defaults %+v", res.stderr, res.proxy.Rules.Defaults)
	}
}

func TestGitLabRemotesNeedAGitLabSection(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{remote("origin", "https://gitlab.example.test/g/p")}}
	res := runWithRepo(t, r, Options{})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if len(r.gitlabConfig.Defaults) != 0 || !strings.Contains(r.log.String(), "ignored remote origin ") {
		t.Errorf("defaults %+v, log %q", r.gitlabConfig.Defaults, r.log.String())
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
	if got := res.proxy.Rules.Defaults; len(got) != 1 || got[0].Remote != currentrepo.EscapeName(name) {
		t.Errorf("proxy defaults: %+v", got)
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

// allLevelsNo sets every level to "no".
var allLevelsNo = config.CurrentRepo{
	GitHub: config.ForgeLevels{Origin: config.LevelNo, OtherRemotes: config.LevelNo},
	GitLab: config.ForgeLevels{Origin: config.LevelNo, OtherRemotes: config.LevelNo},
}

// The levels play no part in the pins.
func TestRealRepoCheck(t *testing.T) {
	for name, levels := range map[string]config.CurrentRepo{"default levels": {}, "all levels no": allLevelsNo} {
		t.Run(name, func(t *testing.T) { testRealRepoCheck(t, levels) })
	}
}

func testRealRepoCheck(t *testing.T, levels config.CurrentRepo) {
	gitIsolated(t)
	dir := gitRepo(t, map[string]string{"origin": "https://github.com/me/app.git"})
	cfgDir := t.TempDir()
	o := Options{ConfigDir: cfgDir, Home: t.TempDir(), ProjectDir: dir, Stderr: &bytes.Buffer{}, CurrentRepo: levels}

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

func TestRealRepoCheckBothGitHubNoGivesHint(t *testing.T) {
	gitIsolated(t)
	dir := gitRepo(t, map[string]string{"origin": "https://git.example.test/g/p"})
	no := config.ForgeLevels{Origin: config.LevelNo, OtherRemotes: config.LevelNo}
	o := Options{ConfigDir: t.TempDir(), Home: t.TempDir(), ProjectDir: dir, Stderr: &bytes.Buffer{},
		CurrentRepo: config.CurrentRepo{GitHub: no}}
	res, err := realRepoCheck(t.Context(), o)
	if err != nil || res.write == nil || res.gitErr != nil || len(res.remotes) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := gitlabHints(res.remotes, o); len(got) != 1 || !strings.Contains(got[0], "git.example.test") {
		t.Errorf("hints = %q", got)
	}
}

func TestRealRepoCheckGitErrorGivesWarningNotFailure(t *testing.T) {
	gitIsolated(t)
	t.Setenv("PATH", t.TempDir())
	for _, levels := range []config.CurrentRepo{{}, allLevelsNo} {
		o := Options{ConfigDir: t.TempDir(), Home: t.TempDir(), ProjectDir: t.TempDir(), Stderr: &bytes.Buffer{}, CurrentRepo: levels}
		res, err := realRepoCheck(t.Context(), o)
		if err != nil || !errors.Is(res.gitErr, currentrepo.ErrGitMissing) || res.write != nil {
			t.Fatalf("%+v %v", res, err)
		}
	}
}

const hintFor = "stillsuit: GitLab support is off, so remote host %s gets no access. Set gitlab.host in the config to turn it on.\n"

func TestGitLabHintShownWithoutGitLabSection(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{
		remote("origin", "https://me:secret@Git.Example.test/g/p.git"),
	}}
	res := runWithRepo(t, r, Options{})
	if res.err != nil {
		t.Fatal(res.err)
	}
	if want := strings.Replace(hintFor, "%s", "git.example.test", 1); res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
	if !strings.Contains(r.log.String(), "GitLab support is off, so remote host git.example.test gets no access") || strings.Contains(r.log.String(), "secret") {
		t.Errorf("log: %q", r.log.String())
	}
	if len(r.gitlabConfig.Defaults) != 0 {
		t.Errorf("a grant was made: %+v", r.gitlabConfig.Defaults)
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

func TestGitLabHintNotShownWithBothLevelsNo(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{remote("origin", "https://git.example.test/g/p")}}
	res := runWithRepo(t, r, Options{CurrentRepo: config.CurrentRepo{
		GitLab: config.ForgeLevels{Origin: config.LevelNo, OtherRemotes: config.LevelNo},
	}})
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
	want := "stillsuit: default github read for me/app (remote origin)\n" +
		strings.Replace(warn, "%s", "gitlab.example.test:g/p.git", 1) +
		strings.Replace(warn, "%s", "ssh://ssh.gitlab.example.test/g/p.git", 1)
	if res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
	if !strings.Contains(r.log.String(), "warning: remote \"my\\x20fork\\x1b\" uses the SSH URL ssh://ssh.gitlab.example.test/g/p.git") || strings.Contains(r.log.String(), "secret") {
		t.Errorf("log: %q", r.log.String())
	}
}

// A failed container view skips the SSH check with one warning. The grants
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
	want := "stillsuit: default github read for me/app (remote origin)\n" +
		"stillsuit: warning: current repo: git remote get-url: fatal: detected dubious ownership, SSH remote check skipped\n"
	if res.stderr != want {
		t.Errorf("stderr:\n got %q\nwant %q", res.stderr, want)
	}
	if len(res.proxy.Rules.Defaults) != 1 {
		t.Errorf("defaults: %+v", res.proxy.Rules.Defaults)
	}
}

// The levels play no part in the SSH warnings and the git error line.
func TestSSHWarningsAndGitErrorWithAllLevelsNo(t *testing.T) {
	r := &recorder{}
	r.repo = repoResult{remotes: []currentrepo.Remote{{Name: "origin", URLs: []string{"me@github.com:me/app.git"}, ContainerURLs: []string{"me@github.com:me/app.git"}}}}
	res := runWithRepo(t, r, Options{CurrentRepo: allLevelsNo})
	want := "stillsuit: warning: remote origin uses the SSH URL github.com:me/app.git, which git in the session cannot use. Switch the remote to HTTPS with `git remote set-url`.\n"
	if res.err != nil || res.stderr != want {
		t.Errorf("err %v, stderr:\n got %q\nwant %q", res.err, res.stderr, want)
	}

	r = &recorder{}
	r.repo = repoResult{sshCheckErr: errors.New("git remote get-url: fatal: x")}
	res = runWithRepo(t, r, Options{CurrentRepo: allLevelsNo})
	if want := "stillsuit: warning: current repo: git remote get-url: fatal: x, SSH remote check skipped\n"; res.err != nil || res.stderr != want {
		t.Errorf("err %v, stderr:\n got %q\nwant %q", res.err, res.stderr, want)
	}

	r = &recorder{}
	r.repo = repoResult{gitErr: currentrepo.ErrGitMissing}
	res = runWithRepo(t, r, Options{CurrentRepo: allLevelsNo})
	if want := "stillsuit: warning: current repo: git not found on the host, no default grant\n"; res.err != nil || res.stderr != want {
		t.Errorf("err %v, stderr:\n got %q\nwant %q", res.err, res.stderr, want)
	}
}

// The placeholder sets come from the one read of the remotes. They reach
// the proxy and the mint, and the log gets one line per placeholder and
// forge. A repo that a placeholder rule matches gets no default line.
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
	want := "stillsuit: default github read for up/app (remote upstream)\n" +
		"stillsuit: default github read for x/y (remote other)\n"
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
