package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/awscreds"
	"stillsuit/internal/container"
	"stillsuit/internal/control"
	"stillsuit/internal/session"
)

func TestControlChannelSteps(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	added := t.TempDir()
	var execBefore, execDuring error
	var execName string
	st.runContainer = func(_ context.Context, spec container.Spec) (int, error) {
		r.events = append(r.events, "run")
		execName, execDuring = r.controlConfig.Exec(t.Context(), "bash")
		return 0, nil
	}
	start := time.Now()
	code, err := run(t.Context(), t.Context(), wrapControl(st, func(c control.Config) {
		_, execBefore = c.Exec(t.Context(), "bash")
	}), Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(), AddDirs: []string{added},
		Version: "v-test",
	})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}

	rec := r.record
	if rec.ID != filepath.Base(r.session.Dir) || rec.Project != r.session.ProjectPath || rec.Version != "v-test" ||
		rec.Started.Before(start.Add(-time.Second)) || rec.Started.After(time.Now()) {
		t.Errorf("record: %+v", rec)
	}
	resolved, _ := filepath.EvalSymlinks(added)
	if !reflect.DeepEqual(rec.AddedDirs, []string{resolved}) {
		t.Errorf("record added dirs %v, want %v", rec.AddedDirs, []string{resolved})
	}

	c := r.controlConfig
	if c.Dir != r.session.Dir || c.Version != "v-test" || c.Log == nil || c.Kinds == nil {
		t.Errorf("control config: %+v", c)
	}
	if _, ok := c.Kinds.Get(control.KindGitHub); !ok {
		t.Errorf("github kind not registered: %v", c.Kinds.Names())
	}
	// exec gets the container name only while the container runs.
	if execBefore == nil {
		t.Error("exec before the container answered")
	}
	if execDuring != nil || execName != "stillsuit-test-2" {
		t.Errorf("exec during the run: %q %v", execName, execDuring)
	}
	if _, err := c.Exec(t.Context(), "bash"); err == nil {
		t.Error("exec after the container answered")
	}
	if !r.stoppingAtClose {
		t.Error("the control channel closed before the session was marked as ending")
	}
}

// exec asks for the container state while the run lasts. A container
// that podman did not create yet, or whose state is unknown, gets no exec.
func TestControlExecChecksContainer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stopped bool
		err     error
		want    string
	}{
		{"not created yet", true, nil, "the container does not run"},
		{"state unknown", false, errors.New("podman failed"), "podman failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &recorder{containerStopped: tc.stopped, containerErr: tc.err}
			r.home = t.TempDir()
			st := r.steps(t, newCA(t))
			var execErr error
			var asked []string
			running := st.containerRunning
			st.containerRunning = func(ctx context.Context, name string) (bool, error) {
				asked = append(asked, name)
				return running(ctx, name)
			}
			st.runContainer = func(context.Context, container.Spec) (int, error) {
				_, execErr = r.controlConfig.Exec(t.Context(), "bash")
				return 0, nil
			}
			code, err := run(t.Context(), t.Context(), st, Options{
				ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(), Version: "v-test",
			})
			if err != nil || code != 0 {
				t.Fatalf("code=%d err=%v", code, err)
			}
			if execErr == nil || !strings.Contains(execErr.Error(), tc.want) {
				t.Errorf("exec: %v", execErr)
			}
			if !reflect.DeepEqual(asked, []string{"stillsuit-test-2"}) {
				t.Errorf("asked podman for %v", asked)
			}
		})
	}
}

// The real state check runs podman container inspect.
func TestContainerRunning(t *testing.T) {
	for _, tc := range []struct {
		name    string
		script  string
		want    bool
		wantErr bool
	}{
		{"running", "echo true", true, false},
		{"created", "echo false", false, false},
		{"no such container", "echo 'Error: no such container stillsuit-x' >&2; exit 125", false, false},
		{"podman fails", "echo 'Error: cannot connect' >&2; exit 125", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + dir + "/args'\n" + tc.script + "\n"
			if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			got, err := containerRunning(t.Context(), "stillsuit-x")
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("got %v %v", got, err)
			}
			args, _ := os.ReadFile(filepath.Join(dir, "args"))
			if string(args) != "container\ninspect\n--format\n{{.State.Running}}\nstillsuit-x\n" {
				t.Errorf("args %q", args)
			}
		})
	}
}

// A cancelled ctx cuts the state check short, even when podman hangs.
// The error wraps the cancel.
func TestContainerRunningCancel(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	_, err := containerRunning(ctx, "stillsuit-x")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

// wrapControl calls f with the config when the control channel starts.
func wrapControl(st steps, f func(control.Config)) steps {
	start := st.startControl
	st.startControl = func(c control.Config) (controlServer, error) {
		f(c)
		return start(c)
	}
	return st
}

func TestControlPathTooLongWarns(t *testing.T) {
	r := &recorder{controlErr: fmt.Errorf("%w (200 bytes, the limit is 107)", control.ErrPathTooLong)}
	code, err, stderr := doRun(t, r, t.Context())
	if err != nil || code != 0 {
		t.Fatalf("the session must start without control: code=%d err=%v", code, err)
	}
	if !strings.Contains(stderr, "stillsuit: warning: no control channel for this session") {
		t.Errorf("stderr: %q", stderr)
	}
	if !strings.Contains(r.log.String(), "warning: no control channel for this session") {
		t.Errorf("log: %q", r.log.String())
	}
	if !contains(r.events, "run") || contains(r.events, "close control") || !contains(r.events, "stopping") {
		t.Errorf("events: %v", r.events)
	}
}

func TestControlStartErrorFails(t *testing.T) {
	r := &recorder{controlErr: errors.New("listen failed")}
	code, err, _ := doRun(t, r, t.Context())
	if err == nil || code != 1 || !strings.Contains(err.Error(), "control channel: listen failed") {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if contains(r.events, "run") {
		t.Errorf("container started: %v", r.events)
	}
}

// A real control channel in a session with fake steps: the command reaches
// it while the container runs, and after the exit nothing is left.
func TestControlChannelRealServer(t *testing.T) {
	base := "/tmp"
	if _, err := os.Stat(base); err != nil {
		base = ""
	}
	home, err := os.MkdirTemp(base, "sa")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	r := &recorder{home: home}
	st := r.steps(t, newCA(t))
	st.startControl = realSteps().startControl
	st.markStopping = control.MarkStopping
	var during error
	var sock string
	var name string
	st.runContainer = func(context.Context, container.Spec) (int, error) {
		c := &control.Client{Version: "v-test", Timeout: 5 * time.Second}
		sock = control.SocketPath(r.session.Dir)
		if _, during = c.Counts(t.Context(), r.session.Dir); during != nil {
			return 0, nil
		}
		name, during = c.Exec(t.Context(), r.session.Dir, "bash")
		return 0, nil
	}
	var stderr bytes.Buffer
	code, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: home, ProjectDir: t.TempDir(), Version: "v-test", Stderr: &stderr,
	})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v stderr=%q", code, err, stderr.String())
	}
	if during != nil || name != "stillsuit-test-2" {
		t.Errorf("command during the run: %q %v", name, during)
	}
	if !strings.Contains(r.log.String(), "control: exec bash\n") {
		t.Errorf("log: %q", r.log.String())
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Errorf("socket left after exit: %v", err)
	}
	if _, err := os.Stat(r.session.Dir); !os.IsNotExist(err) {
		t.Error("session dir left after exit")
	}
}

// The aws kind of the start goes into the registry of the control channel.
func TestControlRegistersAWS(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	live := awscreds.NewLive(t.TempDir(), nil, nil)
	st.awsCreds = func(context.Context, *session.Session, []string) (session.Contribution, *awscreds.Live, error) {
		return session.Contribution{}, live, r.step("aws")
	}
	code, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: t.TempDir(),
		Stderr:     io.Discard,
	})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	k, ok := r.controlConfig.Kinds.Get(control.KindAWS)
	if !ok || k != live {
		t.Errorf("aws kind %v %v, names %v", k, ok, r.controlConfig.Kinds.Names())
	}
}

// The registry order decides the order of list with no kind and of the
// remove menu.
func TestControlKindOrder(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	live := awscreds.NewLive(t.TempDir(), nil, nil)
	st.awsCreds = func(context.Context, *session.Session, []string) (session.Contribution, *awscreds.Live, error) {
		return session.Contribution{}, live, r.step("aws")
	}
	code, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: t.TempDir(),
		Stderr:     io.Discard,
	})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	want := []string{control.KindAWS, control.KindTFC, control.KindGitHub, control.KindGitLab, control.KindSSH, control.KindDir, control.KindEgress}
	if got := r.controlConfig.Kinds.Names(); !reflect.DeepEqual(got, want) {
		t.Errorf("kind order %v, want %v", got, want)
	}
}
