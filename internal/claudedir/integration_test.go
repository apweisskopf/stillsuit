//go:build integration

package claudedir

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/container"
	"stillsuit/internal/image"
	"stillsuit/internal/session"
)

// TestClaudeStartsWithoutPrompts starts the Claude Code TUI through
// container.Run with the internal/image image and the mounts from Prepare. It checks
// that there is no welcome screen, no auto mode intro, no trust dialog, and
// that auto mode is on. This is the run path that ships: the same podman
// args, the same user and volume home, the same image.
//
// Needs podman and a real token from `claude setup-token` in
// STILLSUIT_TEST_CLAUDE_TOKEN. Set STILLSUIT_TEST_DUMP=1 to print the
// screen output.
func TestClaudeStartsWithoutPrompts(t *testing.T) {
	token := os.Getenv("STILLSUIT_TEST_CLAUDE_TOKEN")
	if token == "" {
		t.Skip("STILLSUIT_TEST_CLAUDE_TOKEN not set")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman not found")
	}
	h := setup(t)
	tag := ensureImage(t)

	env := map[string]string{
		"TERM":                    "xterm-256color",
		"CLAUDE_CODE_OAUTH_TOKEN": token,
	}
	for k, v := range h.c.Env {
		env[k] = v
	}
	name := container.NewName()
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", name).Run() })
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	// script gives claude a terminal. timeout ends the TUI.
	code, runErr := container.Run(ctx, container.Spec{
		Image:   tag,
		Workdir: h.s.ProjectPath,
		HomeDir: h.home,
		Name:    name,
		Command: []string{"timeout", "-s", "INT", "25", "script", "-q", "-e", "-c", "claude", "/dev/null"},
		Contribution: session.Contribution{
			Mounts: h.c.Mounts,
			Env:    env,
		},
		Stdin:  strings.NewReader(""),
		Stdout: &out,
		Stderr: &out,
	})
	if runErr != nil {
		t.Fatalf("container.Run: %v (exit %d)", runErr, code)
	}
	screen := stripANSI(out.String())
	if os.Getenv("STILLSUIT_TEST_DUMP") != "" {
		t.Logf("screen:\n%s", screen)
	}
	lower := strings.ToLower(screen)

	for _, bad := range []string{"welcome to claude code", "choose the text style", "auto mode lets claude", "trust this folder", "do you trust", "invalid bearer", "authentication rejected"} {
		if strings.Contains(lower, bad) {
			t.Errorf("screen contains %q", bad)
		}
	}
	if !strings.Contains(lower, "auto mode") {
		t.Errorf("screen does not show auto mode")
	}
}

// testHome is a fake home with a project and the result of Prepare.
type testHome struct {
	home string
	s    *session.Session
	c    session.Contribution
}

// setup creates a fake home under the real home, so podman machine on
// macOS can mount it and the real ~/.claude stays untouched.
func setup(t *testing.T) *testHome {
	t.Helper()
	realHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(realHome, ".local", "state", "stillsuit")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	home, err := os.MkdirTemp(base, "claudedir-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	claudeDir := filepath.Join(home, ".claude")
	proj := filepath.Join(home, "proj.dir")
	memDir := filepath.Join(claudeDir, "projects", ProjectDirName(proj), "memory")
	for _, d := range []string{proj, memDir, filepath.Join(claudeDir, "projects", "-other-project")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// On NFS the memory/ mount needs go+x on the project dir. stillsuit
	// refuses to start without it, so do what its error message says.
	if onNFS, err := IsNFS(claudeDir); err != nil {
		t.Fatal(err)
	} else if onNFS {
		if err := os.Chmod(filepath.Dir(memDir), 0o711); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		// A status line script under ~/.claude stays. A hook that calls a
		// host tool is removed from the settings copy.
		filepath.Join(claudeDir, "settings.json"):                   `{"model":"opus","statusLine":{"type":"command","command":"$HOME/.claude/status.sh"},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"no-such-host-tool"}]}]}}`,
		filepath.Join(claudeDir, "status.sh"):                       "#!/bin/sh\necho status-ok\n",
		filepath.Join(memDir, "MEMORY.md"):                          "host memory\n",
		filepath.Join(claudeDir, "projects", "-other-project", "x"): "other\n",
	}
	for p, content := range files {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	s, err := session.New(proj, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	c, err := Prepare(context.Background(), s, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &testHome{home: home, s: s, c: c}
}

// podmanArgs returns the `podman run` args up to the image name.
func (h *testHome) podmanArgs() []string {
	args := []string{"run", "--rm", "--userns=keep-id",
		"--mount", "type=tmpfs,destination=" + h.home + ",tmpfs-mode=1777",
		"-e", "HOME=" + h.home, "-e", "TERM=xterm-256color",
		"-e", "CLAUDE_CODE_OAUTH_TOKEN",
		"-v", h.s.ProjectPath + ":" + h.s.ProjectPath,
		"-w", h.s.ProjectPath,
	}
	for k, v := range h.c.Env {
		args = append(args, "-e", k+"="+v)
	}
	for _, m := range h.c.Mounts {
		opt := ""
		if m.ReadOnly {
			opt = ":ro"
		}
		args = append(args, "-v", m.Host+":"+m.Container+opt)
	}
	return args
}

// TestMountsInContainer checks what the container can see and write. It
// needs podman but no token.
func TestMountsInContainer(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman not found")
	}
	h := setup(t)
	tag := ensureImage(t)
	claudeDir := filepath.Join(h.home, ".claude")
	projDir := filepath.Join(claudeDir, "projects", ProjectDirName(h.s.ProjectPath))
	script := `set -u
fail() { echo "FAIL: $*"; }
test -e "$P/memory/MEMORY.md" && fail "host memory visible"
test -e "$C/projects/-other-project" && fail "other project visible"
echo '{"model":"x"}' > "$C/settings.json.tmp" && mv "$C/settings.json.tmp" "$C/settings.json" || fail "rename over settings.json fails"
grep -q status.sh "$C/settings.json" && fail "settings.json copy not replaced"
touch "$C/status.sh" 2>/dev/null && fail "status.sh writable"
test "$(sh "$C/status.sh")" = status-ok || fail "status.sh not runnable"
grep -q defaultMode /etc/claude-code/managed-settings.json || fail "managed settings not readable"
echo t > "$P/t.jsonl" || fail "project dir not writable"
echo m > "$P/memory/m.md" || fail "memory dir not writable"
echo s > "$C/state.json" || fail "claude dir not writable"
echo '{}' > "$HOME/.claude.json.tmp" && mv "$HOME/.claude.json.tmp" "$HOME/.claude.json" 2>/dev/null || echo "NOTE: rename over .claude.json fails"
echo done
`
	args := append(h.podmanArgs(), "-e", "C="+claudeDir, "-e", "P="+projDir, tag, "sh", "-c", script)
	out, err := exec.Command("podman", args...).CombinedOutput()
	t.Logf("container output:\n%s", out)
	if err != nil {
		t.Fatalf("podman run: %v", err)
	}
	if strings.Contains(string(out), "FAIL") || !strings.Contains(string(out), "done") {
		t.Error("container checks failed")
	}
	if b, _ := os.ReadFile(filepath.Join(claudeDir, "settings.json")); !strings.Contains(string(b), "status.sh") {
		t.Errorf("host settings.json changed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(projDir, "t.jsonl")); err != nil {
		t.Errorf("transcript write not on host: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projDir, "memory", "m.md")); err == nil {
		t.Error("memory write reached the host")
	}
	if b, _ := os.ReadFile(filepath.Join(projDir, "memory", "MEMORY.md")); string(b) != "host memory\n" {
		t.Errorf("host memory changed: %q", b)
	}
}

var (
	imageOnce  sync.Once
	imageTag   string
	imageErr   error
	imageCADir string
)

// TestMain removes the shared test image and its CA after the tests.
func TestMain(m *testing.M) {
	code := m.Run()
	if imageTag != "" {
		exec.Command("podman", "rmi", "-f", imageTag).Run()
	}
	if imageCADir != "" {
		os.RemoveAll(imageCADir)
	}
	os.Exit(code)
}

// ensureImage builds the internal/image image as a real run does, with the
// proxy CA from the host config. It builds once and the tests share the
// image.
func ensureImage(t *testing.T) string {
	t.Helper()
	imageOnce.Do(func() {
		imageCADir, imageErr = os.MkdirTemp("", "claudedir-test-ca-")
		if imageErr != nil {
			return
		}
		var c *ca.CA
		c, imageErr = ca.LoadOrCreate(filepath.Join(imageCADir, "ca"))
		if imageErr != nil {
			return
		}
		var proxyCA []byte
		_, proxyCA, imageErr = image.HostProxyCA()
		if imageErr != nil {
			return
		}
		var buildOut bytes.Buffer
		imageTag, imageErr = image.Ensure(context.Background(), image.Options{CACertPEM: c.CertPEM(), ProxyCAPEM: proxyCA, Out: &buildOut})
		if imageErr != nil {
			imageErr = fmt.Errorf("%w\n%s", imageErr, buildOut.String())
		}
	})
	if imageErr != nil {
		t.Fatalf("image: %v", imageErr)
	}
	return imageTag
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[()][A-Za-z0-9]|\x1b[=>78]`)

func stripANSI(s string) string {
	return ansi.ReplaceAllString(s, " ")
}
