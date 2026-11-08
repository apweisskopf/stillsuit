package container

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakePodman puts a shell script named podman first in PATH. The script
// writes its args (one per line) to args and its environment to env in
// the returned dir, then runs body.
func fakePodman(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + dir + "/args'\nenv > '" + dir + "/env'\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func runSpec(t *testing.T) Spec {
	s := baseSpec()
	s.GitName, s.GitEmail = "n", "e@example.com"
	s.Contribution.Mounts = nil
	// A set Platform skips host detection, which would run the fake podman.
	s.Platform = Platform{PastaLoopback: true}
	return s
}

func TestRunPassesEnvAndExitCode(t *testing.T) {
	dir := fakePodman(t, "exit 7")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "hostsecret")
	var stdout bytes.Buffer
	s := runSpec(t)
	s.Stdout = &stdout
	code, err := Run(t.Context(), s)
	if err != nil || code != 7 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if strings.Contains(string(args), "secret") {
		t.Errorf("secret in args:\n%s", args)
	}
	env, _ := os.ReadFile(filepath.Join(dir, "env"))
	if !strings.Contains(string(env), "CLAUDE_CODE_OAUTH_TOKEN=secret\n") {
		t.Errorf("token not in podman env:\n%s", env)
	}
	if !strings.Contains(string(env), "GIT_AUTHOR_EMAIL=e@example.com\n") {
		t.Errorf("git identity not in podman env:\n%s", env)
	}
	// The host secret reaches the podman process (it inherits the env) but
	// is not named by any --env flag.
	if strings.Contains(string(args), "AWS_SECRET_ACCESS_KEY") {
		t.Errorf("host secret forwarded:\n%s", args)
	}
	if !strings.Contains(string(args), "\n--http-proxy=false\n") {
		t.Errorf("args lack --http-proxy=false:\n%s", args)
	}
	// Stdout is a buffer, so there is no -t.
	if strings.Contains(string(args), "\n-t\n") {
		t.Errorf("-t with a piped stdout:\n%s", args)
	}
}

func TestRunPodmanFailureCodes(t *testing.T) {
	for _, code := range []string{"125", "126", "127"} {
		fakePodman(t, "exit "+code)
		got, err := Run(t.Context(), runSpec(t))
		if err == nil || strconv.Itoa(got) != code {
			t.Errorf("exit %s: code=%d err=%v", code, got, err)
		}
	}
}

func TestRunCancelSendsSIGTERMThenKills(t *testing.T) {
	old := killGrace
	killGrace = 200 * time.Millisecond
	t.Cleanup(func() { killGrace = old })
	// The fake ignores SIGTERM, so only the kill after the grace ends it.
	dir := fakePodman(t, "trap '' TERM\ntouch \"$(dirname \"$0\")/started\"\nwhile :; do sleep 0.05; done")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for {
			if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	start := time.Now()
	s := runSpec(t)
	s.Stdout = nil
	code, _ := Run(ctx, s)
	if code != 128+int(syscall.SIGKILL) {
		t.Errorf("code = %d, want 137", code)
	}
	if d := time.Since(start); d < 150*time.Millisecond || d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestRunCancelTermStopsPodman(t *testing.T) {
	// A fake that honors SIGTERM exits before the grace time.
	dir := fakePodman(t, "touch \"$(dirname \"$0\")/started\"\nwhile :; do sleep 0.05; done")
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		for {
			if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	code, _ := Run(ctx, runSpec(t))
	if code != 128+int(syscall.SIGTERM) {
		t.Errorf("code = %d, want 143", code)
	}
}

func TestExitCode(t *testing.T) {
	if c, err := exitCode(nil, "n"); c != 0 || err != nil {
		t.Errorf("nil: %d %v", c, err)
	}
	if _, err := exitCode(errors.New("io"), "n"); err == nil {
		t.Error("non-exit error: no error")
	}
	for _, tc := range []struct {
		script  string
		code    int
		wantErr bool
	}{
		{"exit 3", 3, false},
		{"exit 125", 125, true},
		{"exit 126", 126, true},
		{"exit 127", 127, true},
		{"kill -9 $$", 137, false},
	} {
		err := exec.Command("sh", "-c", tc.script).Run()
		c, err := exitCode(err, "n")
		if c != tc.code || (err != nil) != tc.wantErr {
			t.Errorf("%s: code=%d err=%v", tc.script, c, err)
		}
	}
}

func TestIsTerminal(t *testing.T) {
	if isTerminal(nil) {
		t.Error("nil is a terminal")
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if isTerminal(null) {
		t.Error("/dev/null is a terminal")
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "f"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTerminal(f) {
		t.Error("regular file is a terminal")
	}
}

func TestHostGitIdentity(t *testing.T) {
	// Inside a git hook, or wherever GIT_DIR is exported, it points to a real repo
	// and wins over -C. Unset all GIT_ vars, or the test writes there.
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GIT_") {
			t.Setenv(k, "") // restores the old value after the test
			os.Unsetenv(k)
		}
	}
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "none"))
	t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(dir, "none"))
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", "Ada Lovelace"},
		{"config", "user.email", "ada@example.com"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	name, email := hostGitIdentity(dir)
	if name != "Ada Lovelace" || email != "ada@example.com" {
		t.Errorf("got %q %q", name, email)
	}

	// Nothing set: both empty.
	empty := t.TempDir()
	if name, email := hostGitIdentity(empty); name != "" || email != "" {
		t.Errorf("unset: got %q %q", name, email)
	}
}

// The host sees a mise config for each file name in the list, only in the
// project dir itself.
func TestHasMiseConfig(t *testing.T) {
	write := func(t *testing.T, p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range MiseConfigFiles {
		t.Run(f, func(t *testing.T) {
			proj := t.TempDir()
			write(t, filepath.Join(proj, filepath.FromSlash(f)))
			if !HasMiseConfig(proj) {
				t.Error("config not seen")
			}
			// A config that is not in the project dir itself.
			sub := filepath.Join(proj, "sub")
			if err := os.Mkdir(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			if HasMiseConfig(sub) {
				t.Error("config in the parent dir seen")
			}
		})
	}
	for name, files := range map[string][]string{
		"empty":           nil,
		"conf.d fragment": {"mise/conf.d/a.toml", ".config/mise/conf.d/a.toml"},
		"other name":      {"mise.tomlx", ".config/mise.local.toml"},
	} {
		t.Run(name, func(t *testing.T) {
			proj := t.TempDir()
			for _, f := range files {
				write(t, filepath.Join(proj, filepath.FromSlash(f)))
			}
			if HasMiseConfig(proj) {
				t.Error("config seen")
			}
		})
	}
	t.Run("dir with a config name", func(t *testing.T) {
		proj := t.TempDir()
		if err := os.Mkdir(filepath.Join(proj, "mise.toml"), 0o755); err != nil {
			t.Fatal(err)
		}
		if HasMiseConfig(proj) {
			t.Error("dir seen as config")
		}
	})
	t.Run("symlink", func(t *testing.T) {
		proj, other := t.TempDir(), t.TempDir()
		write(t, filepath.Join(other, "real.toml"))
		if err := os.Symlink(filepath.Join(other, "real.toml"), filepath.Join(proj, "mise.toml")); err != nil {
			t.Fatal(err)
		}
		if !HasMiseConfig(proj) {
			t.Error("symlink not followed")
		}
	})
}
