package dirmount

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// stubPodman writes a fake podman script and returns its path.
func stubPodman(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "podman")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

var recordReq = Request{Op: OpRecord, Pid: 7, Items: []Item{{Path: "/a"}}}

func TestUnshareArgsEnvAndResult(t *testing.T) {
	dir := t.TempDir()
	podman := stubPodman(t, `printf '%s\n' "$@" >"`+dir+`/args"
printf '%s' "$STILLSUIT_DIR_HELPER" >"`+dir+`/env"
cat >"`+dir+`/stdin"
echo '{"mnt_ns":9,"items":[{"path":"/a","state":"recorded","mount_id":5}]}'
`)
	res, err := Unshare{Podman: podman, Env: []string{"PATH=" + os.Getenv("PATH"), EnvHelper + "=0"}}.Run(t.Context(), recordReq)
	if err != nil {
		t.Fatal(err)
	}
	if res.MntNS != 9 || res.Items[0].MountID != 5 || res.Items[0].State != StateRecorded {
		t.Errorf("result %+v", res)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	want := "unshare\n/proc/self/fd/3\n"
	if string(args) != want {
		t.Errorf("args %q, want %q", args, want)
	}
	if env, _ := os.ReadFile(filepath.Join(dir, "env")); string(env) != "1" {
		t.Errorf("%s = %q, want 1", EnvHelper, env)
	}
	if in, _ := os.ReadFile(filepath.Join(dir, "stdin")); string(in) != `{"op":"record","pid":7,"items":[{"path":"/a"}],"timeout_ms":10000}` {
		t.Errorf("stdin %s", in)
	}
}

func TestUnshareHelperFailure(t *testing.T) {
	// A failed run still gives its result, with exit 1.
	podman := stubPodman(t, `echo '{"items":null,"error":"the kernel lacks statmount","missing_call":"statmount"}'; exit 1`)
	res, err := Unshare{Podman: podman}.Run(t.Context(), recordReq)
	if err != nil {
		t.Fatal(err)
	}
	if res.MissingCall != "statmount" || !res.Failed() {
		t.Errorf("result %+v", res)
	}
}

func TestUnshareNoResult(t *testing.T) {
	cases := map[string]string{
		"podman error":       `echo 'Error: cannot set up namespace' >&2; exit 125`,
		"garbage":            `echo nope`,
		"exit 1, no failure": `echo '{"items":[{"path":"/a","state":"recorded","mount_id":5}]}'; exit 1`,
	}
	for name, body := range cases {
		_, err := Unshare{Podman: stubPodman(t, body)}.Run(t.Context(), recordReq)
		if err == nil {
			t.Errorf("%s: no error", name)
		}
		if name == "podman error" && !strings.Contains(err.Error(), "cannot set up namespace") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := (Unshare{Podman: "/nonexistent/podman"}).Run(t.Context(), recordReq); err == nil {
		t.Error("missing podman: no error")
	}
	if _, err := (Unshare{Podman: "true"}).Run(t.Context(), Request{Op: OpAttach, Pid: 7}); err == nil {
		t.Error("bad request: no error")
	}
}

func TestUnshareTimeoutKillsGroup(t *testing.T) {
	dir := t.TempDir()
	// podman starts the helper as a child, like podman unshare does.
	podman := stubPodman(t, `sh -c 'echo $$ >"`+dir+`/pid"; exec sleep 30' &
wait`)
	start := time.Now()
	_, err := Unshare{Podman: podman, Timeout: 300 * time.Millisecond}.Run(t.Context(), recordReq)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
	b, err := os.ReadFile(filepath.Join(dir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	// The child is killed. Nobody waits for it, so it may stay a zombie
	// for a moment until init reaps it.
	deadline := time.Now().Add(3 * time.Second)
	for {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil || strings.Contains(string(stat), ") Z ") {
			break
		}
		if time.Now().After(deadline) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("the helper child still runs after the timeout")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestUnshareCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Unshare{Podman: stubPodman(t, "sleep 30")}.Run(ctx, recordReq)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// TestUnshareRunsHelperMode runs the test binary itself through a podman
// stub that only drops "unshare". So the env switch in TestMain and the
// default executable passed as fd 3 are used. Without podman's namespace the helper
// cannot enter a mount namespace and says so.
func TestUnshareRunsHelperMode(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as root")
	}
	podman := stubPodman(t, `shift; exec "$@"`)
	res, err := Unshare{Podman: podman}.Run(t.Context(), Request{Op: OpRecord, Pid: os.Getpid(), Items: []Item{{Path: "/proc"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Err, "cannot enter the mount namespace") || res.Items[0].State != StateSkipped {
		t.Errorf("result %+v", res)
	}
}
