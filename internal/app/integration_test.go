//go:build integration

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"stillsuit/internal/claudedir"
	"stillsuit/internal/ghproxy"
	"stillsuit/internal/ghproxy/fakegithub"
	"stillsuit/internal/image"
	"stillsuit/internal/session"
)

// TestSessionIntegration runs the whole chain with a shell command in place
// of claude. It needs podman and network for the image build. It builds the
// image. No real Claude token is used. GitHub is a fake on the host, with a
// fake token. Nothing reaches the real GitHub.
func TestSessionIntegration(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	fake := fakegithub.New(t)

	// podman machine shares the home dir, not /tmp.
	base := filepath.Join(home, ".cache", "stillsuit-test")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	proj, err := os.MkdirTemp(base, "app-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(proj) })
	resolved, err := filepath.EvalSymlinks(proj)
	if err != nil {
		t.Fatal(err)
	}
	// Prepare creates the transcript dir for the project in the real
	// ~/.claude. Remove it again.
	t.Cleanup(func() {
		os.RemoveAll(filepath.Join(home, ".claude", "projects", claudedir.ProjectDirName(resolved)))
	})

	// Temp config dir with a fake Claude token in the claudetoken format.
	cfgDir := t.TempDir()
	const fakeClaudeToken = "sk-ant-oat01-fake-token-for-the-app-test"
	tokenFile, _ := json.Marshal(map[string]any{
		"token":   fakeClaudeToken,
		"created": time.Now().UTC().Format(time.RFC3339),
	})
	if err := os.WriteFile(filepath.Join(cfgDir, "claude-token"), tokenFile, 0o600); err != nil {
		t.Fatal(err)
	}

	// Wrap steps to learn what the run created.
	st := realSteps()
	// The real preflight asks gh for its login and the real container
	// sweep touches the developer's containers. Neither belongs in this test.
	st.preflight = func(context.Context, Options) error { return nil }
	st.sweepContainers = func(string) ([]string, error) { return nil, nil }
	var logPath, sessionDir, name, proxyURL string
	var imageTag string
	openLogReal := st.openLog
	st.openLog = func(h string) (io.WriteCloser, string, error) {
		f, p, err := openLogReal(h)
		logPath = p
		return f, p, err
	}
	newSessionReal := st.newSession
	st.newSession = func(p, h string, l io.Writer) (*session.Session, error) {
		s, err := newSessionReal(p, h, l)
		if s != nil {
			sessionDir = s.Dir
		}
		return s, err
	}
	ensureReal := st.ensureImage
	st.ensureImage = func(ctx context.Context, o image.Options) (string, error) {
		tag, err := ensureReal(ctx, o)
		imageTag = tag
		return tag, err
	}
	st.ghToken = func(context.Context) (string, error) { return fakegithub.Token, nil }
	startProxyReal := st.startProxy
	st.startProxy = func(ctx context.Context, c ghproxy.Config) (proxy, error) {
		ghproxy.UseTestUpstream(&c, fake.Addr, fake.Roots)
		p, err := startProxyReal(ctx, c)
		if p != nil {
			proxyURL = p.Contribution().Env[session.EnvGitHubProxy]
		}
		return p, err
	}
	newNameReal := st.newName
	st.newName = func() string { name = newNameReal(); return name }
	t.Cleanup(func() {
		if name != "" {
			exec.Command("podman", "rm", "-f", "--ignore", name).Run()
		}
		if imageTag != "" {
			exec.Command("podman", "rmi", "-f", imageTag).Run()
		}
	})

	script := `
echo "== lsremote"
git ls-remote ` + fakegithub.RepoURL + ` HEAD && echo LSREMOTE_OK
echo "== gh"
echo "login=$(gh api user --jq .login)"
echo "== push"
mkdir -p "$HOME/pushtest" && cd "$HOME/pushtest" && git init -q . &&
  git -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m t &&
  git push ` + fakegithub.RepoURL + ` HEAD:refs/heads/t 2>&1
echo "push_exit=$?"
cd "$OLDPWD"
echo "== env"
env | grep -E '^(GH_TOKEN|GITHUB_TOKEN)=' | sed 's/=.*/=<set>/'
echo "gh_token_dummy=$(env | grep -c '^GH_TOKEN=')"
if [ -e "$HOME/.claude/settings.json" ]; then
  if echo '{}' > "$HOME/.claude/settings.json.tmp" && mv "$HOME/.claude/settings.json.tmp" "$HOME/.claude/settings.json"; then echo settings_replaced=yes; else echo settings_replaced=no; fi
else
  echo settings_absent
fi
[ -e "$HOME/.claude.json" ] && echo claudejson_exists
[ -n "$CLAUDE_CODE_OAUTH_TOKEN" ] && echo oauth_token_set
touch "$PWD/created-in-container" && echo project_write_ok
`
	hostSettings := filepath.Join(home, ".claude", "settings.json")
	settingsBefore, settingsErr := os.ReadFile(hostSettings)
	var stdout, stderr bytes.Buffer
	code, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir:  cfgDir,
		Home:       home,
		ProjectDir: proj,
		ClaudeArgs: []string{script},
		Stdin:      strings.NewReader(""),
		Stdout:     &stdout,
		Stderr:     &stderr,
		command:    []string{"sh", "-c"},
	})
	out := stdout.String()
	t.Logf("stdout:\n%s", out)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v\nstderr:\n%s", code, err, tail(stderr.String()))
	}

	for _, want := range []string{
		"LSREMOTE_OK", fake.Head + "\tHEAD", "login=" + fakegithub.Login, "claudejson_exists",
		"oauth_token_set", "project_write_ok",
		"denied by GitHub proxy", "push_exit=128",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	if strings.Contains(out, "push_exit=0") {
		t.Error("git push worked")
	}
	if !strings.Contains(out, "403") {
		t.Error("push output has no 403")
	}
	if strings.Contains(out, "GITHUB_TOKEN=") {
		t.Error("GITHUB_TOKEN is set")
	}
	if strings.Contains(out, fakegithub.Token) {
		t.Error("GitHub token in the output")
	}
	// The container gets a copy of settings.json. Replacing it by rename
	// works and never reaches the host file.
	if settingsErr == nil {
		if !strings.Contains(out, "settings_replaced=yes") {
			t.Error("settings.json cannot be replaced in the container")
		}
		if after, _ := os.ReadFile(hostSettings); !bytes.Equal(after, settingsBefore) {
			t.Error("host settings.json changed")
		}
	}

	// The file from the container belongs to the developer.
	st2, err := os.Stat(filepath.Join(proj, "created-in-container"))
	if err != nil {
		t.Fatalf("file not created: %v", err)
	}
	if uid := st2.Sys().(*syscall.Stat_t).Uid; int(uid) != os.Getuid() {
		t.Errorf("file owner uid = %d, want %d", uid, os.Getuid())
	}

	// After the run.
	if name == "" {
		t.Fatal("no container name")
	}
	if err := exec.Command("podman", "container", "exists", name).Run(); err == nil {
		t.Error("container still exists")
	}
	u, err := url.Parse(proxyURL)
	if err != nil || u.Port() == "" {
		t.Fatalf("proxy URL %q: %v", proxyURL, err)
	}
	if c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", u.Port()), time.Second); err == nil {
		c.Close()
		t.Error("proxy port still open")
	}
	if _, err := os.Stat(sessionDir); !os.IsNotExist(err) {
		t.Errorf("session dir %s still exists", sessionDir)
	}
	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("log: %v", err)
	}
	t.Logf("log %s:\n%s", logPath, logData)
	for _, secret := range []string{fakegithub.Token, fakeClaudeToken, u.User.String()} {
		if strings.Contains(string(logData), secret) {
			t.Error("a secret is in the log")
		}
	}
	if len(logData) == 0 {
		t.Error("log is empty")
	}
	// The proxy logs to the session log. Every allowed request must have
	// reached the fake GitHub, and receive-pack never.
	fake.Verify(t, string(logData))
	if !strings.Contains(string(logData), "allow GET api.github.com /user") {
		t.Error("gh request did not go through the proxy")
	}
	os.Remove(logPath)
}

func tail(s string) string {
	if len(s) > 4000 {
		return s[len(s)-4000:]
	}
	return s
}
