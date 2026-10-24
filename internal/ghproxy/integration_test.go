//go:build integration

package ghproxy

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/ghproxy/fakegithub"
)

// Runs real git, gh and curl on the host through the proxy against a fake
// GitHub on 127.0.0.1. Nothing reaches the real GitHub and no real token is
// read.

type fakeProxy struct {
	p     *Proxy
	caPEM string
	log   *syncBuffer
	gh    *fakegithub.Server
}

func startFake(t *testing.T) *fakeProxy {
	t.Helper()
	gh := fakegithub.New(t)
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
	cfg := Config{CA: c, Token: fakegithub.Token, Log: lg}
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
	if !strings.Contains(out, "git push is not allowed") {
		t.Errorf("proxy message not shown by git")
	}
	if !strings.Contains(r.log.String(), "deny GET github.com /fake-owner/fake-repo.git/info/refs rule=git-receive-pack") {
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
