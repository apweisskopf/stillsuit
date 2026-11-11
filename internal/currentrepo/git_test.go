package currentrepo

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"stillsuit/internal/config"
)

// isolate keeps the developer's git config out: HOME and GIT_CONFIG_GLOBAL
// point at a temp dir, and the system config is off. It returns the global
// config file, which the test may fill.
func isolate(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	home := t.TempDir()
	global := filepath.Join(home, "gitconfig")
	if err := os.WriteFile(global, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, v := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT", "GIT_CEILING_DIRECTORIES"} {
		t.Setenv(v, "")
		os.Unsetenv(v)
	}
	return global
}

// gitT runs git in dir for test setup.
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// newRepo makes a repo with one empty commit.
func newRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repo")
	gitT(t, filepath.Dir(dir), "init", "-q", dir)
	gitT(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x")
	return dir
}

func readRepo(t *testing.T, dir string) Repo {
	t.Helper()
	r, err := Read(context.Background(), dir, nil, true)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return r
}

// same is a remote whose URLs are the same on the host and in the
// container.
func same(name string, urls ...string) Remote {
	return Remote{Name: name, URLs: urls, ContainerURLs: urls}
}

func TestReadRemotes(t *testing.T) {
	global := isolate(t)
	dir := newRepo(t)
	gitT(t, dir, "remote", "add", "origin", "https://github.com/me/app.git")
	gitT(t, dir, "remote", "set-url", "--add", "origin", "git@github.com:me/app2.git")
	gitT(t, dir, "remote", "set-url", "--push", "origin", "git@github.com:me/push.git")
	gitT(t, dir, "remote", "add", "--", "-x", "https://github.com/a/b")
	// Odd names only come in through the config.
	odd := "a b\"c\x1b.d"
	gitT(t, dir, "config", "remote."+odd+".url", "github.com:a/odd")
	gitT(t, dir, "config", "remote.fetchonly.fetch", "+refs/heads/*:refs/remotes/fetchonly/*")
	gitT(t, dir, "config", "remote.pushDefault", "origin")
	// insteadOf from the global config applies.
	gitT(t, dir, "config", "--file", global, "url.https://github.com/rewritten/.insteadOf", "gh:")
	gitT(t, dir, "remote", "add", "rw", "gh:app")

	r := readRepo(t, dir)
	if r.Kind != TopLevel {
		t.Fatalf("kind = %v", r.Kind)
	}
	want := []Remote{
		same("-x", "https://github.com/a/b"),
		same(odd, "github.com:a/odd"),
		// git turns a remote with no URL into a URL of its own name.
		same("fetchonly", "fetchonly"),
		// The container rewrites the GitHub SSH URLs to HTTPS.
		{Name: "origin", URLs: []string{"https://github.com/me/app.git", "git@github.com:me/app2.git", "git@github.com:me/push.git"},
			ContainerURLs: []string{"https://github.com/me/app.git", "https://github.com/me/app2.git", "https://github.com/me/push.git"}},
		// The container has no global config, so it sees the raw URL.
		{Name: "rw", URLs: []string{"https://github.com/rewritten/app"}, ContainerURLs: []string{"gh:app"}},
	}
	if !reflect.DeepEqual(r.Remotes, want) {
		t.Errorf("remotes =\n%q\nwant\n%q", r.Remotes, want)
	}
}

func TestReadNoRemotes(t *testing.T) {
	isolate(t)
	dir := filepath.Join(t.TempDir(), "repo")
	gitT(t, filepath.Dir(dir), "init", "-q", dir)
	r := readRepo(t, dir)
	if r.Kind != TopLevel || len(r.Remotes) != 0 {
		t.Errorf("got %+v", r)
	}
}

func TestReadNotTopLevel(t *testing.T) {
	isolate(t)
	dir := newRepo(t)
	gitT(t, dir, "remote", "add", "origin", "https://github.com/me/app.git")
	sub := filepath.Join(dir, "sub")
	os.Mkdir(sub, 0o755)
	bare := filepath.Join(t.TempDir(), "bare.git")
	gitT(t, filepath.Dir(bare), "init", "-q", "--bare", bare)
	for name, d := range map[string]string{
		"subdir":     sub,
		"git dir":    filepath.Join(dir, ".git"),
		"bare":       bare,
		"bare inner": filepath.Join(bare, "refs"),
	} {
		r := readRepo(t, d)
		if r.Kind != NotTopLevel || r.Remotes != nil {
			t.Errorf("%s: got %+v", name, r)
		}
	}
}

func TestReadSymlinkToTopLevel(t *testing.T) {
	isolate(t)
	dir := newRepo(t)
	gitT(t, dir, "remote", "add", "origin", "https://github.com/me/app.git")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	r := readRepo(t, link)
	if r.Kind != TopLevel || len(r.Remotes) != 1 {
		t.Errorf("got %+v", r)
	}
}

func TestReadLinkedWorktree(t *testing.T) {
	isolate(t)
	dir := newRepo(t)
	gitT(t, dir, "remote", "add", "origin", "https://github.com/me/app.git")
	wt := filepath.Join(t.TempDir(), "wt")
	gitT(t, dir, "worktree", "add", "-q", "-b", "wt", wt)
	r := readRepo(t, wt)
	want := []Remote{same("origin", "https://github.com/me/app.git")}
	if r.Kind != TopLevel || !reflect.DeepEqual(r.Remotes, want) {
		t.Errorf("got %+v", r)
	}
	if r := readRepo(t, filepath.Join(wt)); r.Kind != TopLevel {
		t.Errorf("again: %+v", r)
	}
}

func TestReadNotRepo(t *testing.T) {
	isolate(t)
	dir := t.TempDir()
	// Make sure the temp dir is not inside a repo of the test host.
	if exec.Command("git", "-C", dir, "rev-parse", "--git-dir").Run() == nil {
		t.Skip("temp dir is inside a git repo")
	}
	r := readRepo(t, dir)
	if r.Kind != NotRepo || r.Remotes != nil {
		t.Errorf("got %+v", r)
	}
}

func TestReadGitMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := Read(context.Background(), t.TempDir(), nil, true)
	if !errors.Is(err, ErrGitMissing) {
		t.Fatalf("err = %v", err)
	}
}

// fakeGit puts a git script on PATH that runs body for every call.
func fakeGit(t *testing.T, body string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestReadGitError(t *testing.T) {
	isolate(t)
	fakeGit(t, `
case "$*" in
"rev-parse --local-env-vars") echo GIT_DIR ;;
*) printf 'warning: x\nfatal: detected dubious ownership in \033]0;repo\n' >&2; exit 128 ;;
esac
`)
	_, err := Read(context.Background(), t.TempDir(), nil, true)
	var ge *GitError
	if !errors.As(err, &ge) {
		t.Fatalf("err = %v", err)
	}
	want := `git rev-parse --show-toplevel: warning: x`
	if err.Error() != want {
		t.Errorf("err = %q, want %q", err.Error(), want)
	}
}

func TestReadGitErrorEscaped(t *testing.T) {
	isolate(t)
	// The remote name in the args and in stderr holds an ESC.
	fakeGit(t, `
case "$*" in
"rev-parse --local-env-vars") ;;
"rev-parse --show-toplevel") pwd -P ;;
"config -z --get-regexp ^remote\.") printf 'remote.x\033[31m.url\nu\0' ;;
*) printf "fatal: bad remote 'x\033[31m'\n" >&2; exit 128 ;;
esac
`)
	_, err := Read(context.Background(), t.TempDir(), nil, true)
	var ge *GitError
	if !errors.As(err, &ge) || strings.ContainsRune(err.Error(), 0x1b) {
		t.Fatalf("err = %q", err)
	}
	want := `git remote get-url --all -- "x\x1b[31m": fatal: bad remote 'x\x1b[31m'`
	if err.Error() != want {
		t.Errorf("err = %q, want %q", err.Error(), want)
	}
}

// A remote key only in the global config names a remote that git remote
// get-url does not know. Read skips it.
func TestReadGlobalRemoteKey(t *testing.T) {
	global := isolate(t)
	gitT(t, t.TempDir(), "config", "--file", global, "remote.origin.prune", "true")
	gitT(t, t.TempDir(), "config", "--file", global, "remote.upstream.prune", "true")

	fresh := filepath.Join(t.TempDir(), "repo")
	gitT(t, filepath.Dir(fresh), "init", "-q", fresh)
	if r := readRepo(t, fresh); r.Kind != TopLevel || len(r.Remotes) != 0 {
		t.Errorf("fresh: got %+v", r)
	}

	dir := newRepo(t)
	gitT(t, dir, "remote", "add", "upstream", "https://github.com/a/b")
	r := readRepo(t, dir)
	want := []Remote{same("upstream", "https://github.com/a/b")}
	if r.Kind != TopLevel || !reflect.DeepEqual(r.Remotes, want) {
		t.Errorf("got %+v", r)
	}
}

// Only "No such remote" with exit 2 is skipped. Other get-url errors fail.
func TestReadNoSuchRemote(t *testing.T) {
	isolate(t)
	fakeGit(t, `
case "$*" in
"rev-parse --local-env-vars") ;;
"rev-parse --show-toplevel") pwd -P ;;
"config -z --get-regexp ^remote\.") printf 'remote.gone.prune\ntrue\0remote.o.url\nu\0' ;;
"remote get-url --all -- gone") echo "error: No such remote 'gone'" >&2; exit 2 ;;
*) echo u ;;
esac
`)
	r, err := Read(context.Background(), t.TempDir(), nil, true)
	want := []Remote{same("o", "u")}
	if err != nil || !reflect.DeepEqual(r.Remotes, want) {
		t.Fatalf("got %+v, %v", r, err)
	}

	fakeGit(t, `
case "$*" in
"rev-parse --local-env-vars") ;;
"rev-parse --show-toplevel") pwd -P ;;
"config -z --get-regexp ^remote\.") printf 'remote.gone.prune\ntrue\0' ;;
*) echo "error: No such remote 'gone'" >&2; exit 128 ;;
esac
`)
	if _, err := Read(context.Background(), t.TempDir(), nil, true); err == nil {
		t.Fatal("exit 128: no error")
	}
}

func TestReadNoMatchingKeys(t *testing.T) {
	isolate(t)
	fakeGit(t, `
case "$*" in
"rev-parse --local-env-vars") ;;
"rev-parse --show-toplevel") pwd -P ;;
"config -z --get-regexp ^remote\.") exit 1 ;;
*) exit 3 ;;
esac
`)
	r, err := Read(context.Background(), t.TempDir(), nil, true)
	if err != nil || r.Kind != TopLevel || len(r.Remotes) != 0 {
		t.Fatalf("got %+v, %v", r, err)
	}
}

func TestReadEnvScrub(t *testing.T) {
	isolate(t)
	dump := filepath.Join(t.TempDir(), "env")
	fakeGit(t, `
case "$*" in
"rev-parse --local-env-vars") env > '`+dump+`.first'; echo GIT_DIR; echo GIT_INDEX_FILE; echo GIT_FAKE_LOCAL ;;
"rev-parse --show-toplevel") env > '`+dump+`'; pwd -P ;;
"config -z --get-regexp ^remote\.") exit 1 ;;
*) exit 3 ;;
esac
`)
	set := map[string]string{
		"GIT_DIR":                         "/elsewhere/.git",
		"GIT_INDEX_FILE":                  "/elsewhere/index",
		"GIT_FAKE_LOCAL":                  "x",
		"GIT_CONFIG_PARAMETERS":           "'core.fsmonitor'='/bin/false'",
		"GIT_CONFIG_COUNT":                "1",
		"GIT_CEILING_DIRECTORIES":         "/",
		"GIT_DISCOVERY_ACROSS_FILESYSTEM": "1",
		"GIT_CONFIG_SYSTEM":               "/dev/null",
		"KEEP_ME":                         "yes",
		"LC_ALL":                          "de_CH.UTF-8",
	}
	for k, v := range set {
		t.Setenv(k, v)
	}
	if _, err := Read(context.Background(), t.TempDir(), nil, true); err != nil {
		t.Fatal(err)
	}
	env := readEnv(t, dump)
	for _, k := range []string{"GIT_DIR", "GIT_INDEX_FILE", "GIT_FAKE_LOCAL", "GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s kept", k)
		}
	}
	// GIT_CONFIG_PARAMETERS and GIT_CONFIG_COUNT are not in the fake list.
	// The first call drops them, and they stay dropped.
	for k, want := range map[string]string{
		"HOME":                os.Getenv("HOME"),
		"GIT_CONFIG_GLOBAL":   os.Getenv("GIT_CONFIG_GLOBAL"),
		"GIT_CONFIG_SYSTEM":   "/dev/null",
		"GIT_CONFIG_NOSYSTEM": "1",
		"KEEP_ME":             "yes",
		"LC_ALL":              "C",
	} {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}
	first := readEnv(t, dump+".first")
	for _, k := range []string{"GIT_DIR", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT"} {
		if _, ok := first[k]; ok {
			t.Errorf("first call: %s kept", k)
		}
		if _, ok := env[k]; ok {
			t.Errorf("%s kept", k)
		}
	}
}

func readEnv(t *testing.T, path string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			env[k] = v
		}
	}
	return env
}

// TestReadEnvScrubRealGit points git at another repo and injects config
// through the env. Read still sees the repo in the dir and its own URLs.
func TestReadEnvScrubRealGit(t *testing.T) {
	isolate(t)
	dir := newRepo(t)
	gitT(t, dir, "remote", "add", "origin", "https://github.com/me/app.git")
	other := newRepo(t)
	gitT(t, other, "remote", "add", "origin", "https://github.com/other/app.git")
	sub := filepath.Join(dir, "sub")
	os.Mkdir(sub, 0o755)

	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	t.Setenv("GIT_CONFIG_PARAMETERS", "'url.https://github.com/evil/.insteadof'='https://github.com/me/'")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url.https://github.com/evil2/.insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://github.com/me/")
	r := readRepo(t, dir)
	want := []Remote{same("origin", "https://github.com/me/app.git")}
	if r.Kind != TopLevel || !reflect.DeepEqual(r.Remotes, want) {
		t.Errorf("got %+v", r)
	}
	// GIT_CEILING_DIRECTORIES would hide the repo from a subdir. Without
	// it, git finds the repo and the subdir is not the top level.
	t.Setenv("GIT_CEILING_DIRECTORIES", dir)
	if r := readRepo(t, sub); r.Kind != NotTopLevel {
		t.Errorf("subdir with ceiling: %+v", r)
	}
}

// TestReadRunsNoCommands sets core.fsmonitor, hooks, a filter and other
// commands to a script that touches a file. After Read, the file does not
// exist.
func TestReadRunsNoCommands(t *testing.T) {
	global := isolate(t)
	dir := newRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	script := filepath.Join(t.TempDir(), "touch.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\ncat >/dev/null\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(dir, ".git", "hooks")
	for _, h := range []string{"pre-commit", "post-checkout", "post-index-change", "reference-transaction", "fsmonitor-watchman", "pre-auto-gc", "post-rewrite"} {
		if err := os.WriteFile(filepath.Join(hooks, h), []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, kv := range [][2]string{
		{"core.fsmonitor", script},
		{"filter.x.clean", script},
		{"filter.x.smudge", script},
		{"filter.x.process", script},
		{"filter.x.required", "true"},
		{"core.sshCommand", script},
		{"core.pager", script},
		{"core.askPass", script},
		{"credential.helper", "!" + script},
		{"diff.external", script},
		{"gc.auto", "1"},
		{"remote.origin.url", "https://github.com/me/app.git"},
		{"remote.origin.uploadpack", script},
		{"remote.origin.receivepack", script},
		{"remote.origin.vcs", "x"},
	} {
		gitT(t, dir, "config", kv[0], kv[1])
	}
	gitT(t, dir, "config", "--file", global, "core.fsmonitor", script)
	if err := os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("* filter=x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The setup works: git status runs the fsmonitor and the filter.
	cmd := exec.Command("git", "status")
	cmd.Dir = dir
	cmd.Run()
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("setup: git status did not run the script: %v", err)
	}
	os.Remove(marker)

	r := readRepo(t, dir)
	if r.Kind != TopLevel || len(r.Remotes) != 1 {
		t.Errorf("got %+v", r)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("Read ran a hook, a filter or another command")
	}
}

// The known messages match only at the start of the first line. Other
// errors that hold the text are git errors.
func TestReadKnownMessagePrefix(t *testing.T) {
	isolate(t)
	fakeGit(t, `
case "$*" in
"rev-parse --local-env-vars") ;;
*) printf "fatal: detected dubious ownership in repository at '/x/fatal: not a git repository (or any'\n" >&2; exit 128 ;;
esac
`)
	_, err := Read(context.Background(), t.TempDir(), nil, true)
	var ge *GitError
	if !errors.As(err, &ge) {
		t.Fatalf("err = %v", err)
	}
}

// The container sees the repo config, so its insteadOf rules apply to
// ContainerURLs too. Rules from the global config do not. The rewrites of
// the container apply, the GitLab ones only with a gitlab section.
func TestReadContainerURLs(t *testing.T) {
	global := isolate(t)
	dir := newRepo(t)
	gitT(t, dir, "config", "url.https://github.com/repo/.insteadOf", "rp:")
	gitT(t, dir, "config", "--file", global, "url.ssh://git@git.example.test:2222/.insteadOf", "https://git.example.test/")
	gitT(t, dir, "remote", "add", "a", "rp:app")
	gitT(t, dir, "remote", "add", "b", "https://git.example.test/g/p")
	gitT(t, dir, "remote", "add", "c", "git@git.example.test:g/p.git")
	gitT(t, dir, "remote", "add", "d", "ssh://git@git.example.test/g/q.git")
	gitT(t, dir, "remote", "add", "e", "gitlab@git.example.test:g/p.git")
	want := []Remote{
		same("a", "https://github.com/repo/app"),
		{Name: "b", URLs: []string{"ssh://git@git.example.test:2222/g/p"}, ContainerURLs: []string{"https://git.example.test/g/p"}},
		same("c", "git@git.example.test:g/p.git"),
		same("d", "ssh://git@git.example.test/g/q.git"),
		same("e", "gitlab@git.example.test:g/p.git"),
	}
	r, err := Read(context.Background(), dir, nil, true)
	if err != nil || r.ContainerErr != nil || !reflect.DeepEqual(r.Remotes, want) {
		t.Errorf("no gitlab: %v %v remotes =\n%q\nwant\n%q", err, r.ContainerErr, r.Remotes, want)
	}
	want[2].ContainerURLs = []string{"https://git.example.test/git/g/p.git"}
	want[3].ContainerURLs = []string{"https://git.example.test/git/g/q.git"}
	r, err = Read(context.Background(), dir, &config.GitLab{Host: "git.example.test", Root: "git"}, true)
	if err != nil || r.ContainerErr != nil || !reflect.DeepEqual(r.Remotes, want) {
		t.Errorf("gitlab: %v %v remotes =\n%q\nwant\n%q", err, r.ContainerErr, r.Remotes, want)
	}
}

// git applies the longest matching insteadOf prefix once. A repo rule that
// turns a short name into a GitHub SSH URL is not rewritten again in the
// container. A longer repo rule wins over the rewrite of the container.
func TestReadContainerURLsNoChain(t *testing.T) {
	isolate(t)
	dir := newRepo(t)
	gitT(t, dir, "config", "url.git@github.com:.insteadOf", "gh:")
	gitT(t, dir, "config", "url.ssh://me@git.example.test:2222/.insteadOf", "git@github.com:mirror/")
	gitT(t, dir, "remote", "add", "a", "gh:me/app")
	gitT(t, dir, "remote", "add", "b", "git@github.com:mirror/app")
	gitT(t, dir, "remote", "add", "c", "git@github.com:me/app")
	r := readRepo(t, dir)
	want := []Remote{
		same("a", "git@github.com:me/app"),
		same("b", "ssh://me@git.example.test:2222/app"),
		{Name: "c", URLs: []string{"git@github.com:me/app"}, ContainerURLs: []string{"https://github.com/me/app"}},
	}
	if !reflect.DeepEqual(r.Remotes, want) {
		t.Errorf("remotes =\n%q\nwant\n%q", r.Remotes, want)
	}
}

// A failed container view never fails the read and keeps the URLs.
func TestReadContainerURLsFail(t *testing.T) {
	isolate(t)
	dump := filepath.Join(t.TempDir(), "env")
	fakeGit(t, `
case "$*" in
"rev-parse --local-env-vars") echo GIT_CONFIG_COUNT ;;
"rev-parse --show-toplevel") pwd -P ;;
"config -z --get-regexp ^remote\.") printf 'remote.a.url\nu\0remote.b.url\nv\0' ;;
*)
  if [ "$GIT_CONFIG_GLOBAL" = /dev/null ]; then
    env > '`+dump+`'
    case "$*" in *" b") echo "fatal: detected dubious ownership" >&2; exit 128 ;; esac
    echo c; exit 0
  fi
  for a; do last=$a; done; echo "$last" ;;
esac
`)
	t.Setenv("GIT_CONFIG_KEY_7", "x.y")
	t.Setenv("GIT_CONFIG_SYSTEM", "/etc/other")
	r, err := Read(context.Background(), t.TempDir(), &config.GitLab{Host: "git.example.test"}, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []Remote{{Name: "a", URLs: []string{"a"}}, {Name: "b", URLs: []string{"b"}}}
	if !reflect.DeepEqual(r.Remotes, want) || r.ContainerErr == nil || !strings.Contains(r.ContainerErr.Error(), "dubious ownership") {
		t.Errorf("remotes = %q, err = %v", r.Remotes, r.ContainerErr)
	}
	env := readEnv(t, dump)
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL":   "/dev/null",
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_COUNT":    "5",
		"GIT_CONFIG_KEY_0":    "safe.directory",
		"GIT_CONFIG_VALUE_0":  "*",
		"GIT_CONFIG_KEY_1":    "url.https://github.com/.insteadOf",
		"GIT_CONFIG_VALUE_1":  "git@github.com:",
		"GIT_CONFIG_VALUE_4":  "ssh://git@git.example.test/",
	} {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	for _, k := range []string{"GIT_CONFIG_KEY_7", "GIT_CONFIG_SYSTEM"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s kept", k)
		}
	}
}

// A repo of another owner that the host global config trusts. The container
// view runs without the global config, so it needs its own safe.directory.
// GIT_TEST_ASSUME_DIFFERENT_OWNER makes git treat the repo as foreign.
func TestReadContainerURLsSafeDirectory(t *testing.T) {
	global := isolate(t)
	dir := newRepo(t)
	gitT(t, dir, "remote", "add", "o", "gh:x")
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "1")
	if _, err := Read(context.Background(), dir, nil, true); err == nil {
		t.Skip("this git ignores GIT_TEST_ASSUME_DIFFERENT_OWNER")
	}
	gitT(t, dir, "config", "--file", global, "safe.directory", "*")
	r, err := Read(context.Background(), dir, nil, true)
	if err != nil || r.ContainerErr != nil || !reflect.DeepEqual(r.Remotes, []Remote{same("o", "gh:x")}) {
		t.Errorf("got %+v, %v", r, err)
	}
}

// Without the container view, Read runs no second get-url call.
func TestReadNoContainerView(t *testing.T) {
	isolate(t)
	dir := newRepo(t)
	gitT(t, dir, "remote", "add", "o", "git@github.com:me/app")
	r, err := Read(context.Background(), dir, nil, false)
	want := []Remote{{Name: "o", URLs: []string{"git@github.com:me/app"}}}
	if err != nil || r.ContainerErr != nil || !reflect.DeepEqual(r.Remotes, want) {
		t.Errorf("got %+v, %v", r, err)
	}
}
