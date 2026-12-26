package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakePodman puts a stub podman first on PATH. It writes its arguments, one
// per line, to the returned file. FAKE_PODMAN_EXIT is its exit code and
// FAKE_PODMAN_CAT makes it copy stdin to stdout.
func fakePodman(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "args")
	script := `#!/bin/sh
: > "$FAKE_PODMAN_OUT"
for a in "$@"; do printf '%s\n' "$a" >> "$FAKE_PODMAN_OUT"; done
if [ -n "$FAKE_PODMAN_CAT" ]; then cat; fi
if [ -n "$FAKE_PODMAN_KILL" ]; then kill -TERM $$; sleep 1; fi
exit "${FAKE_PODMAN_EXIT:-0}"
`
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_PODMAN_OUT", out)
	t.Setenv("FAKE_PODMAN_EXIT", "")
	t.Setenv("FAKE_PODMAN_CAT", "")
	t.Setenv("FAKE_PODMAN_KILL", "")
	return out
}

func podmanArgs(t *testing.T, file string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func running(name string) func(context.Context, string) (string, error) {
	return func(context.Context, string) (string, error) { return name, nil }
}

func TestExecShell(t *testing.T) {
	useFakeCmds(t)
	out := fakePodman(t)
	h := newHarness(t)
	proj := filepath.Join(h.home, "src", "app")
	s := h.startSession(sessionOpts{project: proj, exec: running("stillsuit-abc")})
	if code := h.run("", "exec"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	got := podmanArgs(t, out)
	want := []string{"exec", "-i", "--user", "1000:1001", "--workdir", proj, "stillsuit-abc", "bash"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q, want %q", got, want)
	}
	if !strings.Contains(s.Log.String(), "control: exec bash\n") {
		t.Errorf("log %q", s.Log.String())
	}
}

func TestExecRoot(t *testing.T) {
	useFakeCmds(t)
	out := fakePodman(t)
	h := newHarness(t)
	proj := filepath.Join(h.home, "src", "app")
	s := h.startSession(sessionOpts{project: proj, exec: running("stillsuit-abc")})
	if code := h.run("", "exec", "--root", "--", "id"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	want := []string{"exec", "-i", "--user", "0", "--privileged", "--workdir", proj, "stillsuit-abc", "id"}
	if got := podmanArgs(t, out); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q, want %q", got, want)
	}
	if !strings.Contains(s.Log.String(), "control: exec id\n") {
		t.Errorf("log %q", s.Log.String())
	}
}

func TestExecTerminalAndTERM(t *testing.T) {
	useFakeCmds(t)
	out := fakePodman(t)
	h := newHarness(t)
	h.env.TTY = true
	h.env.Getenv = func(k string) string {
		if k == "TERM" {
			return "xterm-256color"
		}
		return ""
	}
	proj := h.home
	h.startSession(sessionOpts{project: proj, exec: running("c1")})
	if code := h.run("", "exec"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	want := []string{"exec", "-i", "-t", "--user", "1000:1001", "--workdir", proj, "--env", "TERM=xterm-256color", "c1", "bash"}
	if got := podmanArgs(t, out); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestExecTermProgram(t *testing.T) {
	for name, c := range map[string]struct {
		val  string
		want []string
	}{
		"set":   {"tmux", []string{"--env", "TERM_PROGRAM=tmux"}},
		"unset": {"", nil},
	} {
		useFakeCmds(t)
		out := fakePodman(t)
		h := newHarness(t)
		h.env.Getenv = func(k string) string {
			if k == "TERM_PROGRAM" {
				return c.val
			}
			return ""
		}
		proj := h.home
		h.startSession(sessionOpts{project: proj, exec: running("c1")})
		if code := h.run("", "exec"); code != 0 {
			t.Fatalf("%s: code %d, %s", name, code, h.errb.String())
		}
		want := append([]string{"exec", "-i", "--user", "1000:1001", "--workdir", proj}, c.want...)
		want = append(want, "c1", "bash")
		if got := podmanArgs(t, out); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}

func TestExecCommandNoShellNoArgsLogged(t *testing.T) {
	useFakeCmds(t)
	out := fakePodman(t)
	h := newHarness(t)
	proj := h.home
	s := h.startSession(sessionOpts{project: proj, exec: running("c1")})
	if code := h.run("", "exec", "--", "make", "test", "--token=SECRET", "-h"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	want := []string{"exec", "-i", "--user", "1000:1001", "--workdir", proj, "c1", "make", "test", "--token=SECRET", "-h"}
	if got := podmanArgs(t, out); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q, want %q", got, want)
	}
	log := s.Log.String()
	if !strings.Contains(log, "control: exec make\n") {
		t.Errorf("log %q", log)
	}
	for _, leak := range []string{"SECRET", "test", "token"} {
		if strings.Contains(log, leak) {
			t.Errorf("log has %q: %q", leak, log)
		}
	}
}

func TestExecExitCodes(t *testing.T) {
	useFakeCmds(t)
	out := fakePodman(t)
	h := newHarness(t)
	h.startSession(sessionOpts{exec: running("c1")})
	for _, code := range []string{"0", "1", "3", "42", "125", "126", "127"} {
		t.Setenv("FAKE_PODMAN_EXIT", code)
		want := map[string]int{"0": 0, "1": 1, "3": 3, "42": 42, "125": 125, "126": 126, "127": 127}[code]
		if got := h.run("", "exec"); got != want {
			t.Errorf("podman exit %s: got %d", code, got)
		}
		if a := podmanArgs(t, out); a[0] != "exec" {
			t.Error("podman not run")
		}
	}
	// Killed by a signal: 128 plus the number.
	t.Setenv("FAKE_PODMAN_KILL", "1")
	if got := h.run("", "exec"); got != 143 {
		t.Errorf("killed: %d", got)
	}
}

func TestExecPassesTheStreams(t *testing.T) {
	useFakeCmds(t)
	fakePodman(t)
	t.Setenv("FAKE_PODMAN_CAT", "1")
	h := newHarness(t)
	h.startSession(sessionOpts{exec: running("c1")})
	if code := h.run("from stdin\n", "exec"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if h.out.String() != "from stdin\n" {
		t.Errorf("stdout %q", h.out.String())
	}
}

func TestExecContainerNotRunning(t *testing.T) {
	useFakeCmds(t)
	out := fakePodman(t)
	h := newHarness(t)
	s := h.startSession(sessionOpts{exec: func(context.Context, string) (string, error) {
		return "", errors.New("the container does not run")
	}})
	if code := h.run("", "exec", "--", "ls", "secret-arg"); code != 1 {
		t.Errorf("code %d", code)
	}
	if !strings.Contains(h.errb.String(), "the container does not run") {
		t.Errorf("stderr %q", h.errb.String())
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("podman was run")
	}
	log := s.Log.String()
	if !strings.Contains(log, "control: fail exec ls reason=no-container") || strings.Contains(log, "secret-arg") {
		t.Errorf("log %q", log)
	}
	// A session with no exec hook at all refuses too.
	h2 := newHarness(t)
	h2.startSession(sessionOpts{})
	if code := h2.run("", "exec"); code != 1 {
		t.Errorf("no hook: code %d", code)
	}
}

func TestExecNoPodman(t *testing.T) {
	useFakeCmds(t)
	t.Setenv("PATH", t.TempDir())
	h := newHarness(t)
	h.startSession(sessionOpts{exec: running("c1")})
	if code := h.run("", "exec"); code != 1 || !strings.Contains(h.errb.String(), "podman") {
		t.Errorf("code %d, stderr %q", code, h.errb.String())
	}
}

func TestExecCtrlCBeforeSend(t *testing.T) {
	useFakeCmds(t)
	out := fakePodman(t)
	h := newHarness(t)
	h.startSession(sessionOpts{exec: running("c1")})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := h.runCtx(ctx, "", "exec"); code != 130 {
		t.Errorf("code %d", code)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("podman was run")
	}
}

// TestExecSignals sends signals to the test process while the stub podman
// runs. SIGTERM and SIGHUP must reach podman, SIGINT must not.
func TestExecSignals(t *testing.T) {
	useFakeCmds(t)
	dir := t.TempDir()
	rec := filepath.Join(dir, "signals")
	ready := filepath.Join(dir, "ready")
	// The test and the stub both append to the debug file, so it shows in
	// which order signals were sent and received. It is printed on failure.
	debug := filepath.Join(dir, "debug")
	script := `#!/bin/sh
trap 'echo INT >> "$FAKE_PODMAN_SIGNALS"; echo "stub: INT pid=$$" >> "$FAKE_PODMAN_DEBUG"' INT
trap 'echo HUP >> "$FAKE_PODMAN_SIGNALS"; echo "stub: HUP pid=$$" >> "$FAKE_PODMAN_DEBUG"' HUP
trap 'echo TERM >> "$FAKE_PODMAN_SIGNALS"; echo "stub: TERM pid=$$" >> "$FAKE_PODMAN_DEBUG"; exit 0' TERM
: > "$FAKE_PODMAN_READY"
while :; do sleep 0.05; done
`
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_PODMAN_SIGNALS", rec)
	t.Setenv("FAKE_PODMAN_READY", ready)
	t.Setenv("FAKE_PODMAN_DEBUG", debug)
	h := newHarness(t)
	h.startSession(sessionOpts{exec: running("c1")})
	code := make(chan int, 1)
	go func() { code <- h.run("", "exec") }()

	send := func(sig syscall.Signal) {
		f, err := os.OpenFile(debug, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			fmt.Fprintf(f, "test: send %v\n", sig)
			f.Close()
		}
		syscall.Kill(syscall.Getpid(), sig)
	}

	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 200; i++ {
			if ok() {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", what)
	}
	signals := func() string {
		b, _ := os.ReadFile(rec)
		return string(b)
	}
	// The stub runs, so stillsuit has started it and catches the signals.
	waitFor("podman", func() bool { _, err := os.Stat(ready); return err == nil })
	send(syscall.SIGINT)
	time.Sleep(200 * time.Millisecond)
	send(syscall.SIGHUP)
	waitFor("HUP", func() bool { return strings.Contains(signals(), "HUP") })
	send(syscall.SIGTERM)
	select {
	case c := <-code:
		if c != 0 {
			t.Errorf("code %d, %s", c, h.errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("exec did not end")
	}
	if got := signals(); got != "HUP\nTERM\n" {
		b, _ := os.ReadFile(debug)
		t.Errorf("podman got %q, want HUP and TERM only\ndebug log:\n%s", got, b)
	}
}
