package gitlab

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/config"
)

func TestMain(m *testing.M) {
	// No test may run the real glab.
	glabCmd = "/nonexistent/glab"
	os.Exit(m.Run())
}

// fakeGlab installs a glab script. It records its args, env, working dir
// and each run in dir.
func fakeGlab(t *testing.T, script string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	f := filepath.Join(dir, "glab")
	body := "#!/bin/sh\n" +
		`echo "$*" > "` + dir + `/args"` + "\n" +
		`env > "` + dir + `/env"` + "\n" +
		`pwd > "` + dir + `/pwd"` + "\n" +
		`echo run >> "` + dir + `/runs"` + "\n" +
		script + "\n"
	if err := os.WriteFile(f, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	old := glabCmd
	glabCmd = f
	t.Cleanup(func() { glabCmd = old })
	return dir
}

// glabRuns returns how often the fake glab in dir ran.
func glabRuns(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "runs"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "run")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHostToken(t *testing.T) {
	dir := fakeGlab(t, `echo glpat-fake-abc`)
	t.Setenv("GITLAB_TOKEN", "glpat-fake-env1")
	t.Setenv("GITLAB_ACCESS_TOKEN", "glpat-fake-env2")
	t.Setenv("OAUTH_TOKEN", "glpat-fake-env3")
	t.Setenv("STILLSUIT_TEST_KEEP", "yes")
	home := t.TempDir()
	tok, err := HostToken(context.Background(), config.GitLab{Host: "gitlab.test"}, home)
	if err != nil || tok != "glpat-fake-abc" {
		t.Fatalf("got %q %v", tok, err)
	}
	if got := strings.TrimSpace(readFile(t, filepath.Join(dir, "args"))); got != "config get token --host gitlab.test" {
		t.Errorf("args %q", got)
	}
	env := readFile(t, filepath.Join(dir, "env"))
	for _, k := range []string{"GITLAB_TOKEN=", "GITLAB_ACCESS_TOKEN=", "OAUTH_TOKEN="} {
		for _, line := range strings.Split(env, "\n") {
			if strings.HasPrefix(line, k) {
				t.Errorf("env has %s", line)
			}
		}
	}
	if !strings.Contains(env, "STILLSUIT_TEST_KEEP=yes") {
		t.Error("other env vars must stay")
	}
	wantDir, _ := filepath.EvalSymlinks(home)
	if got := strings.TrimSpace(readFile(t, filepath.Join(dir, "pwd"))); got != wantDir && got != home {
		t.Errorf("ran in %q, want the home dir %q", got, home)
	}
	if n := glabRuns(t, dir); n != 1 {
		t.Errorf("glab ran %d times", n)
	}
}

func TestHostTokenEmpty(t *testing.T) {
	fakeGlab(t, `echo ""`)
	_, err := HostToken(context.Background(), config.GitLab{Host: "gitlab.test"}, t.TempDir())
	if err == nil || !strings.HasSuffix(err.Error(), "glab auth login --hostname gitlab.test") {
		t.Errorf("got %v", err)
	}
}

func TestHostTokenExitCode(t *testing.T) {
	fakeGlab(t, `echo glpat-fake-partial; echo "keyring: cannot unlock" >&2; exit 1`)
	_, err := HostToken(context.Background(), config.GitLab{Host: "gitlab.test"}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "keyring: cannot unlock") || strings.Contains(err.Error(), "glpat-fake-partial") {
		t.Errorf("got %v", err)
	}
}

func TestHostTokenTimeout(t *testing.T) {
	fakeGlab(t, `exec sleep 10`)
	old := glabTimeout
	glabTimeout = 200 * time.Millisecond
	t.Cleanup(func() { glabTimeout = old })
	start := time.Now()
	_, err := HostToken(context.Background(), config.GitLab{Host: "gitlab.test"}, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("got %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestHostTokenBadCharacters(t *testing.T) {
	for _, out := range []string{`echo "glpat-fake a"`, `printf 'glpat-fake\001x\n'`, `printf 'glpat-fake-\303\244\n'`} {
		fakeGlab(t, out)
		_, err := HostToken(context.Background(), config.GitLab{Host: "gitlab.test"}, t.TempDir())
		if err == nil || strings.Contains(err.Error(), "glpat-fake") {
			t.Errorf("%s: got %v", out, err)
		}
	}
}

func TestHostTokenMissingHome(t *testing.T) {
	dir := fakeGlab(t, `echo glpat-fake-abc`)
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o600)
	for _, home := range []string{filepath.Join(t.TempDir(), "gone"), file} {
		_, err := HostToken(context.Background(), config.GitLab{Host: "gitlab.test"}, home)
		if err == nil || strings.Contains(err.Error(), "glab not found") || !strings.Contains(err.Error(), "home dir") {
			t.Errorf("%s: got %v", home, err)
		}
	}
	if n := glabRuns(t, dir); n != 0 {
		t.Errorf("glab ran %d times", n)
	}
}

func TestHostTokenMissingGlab(t *testing.T) {
	old := glabCmd
	t.Cleanup(func() { glabCmd = old })
	t.Setenv("PATH", t.TempDir())
	for _, cmd := range []string{"glab", filepath.Join(t.TempDir(), "glab")} {
		glabCmd = cmd
		_, err := HostToken(context.Background(), config.GitLab{Host: "gitlab.test"}, t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "glab not found") {
			t.Errorf("%s: got %v", cmd, err)
		}
	}
}
