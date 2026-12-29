//go:build integration

package ghproxy

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/ghproxy/fakegithub"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/testenv"
)

// Runs real git, gh and curl on the host through the proxy against a fake
// GitHub on 127.0.0.1. Nothing reaches the real GitHub and no real token is
// read.

// TestMain fails the package before any test runs when it runs inside a
// stillsuit session. It fails rather than skips, so nobody thinks the tests
// ran.
func TestMain(m *testing.M) {
	testenv.ClearGit()
	if err := sessionGuard(os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

type fakeProxy struct {
	p     *Proxy
	caPEM string
	log   *syncBuffer
	gh    *fakegithub.Server
}

// readFake gives read on the fake repo, writeFake gives write.
var (
	readFake  = rules.Config{HasSection: true, Rules: []rules.Rule{{Match: fakegithub.Repo, Permission: rules.PermRead}}}
	writeFake = rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "fake-owner/*", Permission: rules.PermWrite}}}
)

// startFake starts a fake GitHub and the proxy with read rules.
func startFake(t *testing.T) *fakeProxy {
	t.Helper()
	return startFakeWith(t, fakegithub.New(t), readFake)
}

// startFakeWrite starts a fake GitHub in write mode and the proxy with
// write rules.
func startFakeWrite(t *testing.T) *fakeProxy {
	t.Helper()
	return startFakeWith(t, fakegithub.NewWrite(t), writeFake)
}

func startFakeWith(t *testing.T, gh *fakegithub.Server, rc rules.Config) *fakeProxy {
	t.Helper()
	dir := t.TempDir()
	c, err := ca.LoadOrCreate(filepath.Join(dir, "ca"))
	if err != nil {
		t.Fatal(err)
	}
	caPEM := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(caPEM, c.CertPEM(), 0o644); err != nil {
		t.Fatal(err)
	}
	lg := &syncBuffer{}
	cfg := Config{CA: c, Token: fakegithub.Token, Log: lg, Rules: rc}
	UseTestUpstream(&cfg, gh.Addr, gh.Roots)
	p, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Close()
		t.Logf("proxy log:\n%s", lg.String())
		if strings.Contains(lg.String(), fakegithub.Token) {
			t.Error("token in proxy log")
		}
		gh.Verify(t, lg.String())
	})
	return &fakeProxy{p: p, caPEM: caPEM, log: lg, gh: gh}
}

// cleanEnv is the host env without GitHub credentials or git config.
func cleanEnv(t *testing.T, extra ...string) []string {
	home := t.TempDir()
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN",
			"HOME", "XDG_CONFIG_HOME", "GH_CONFIG_DIR", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY",
			"ALL_PROXY", "SSL_CERT_FILE", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM", "GIT_ASKPASS", "SSH_ASKPASS":
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"GH_CONFIG_DIR="+filepath.Join(home, ".config", "gh"),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GH_TOKEN=dummy-not-a-token",
		"GH_PROMPT_DISABLED=1",
		"GH_NO_UPDATE_NOTIFIER=1",
	)
	return append(env, extra...)
}

func run(t *testing.T, env []string, dir string, name string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func (r *fakeProxy) gitArgs(args ...string) []string {
	return append([]string{
		"-c", "http.https://github.com/.proxy=" + r.p.localURL(),
		"-c", "http.sslCAInfo=" + r.caPEM,
		"-c", "credential.helper=",
	}, args...)
}

func TestIntegrationGitLsRemote(t *testing.T) {
	r := startFake(t)
	out, err := run(t, cleanEnv(t), t.TempDir(), "git", r.gitArgs("ls-remote", fakegithub.RepoURL, "HEAD")...)
	if err != nil {
		t.Fatalf("git ls-remote: %v\n%s", err, out)
	}
	if !strings.Contains(out, r.gh.Head+"\tHEAD") {
		t.Errorf("output lacks the fake HEAD %s:\n%s", r.gh.Head, out)
	}
	if !strings.Contains(r.log.String(), "allow GET github.com /fake-owner/fake-repo.git/info/refs rule=git-upload-pack-refs") {
		t.Errorf("request not logged")
	}
}

func TestIntegrationGitClone(t *testing.T) {
	r := startFake(t)
	dir := t.TempDir()
	out, err := run(t, cleanEnv(t), dir, "git", r.gitArgs("clone", "-q", fakegithub.RepoURL, "repo")...)
	if err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	out, err = run(t, cleanEnv(t), filepath.Join(dir, "repo"), "git", "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(out) != r.gh.Head {
		t.Errorf("clone HEAD = %q, %v, want %s", out, err, r.gh.Head)
	}
	if !strings.Contains(r.log.String(), "allow POST github.com /fake-owner/fake-repo.git/git-upload-pack rule=git-upload-pack") {
		t.Errorf("upload-pack not logged")
	}
}

// Without a rule a public repo can be cloned, a private one cannot. git
// shows the deny text.
func TestIntegrationGitCloneNoRule(t *testing.T) {
	for _, public := range []bool{true, false} {
		gh := fakegithub.New(t)
		if public {
			gh.SetPublic()
		}
		r := startFakeWith(t, gh, rules.Config{})
		out, err := run(t, cleanEnv(t), t.TempDir(), "git", r.gitArgs("clone", "-q", fakegithub.RepoURL, "repo")...)
		if public && err != nil {
			t.Errorf("public: %v\n%s", err, out)
		}
		if !public && (err == nil || !strings.Contains(out, "no github section in the config, and GitHub refused it without a token")) {
			t.Errorf("private: %v\n%s", err, out)
		}
	}
}

func TestIntegrationGitPushDenied(t *testing.T) {
	r := startFake(t)
	env := cleanEnv(t, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := run(t, env, dir, "git", args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	out, err := run(t, env, dir, "git", r.gitArgs("push", fakegithub.RepoURL, "HEAD:refs/heads/pushed")...)
	if err == nil {
		t.Fatalf("push succeeded:\n%s", out)
	}
	t.Logf("git push output:\n%s", out)
	if !strings.Contains(out, "403") {
		t.Errorf("no 403 in output")
	}
	if !strings.Contains(out, "needs permission write, rule 1 ("+fakegithub.Repo+") grants read") {
		t.Errorf("proxy message not shown by git")
	}
	if !strings.Contains(r.log.String(), "deny GET github.com /fake-owner/fake-repo.git/info/refs rule=git-receive-pack need=write cfg=1") {
		t.Errorf("deny not logged")
	}
}

func TestIntegrationCurlAPIUser(t *testing.T) {
	// curl checks that the API token is injected, also on macOS where gh
	// cannot be pointed at the CA. The dummy header is replaced.
	r := startFake(t)
	out, err := run(t, cleanEnv(t), t.TempDir(), "curl", "-sS", "-f",
		"--proxy", r.p.localURL(), "--cacert", r.caPEM,
		"-H", "Authorization: token dummy-not-a-token",
		"https://api.github.com/user")
	if err != nil {
		t.Fatalf("curl: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"login":"`+fakegithub.Login+`"`) {
		t.Errorf("unexpected output:\n%s", out)
	}
}

func TestIntegrationCurlGraphQL(t *testing.T) {
	r := startFake(t)
	const body = `{"query":"query { viewer { login } }"}`
	out, err := run(t, cleanEnv(t), t.TempDir(), "curl", "-sS", "-f",
		"--proxy", r.p.localURL(), "--cacert", r.caPEM,
		"-H", "Authorization: token dummy-not-a-token",
		"-H", "Content-Type: application/json",
		"--data-binary", body,
		"https://api.github.com/graphql")
	if err != nil {
		t.Fatalf("curl: %v\n%s", err, out)
	}
	if !strings.Contains(out, fakegithub.Login) {
		t.Errorf("unexpected output:\n%s", out)
	}
	if got := r.gh.GraphQLBodies(); len(got) != 1 || got[0] != body {
		t.Errorf("GraphQL bodies at the fake GitHub = %q, want [%q]", got, body)
	}
}

func TestIntegrationGhAPIUser(t *testing.T) {
	r := startFake(t)
	env := cleanEnv(t, "HTTPS_PROXY="+r.p.localURL(), "SSL_CERT_FILE="+r.caPEM)
	out, err := run(t, env, t.TempDir(), "gh", "api", "user", "--jq", ".login")
	if err != nil {
		if runtime.GOOS == "darwin" && strings.Contains(out, "x509") {
			t.Skipf("gh on macOS ignores SSL_CERT_FILE and uses the keychain. Test gh trust in the container, see docs/testing.md.\n%s", out)
		}
		t.Fatalf("gh api user: %v\n%s", err, out)
	}
	if strings.TrimSpace(out) != fakegithub.Login {
		t.Errorf("login = %q, want %s", out, fakegithub.Login)
	}
}

// commitEnv is cleanEnv with a git identity.
func commitEnv(t *testing.T) []string {
	return cleanEnv(t, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
}

func mustRun(t *testing.T, env []string, dir string, name string, args ...string) string {
	t.Helper()
	out, err := run(t, env, dir, name, args...)
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return out
}

func TestIntegrationGitPushWrite(t *testing.T) {
	r := startFakeWrite(t)
	env := commitEnv(t)
	dir := t.TempDir()
	mustRun(t, env, dir, "git", "init", "-q")
	mustRun(t, env, dir, "git", "commit", "-q", "--allow-empty", "-m", "one")
	head := strings.TrimSpace(mustRun(t, env, dir, "git", "rev-parse", "HEAD"))

	// A new branch and a new tag land in the fake repo.
	mustRun(t, env, dir, "git", r.gitArgs("push", "-q", fakegithub.RepoURL, "HEAD:refs/heads/pushed")...)
	if got := r.gh.Ref(t, "refs/heads/pushed"); got != head {
		t.Errorf("pushed branch = %q, want %s", got, head)
	}
	mustRun(t, env, dir, "git", "tag", "v1")
	mustRun(t, env, dir, "git", r.gitArgs("push", "-q", fakegithub.RepoURL, "refs/tags/v1")...)
	if got := r.gh.Ref(t, "refs/tags/v1"); got != head {
		t.Errorf("pushed tag = %q, want %s", got, head)
	}

	// A delete and a tag move are denied. git shows only the status of a
	// denied POST, not the body. The log has the rule.
	out, err := run(t, env, dir, "git", r.gitArgs("push", fakegithub.RepoURL, ":refs/heads/pushed")...)
	if err == nil || !strings.Contains(out, "403") {
		t.Errorf("delete: err %v\n%s", err, out)
	}
	mustRun(t, env, dir, "git", "commit", "-q", "--allow-empty", "-m", "two")
	mustRun(t, env, dir, "git", "tag", "-f", "v1")
	out, err = run(t, env, dir, "git", r.gitArgs("push", "-f", fakegithub.RepoURL, "refs/tags/v1")...)
	if err == nil || !strings.Contains(out, "403") {
		t.Errorf("tag move: err %v\n%s", err, out)
	}
	if got := r.gh.Ref(t, "refs/heads/pushed"); got != head {
		t.Errorf("branch after denied delete = %q, want %s", got, head)
	}
	if got := r.gh.Ref(t, "refs/tags/v1"); got != head {
		t.Errorf("tag after denied move = %q, want %s", got, head)
	}
	lg := r.log.String()
	for _, want := range []string{
		"allow POST github.com /fake-owner/fake-repo.git/git-receive-pack rule=git-receive-pack cfg=1",
	} {
		if !strings.Contains(lg, want) {
			t.Errorf("log lacks %q", want)
		}
	}
	if n := strings.Count(lg, "deny POST github.com /fake-owner/fake-repo.git/git-receive-pack rule=never cfg=1"); n != 2 {
		t.Errorf("log has %d never denials, want 2", n)
	}
}

// curl runs curl through the proxy with a dummy token header.
func (r *fakeProxy) curl(t *testing.T, args ...string) string {
	t.Helper()
	base := []string{"-sS", "-f", "--proxy", r.p.localURL(), "--cacert", r.caPEM,
		"-H", "Authorization: token dummy-not-a-token"}
	return mustRun(t, cleanEnv(t), t.TempDir(), "curl", append(base, args...)...)
}

func TestIntegrationReleaseWrite(t *testing.T) {
	r := startFakeWrite(t)
	api := "https://api.github.com/repos/" + fakegithub.Repo
	out := r.curl(t, "-X", "POST", "-H", "Content-Type: application/json", "--data-binary", `{"tag_name":"v1"}`, api+"/releases")
	if !strings.Contains(out, "uploads.github.com/repos/"+fakegithub.Repo+"/releases/1/assets") {
		t.Errorf("create: %s", out)
	}
	r.curl(t, "-X", "PATCH", "-H", "Content-Type: application/json", "--data-binary", `{"draft":false}`, api+"/releases/1")
	r.curl(t, "-X", "POST", "-H", "Content-Type: application/json", "--data-binary", `{"tag_name":"v1"}`, api+"/releases/generate-notes")

	asset := filepath.Join(t.TempDir(), "asset.bin")
	data := bytes.Repeat([]byte("asset "), 200000)
	if err := os.WriteFile(asset, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out = r.curl(t, "-X", "POST", "-H", "Content-Type: application/octet-stream", "--data-binary", "@"+asset,
		"https://uploads.github.com/repos/"+fakegithub.Repo+"/releases/1/assets?name=asset.bin")
	if !strings.Contains(out, `"size":`+strconv.Itoa(len(data))) {
		t.Errorf("upload: %s", out)
	}
	if n := len(r.gh.Writes()); n != 4 {
		t.Errorf("fake saw %d writes, want 4", n)
	}
	if !strings.Contains(r.log.String(), "allow POST uploads.github.com /repos/"+fakegithub.Repo+"/releases/1/assets rule=rest-write-release-asset-upload cfg=1") {
		t.Errorf("upload not logged")
	}
}

func TestIntegrationMutationWrite(t *testing.T) {
	r := startFakeWrite(t)
	body := `{"query":"mutation($input: CreateIssueInput!) { createIssue(input: $input) { issue { url } } }",` +
		`"variables":{"input":{"repositoryId":"` + fakegithub.RepoNodeID + `","title":"t"}}}`
	r.curl(t, "-H", "Content-Type: application/json", "--data-binary", body, "https://api.github.com/graphql")
	r.curl(t, "-H", "Content-Type: application/json", "--data-binary", body, "https://api.github.com/graphql")

	got := r.gh.GraphQLBodies()
	// One lookup, cached for the second call, and two mutations.
	if len(got) != 3 || got[1] != body || got[2] != body {
		t.Errorf("GraphQL bodies at the fake GitHub = %q", got)
	}
	lg := r.log.String()
	for _, want := range []string{
		"lookup createIssue type=Repository id=" + fakegithub.RepoNodeID + " repo=" + fakegithub.Repo + "\n",
		"lookup createIssue type=Repository id=" + fakegithub.RepoNodeID + " repo=" + fakegithub.Repo + " cached\n",
		"allow POST api.github.com /graphql rule=graphql-mutation cfg=1",
	} {
		if !strings.Contains(lg, want) {
			t.Errorf("log lacks %q", want)
		}
	}

	// An unknown id is denied after the lookup.
	bad := strings.Replace(body, fakegithub.RepoNodeID, "R_unknown", 1)
	out, err := run(t, cleanEnv(t), t.TempDir(), "curl", "-sS", "--proxy", r.p.localURL(), "--cacert", r.caPEM,
		"-H", "Content-Type: application/json", "--data-binary", bad, "https://api.github.com/graphql")
	if err != nil || !strings.Contains(out, "could not tie the request to a repo: lookup failed") {
		t.Errorf("unknown id: %v\n%s", err, out)
	}
}
