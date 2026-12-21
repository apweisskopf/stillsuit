package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"stillsuit/internal/container"
	"stillsuit/internal/image"
	"stillsuit/internal/misevol"
)

// fakeImageID is the image ID of the fake image step.
const fakeImageID = "1111111111111111111111111111111111111111111111111111111111111111"

// fakeMisePodman keeps the mise volumes and the containers that use them
// in memory.
type fakeMisePodman struct {
	mu      sync.Mutex
	volumes map[string]bool
	users   map[string][]string
	calls   []string
	// createErr and rmErr make VolumeCreate and VolumeRemove fail.
	createErr error
	rmErr     error
}

func newFakeMisePodman() *fakeMisePodman {
	return &fakeMisePodman{volumes: map[string]bool{}, users: map[string][]string{}}
}

func (f *fakeMisePodman) call(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

func (f *fakeMisePodman) VolumeExists(_ context.Context, name string) (bool, error) {
	f.call("exists %s", name)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.volumes[name], nil
}

func (f *fakeMisePodman) VolumeCreate(_ context.Context, name, key, value string) error {
	f.call("create %s %s=%s", name, key, value)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return f.createErr
	}
	f.volumes[name] = true
	return nil
}

func (f *fakeMisePodman) VolumeRemove(_ context.Context, name string) error {
	f.call("rm %s", name)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rmErr != nil {
		return f.rmErr
	}
	if !f.volumes[name] {
		return misevol.ErrNoSuchVolume
	}
	delete(f.volumes, name)
	return nil
}

func (f *fakeMisePodman) Volumes(context.Context, string) ([]misevol.Volume, error) {
	return nil, errors.New("not used in this test")
}

func (f *fakeMisePodman) ContainersUsing(_ context.Context, name string) ([]string, error) {
	f.call("ps %s", name)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[name], nil
}

func (f *fakeMisePodman) ImageIDs(context.Context, string) ([]string, error) {
	return nil, errors.New("not used in this test")
}

// miseRun is one start in a project dir with a mise config.
type miseRun struct {
	r       *recorder
	project string
	volume  string
	code    int
	err     error
	stderr  string
}

// newMiseRecorder returns a recorder with its mise store, and the project
// dir with a mise config.
func newMiseRecorder(t *testing.T) (*recorder, string) {
	t.Helper()
	r := &recorder{}
	r.misePodman = newFakeMisePodman()
	r.mise = misevol.New(misevol.TestConfig(t.TempDir()), r.misePodman)
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "mise.toml"), []byte("[tools]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return r, project
}

// doMiseStart runs a start for r in project. edit changes the options.
func doMiseStart(t *testing.T, r *recorder, project string, startCtx context.Context, edit func(*Options)) miseRun {
	t.Helper()
	r.home = t.TempDir()
	var stderr bytes.Buffer
	o := Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: project,
		Stderr:     &stderr,
	}
	if edit != nil {
		edit(&o)
	}
	code, err := run(t.Context(), startCtx, r.steps(t, newCA(t)), o)
	return miseRun{r: r, project: project, volume: r.mise.VolumeName(project), code: code, err: err, stderr: stderr.String()}
}

func (m miseRun) stamp(t *testing.T) string {
	t.Helper()
	s, err := m.r.mise.ReadStamp(m.volume)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// lockFree reports whether the volume lock is free, and frees it again.
func lockFree(t *testing.T, s *misevol.Store, name string) bool {
	t.Helper()
	l, err := s.TryLock(name)
	if err != nil {
		t.Fatal(err)
	}
	if l == nil {
		return false
	}
	l.Release()
	return true
}

func TestMiseColdStart(t *testing.T) {
	r, project := newMiseRecorder(t)
	m := doMiseStart(t, r, project, t.Context(), nil)
	if m.err != nil || m.code != 0 {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	// Step 10 runs after the image check and before the AWS files.
	// The holder is ready before it.
	if i := indexOf(r.events, "image"); !reflect.DeepEqual(r.events[i:i+5], []string{"image", "egress net", "holder", "install", "aws"}) {
		t.Errorf("events: %v", r.events)
	}
	// The install container is removed in the stop step, after the
	// session container and before the holder, which it joined.
	if i, j, k := indexOf(r.events, "rm stillsuit-test-3"), indexOf(r.events, "rm stillsuit-test-2"), indexOf(r.events, "rm holder"); i < 0 || j < i || k < j {
		t.Errorf("events: %v", r.events)
	}
	want := container.InstallSpec{
		Image:     fakeImageID,
		Workdir:   project,
		HomeDir:   r.home,
		Volume:    m.volume,
		Name:      "stillsuit-test-2",
		Network:   container.JoinNetwork("stillsuit-test"),
		SessionID: filepath.Base(r.session.Dir),
		Output:    r.installSpec.Output,
	}
	if !reflect.DeepEqual(r.installSpec, want) || r.installSpec.Output == nil {
		t.Errorf("install spec:\n got %+v\nwant %+v", r.installSpec, want)
	}
	if r.spec.MiseVolume != m.volume || r.spec.Image != fakeImageID || r.spec.Name != "stillsuit-test-3" {
		t.Errorf("session spec: volume=%q image=%q name=%q", r.spec.MiseVolume, r.spec.Image, r.spec.Name)
	}
	if !strings.HasPrefix(m.volume, "stillsuit-test-mise-") {
		t.Errorf("volume %s", m.volume)
	}
	if got := m.stamp(t); got != fakeImageID {
		t.Errorf("stamp = %q", got)
	}
	// A new volume is not wiped and gets no refill line.
	if strings.Contains(m.stderr, "filled again") || contains(r.misePodman.calls, "rm "+m.volume) {
		t.Errorf("stderr %q, calls %v", m.stderr, r.misePodman.calls)
	}
	wantCalls := []string{"exists " + m.volume, "create " + m.volume + " stillsuit-test.mise.project=" + project, "ps " + m.volume}
	if strings.Join(r.misePodman.calls, "\n") != strings.Join(wantCalls, "\n") {
		t.Errorf("podman calls:\n got %v\nwant %v", r.misePodman.calls, wantCalls)
	}
	log := r.log.String()
	for _, l := range []string{
		"mise volume " + m.volume + ": lock taken",
		"mise volume " + m.volume + ": created",
		"mise volume " + m.volume + ": not in use",
		"mise stamp: missing",
		"mise install step exit code=0 err=<nil>",
		"mise stamp written image=" + fakeImageID,
		"mise volume " + m.volume + ": lock released",
	} {
		if !strings.Contains(log, l+"\n") {
			t.Errorf("log lacks %q:\n%s", l, log)
		}
	}
	if !lockFree(t, r.mise, m.volume) {
		t.Error("lock held after the run")
	}
}

func TestMiseWipeReasons(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stamp   string
		rebuild bool
		reason  string
	}{
		{"no stamp", "", false, "it has no stamp"},
		{"other image", "2222222222222222222222222222222222222222222222222222222222222222", false, "the image changed"},
		{"current", fakeImageID, false, ""},
		{"rebuild-mise", fakeImageID, true, "--rebuild-mise is given"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, project := newMiseRecorder(t)
			name := r.mise.VolumeName(project)
			r.misePodman.volumes[name] = true
			if tc.stamp != "" {
				if err := r.mise.WriteStamp(name, tc.stamp); err != nil {
					t.Fatal(err)
				}
			}
			m := doMiseStart(t, r, project, t.Context(), func(o *Options) { o.RebuildMise = tc.rebuild })
			if m.err != nil || m.code != 0 {
				t.Fatalf("code=%d err=%v", m.code, m.err)
			}
			wiped := contains(r.misePodman.calls, "rm "+name)
			line := "stillsuit: the mise volume is filled again: " + tc.reason + "\n"
			if tc.reason == "" {
				if wiped || strings.Contains(m.stderr, "filled again") {
					t.Errorf("wiped a current volume: %v\n%s", r.misePodman.calls, m.stderr)
				}
				if !strings.Contains(r.log.String(), "mise stamp: current\n") {
					t.Errorf("log:\n%s", r.log.String())
				}
			} else {
				if !wiped || !contains(r.misePodman.calls, "create "+name+" stillsuit-test.mise.project="+project) {
					t.Errorf("not wiped: %v", r.misePodman.calls)
				}
				if !strings.Contains(m.stderr, line) {
					t.Errorf("stderr lacks %q:\n%s", line, m.stderr)
				}
				if !strings.Contains(r.log.String(), "mise volume "+name+": wiped, "+tc.reason+"\n") {
					t.Errorf("log:\n%s", r.log.String())
				}
			}
			if !contains(r.events, "install") || m.stamp(t) != fakeImageID {
				t.Errorf("events %v, stamp %q", r.events, m.stamp(t))
			}
		})
	}
}

// --rebuild-mise on a volume created at this start does not wipe it. One
// line says that it is new and filled for the first time.
func TestMiseRebuildNewVolume(t *testing.T) {
	r, project := newMiseRecorder(t)
	m := doMiseStart(t, r, project, t.Context(), func(o *Options) { o.RebuildMise = true })
	if m.err != nil || m.code != 0 {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	line := "stillsuit: --rebuild-mise: the mise volume is new and filled for the first time\n"
	if strings.Count(m.stderr, line) != 1 || strings.Contains(m.stderr, "filled again") {
		t.Errorf("stderr: %q", m.stderr)
	}
	if contains(r.misePodman.calls, "rm "+m.volume) || !contains(r.events, "install") || m.stamp(t) != fakeImageID {
		t.Errorf("calls %v, events %v, stamp %q", r.misePodman.calls, r.events, m.stamp(t))
	}
	if !strings.Contains(r.log.String(), "mise volume "+m.volume+": created, no wipe, --rebuild-mise is given\n") {
		t.Errorf("log:\n%s", r.log.String())
	}
}

// --rebuild-image with --rebuild-mise builds the image first. Then the
// volume is wiped and filled again, and the stamp is the new image ID.
func TestMiseRebuildImageAndMise(t *testing.T) {
	const newID = "4444444444444444444444444444444444444444444444444444444444444444"
	r, project := newMiseRecorder(t)
	name := r.mise.VolumeName(project)
	r.misePodman.volumes[name] = true
	if err := r.mise.WriteStamp(name, fakeImageID); err != nil {
		t.Fatal(err)
	}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	// The image build is recorded in the podman call list, so that it is
	// ordered against the volume wipe.
	st.ensureImage = func(_ context.Context, o image.Options) (image.Result, error) {
		r.misePodman.call("image build rebuild=%t", o.Rebuild)
		return image.Result{Tag: "stillsuit:test", ID: newID, Built: true}, nil
	}
	var stderr bytes.Buffer
	code, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir:    t.TempDir(),
		Home:         r.home,
		ProjectDir:   project,
		Stderr:       &stderr,
		RebuildImage: true,
		RebuildMise:  true,
	})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	build := indexOf(r.misePodman.calls, "image build rebuild=true")
	wipe := indexOf(r.misePodman.calls, "rm "+name)
	create := indexOf(r.misePodman.calls, "create "+name+" stillsuit-test.mise.project="+project)
	if build < 0 || wipe < 0 || create < 0 || !(build < wipe && wipe < create) {
		t.Errorf("want image build, wipe, create in order, got %v", r.misePodman.calls)
	}
	if !contains(r.events, "install") || r.installSpec.Image != newID {
		t.Errorf("events %v, install image %q", r.events, r.installSpec.Image)
	}
	got, err := r.mise.ReadStamp(name)
	if err != nil || got != newID {
		t.Errorf("stamp %q, err %v, want %q", got, err, newID)
	}
	if !strings.Contains(stderr.String(), "stillsuit: the mise volume is filled again: --rebuild-mise is given\n") {
		t.Errorf("stderr:\n%s", stderr.String())
	}
}

func TestMiseInUse(t *testing.T) {
	const old = "3333333333333333333333333333333333333333333333333333333333333333"
	setup := func(t *testing.T) (*recorder, string, string) {
		r, project := newMiseRecorder(t)
		name := r.mise.VolumeName(project)
		r.misePodman.volumes[name] = true
		r.misePodman.users[name] = []string{"stillsuit-other"}
		if err := r.mise.WriteStamp(name, old); err != nil {
			t.Fatal(err)
		}
		return r, project, name
	}

	t.Run("plain start", func(t *testing.T) {
		r, project, name := setup(t)
		m := doMiseStart(t, r, project, t.Context(), nil)
		if m.err != nil || m.code != 0 {
			t.Fatalf("code=%d err=%v", m.code, m.err)
		}
		want := "stillsuit: warning: container stillsuit-other uses the mise volume " + name + ". The volume is not refilled, the session starts on it as it is\n"
		if !strings.Contains(m.stderr, want) {
			t.Errorf("stderr lacks the warning:\n%s", m.stderr)
		}
		if contains(r.events, "install") || contains(r.misePodman.calls, "rm "+name) {
			t.Errorf("events %v, calls %v", r.events, r.misePodman.calls)
		}
		if m.stamp(t) != old {
			t.Errorf("stamp changed to %q", m.stamp(t))
		}
		if r.spec.MiseVolume != name {
			t.Errorf("session volume %q", r.spec.MiseVolume)
		}
		if !strings.Contains(r.log.String(), "mise volume "+name+": in use by stillsuit-other\n") {
			t.Errorf("log:\n%s", r.log.String())
		}
	})

	t.Run("rebuild-mise", func(t *testing.T) {
		r, project, name := setup(t)
		m := doMiseStart(t, r, project, t.Context(), func(o *Options) { o.RebuildMise = true })
		if m.code != 1 || m.err == nil || !strings.Contains(m.err.Error(), "container stillsuit-other uses the mise volume "+name+", end that session or remove the container first") {
			t.Fatalf("code=%d err=%v", m.code, m.err)
		}
		if contains(r.events, "install") || contains(r.events, "run") || contains(r.misePodman.calls, "rm "+name) {
			t.Errorf("events %v, calls %v", r.events, r.misePodman.calls)
		}
		if m.stamp(t) != old {
			t.Errorf("stamp changed to %q", m.stamp(t))
		}
		if !lockFree(t, r.mise, name) {
			t.Error("lock held after the run")
		}
	})
}

// Each row of the exit code table of the install step ends the start with
// its code, starts no session, leaves no stamp and frees the lock.
func TestMiseExitCodes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setup   func(r *recorder, name string)
		code    int
		wantErr string
	}{
		{"mise fails", func(r *recorder, _ string) {
			r.installCode, r.installErr = container.ExitMise, errors.New("container: the mise install step failed with exit 1")
		}, 123, "the mise install step failed"},
		{"mise signal", func(r *recorder, _ string) {
			r.installCode, r.installErr = 137, errors.New("container: the mise install step failed with exit 137")
		}, 137, "the mise install step failed"},
		{"podman 125", func(r *recorder, _ string) {
			r.installCode, r.installErr = 125, errors.New("container: podman failed to run the container stillsuit-test (exit 125)")
		}, 125, "podman failed"},
		{"podman 127", func(r *recorder, _ string) {
			r.installCode, r.installErr = 127, errors.New("container: command not found in stillsuit-test (exit 127)")
		}, 127, "command not found"},
		{"podman does not start", func(r *recorder, _ string) {
			r.installErr = errors.New("container: start podman: not found")
		}, 1, "start podman"},
		{"volume create", func(r *recorder, name string) {
			r.misePodman.createErr = errors.New("podman says no")
		}, 1, "create mise volume stillsuit-test-mise-"},
		{"volume remove for the wipe", func(r *recorder, name string) {
			r.misePodman.volumes[name] = true
			r.misePodman.rmErr = errors.New("podman says no")
		}, 1, "remove mise volume stillsuit-test-mise-"},
		{"lock", func(r *recorder, name string) {
			// The lock dir is a file.
			path := filepath.Join(r.mise.Dir, "file")
			os.MkdirAll(r.mise.Dir, 0o700)
			os.WriteFile(path, nil, 0o600)
			r.mise.Dir = path
		}, 1, "mise volume lock " + "LOCKPATH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, project := newMiseRecorder(t)
			name := r.mise.VolumeName(project)
			tc.setup(r, name)
			want := tc.wantErr
			if lp, _ := r.mise.LockPath(name); strings.Contains(want, "LOCKPATH") {
				want = strings.Replace(want, "LOCKPATH", lp, 1)
			}
			m := doMiseStart(t, r, project, t.Context(), nil)
			if m.code != tc.code || m.err == nil || !strings.Contains(m.err.Error(), want) {
				t.Fatalf("code=%d err=%v, want %d %q", m.code, m.err, tc.code, want)
			}
			if contains(r.events, "run") || contains(r.events, "aws") {
				t.Errorf("events: %v", r.events)
			}
			if !strings.Contains(m.stderr, "log: "+r.logPath) {
				t.Errorf("stderr lacks the log path: %q", m.stderr)
			}
			if tc.name == "lock" {
				return
			}
			if m.stamp(t) != "" {
				t.Errorf("stamp %q after a failure", m.stamp(t))
			}
			if !lockFree(t, r.mise, name) {
				t.Error("lock held after the run")
			}
			if contains(r.events, "install") != contains(r.events, "rm stillsuit-test-2") {
				t.Errorf("install container not removed: %v", r.events)
			}
		})
	}
}

// A failed install leaves no stamp, also when the volume had a current
// one. The next start refills it.
func TestMiseStampOnlyAfterSuccess(t *testing.T) {
	r, project := newMiseRecorder(t)
	name := r.mise.VolumeName(project)
	r.misePodman.volumes[name] = true
	if err := r.mise.WriteStamp(name, fakeImageID); err != nil {
		t.Fatal(err)
	}
	r.onInstall = func() {
		if s, _ := r.mise.ReadStamp(name); s != "" {
			t.Errorf("stamp %q during the install step", s)
		}
	}
	r.installCode, r.installErr = container.ExitMise, errors.New("install failed")
	m := doMiseStart(t, r, project, t.Context(), nil)
	if m.code != 123 || m.stamp(t) != "" {
		t.Fatalf("code=%d stamp=%q", m.code, m.stamp(t))
	}
	if strings.Contains(r.log.String(), "mise stamp written") {
		t.Errorf("log:\n%s", r.log.String())
	}
}

// Ctrl-C during the install step ends the start with 130 and removes the
// install container.
func TestMiseInterruptDuringInstall(t *testing.T) {
	r, project := newMiseRecorder(t)
	ctx, cancel := context.WithCancel(t.Context())
	r.onInstall = cancel
	r.installCode, r.installErr = 130, errors.New("container: the mise install step failed with exit 130")
	m := doMiseStart(t, r, project, ctx, nil)
	if m.code != 130 || m.err == nil {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	if !contains(r.events, "rm stillsuit-test-2") || contains(r.events, "run") {
		t.Errorf("events: %v", r.events)
	}
	if m.stamp(t) != "" || !lockFree(t, r.mise, m.volume) {
		t.Errorf("stamp %q or lock held", m.stamp(t))
	}
}

// Ctrl-C while another start holds the lock ends the start with 130.
func TestMiseInterruptWhileWaitingForLock(t *testing.T) {
	r, project := newMiseRecorder(t)
	name := r.mise.VolumeName(project)
	held, err := r.mise.TryLock(name)
	if err != nil || held == nil {
		t.Fatalf("lock: %v", err)
	}
	defer held.Release()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(300*time.Millisecond, cancel)
	m := doMiseStart(t, r, project, ctx, nil)
	if m.code != 130 || m.err == nil {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	if !strings.Contains(m.stderr, misevol.WaitLine+"\n") {
		t.Errorf("stderr lacks the wait line: %q", m.stderr)
	}
	if contains(r.events, "install") || len(r.misePodman.calls) != 0 {
		t.Errorf("events %v, calls %v", r.events, r.misePodman.calls)
	}
}

// The lock is held until the container runs and released then, before
// podman run returns. The dir record plays no part.
func TestMiseLockReleasedWhenContainerRuns(t *testing.T) {
	r, project := newMiseRecorder(t)
	r.runningAfterStart = true
	r.failAt = "dir record"
	name := r.mise.VolumeName(project)
	heldOnEnter := false
	r.onRunEnter = func() {
		time.Sleep(3 * lockPoll)
		heldOnEnter = !lockFree(t, r.mise, name)
	}
	freed := false
	r.onRun = func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if lockFree(t, r.mise, name) {
				freed = true
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	m := doMiseStart(t, r, project, t.Context(), nil)
	if m.err != nil || !heldOnEnter || !freed {
		t.Fatalf("err=%v, lock held before the container runs: %v, freed while it runs: %v", m.err, heldOnEnter, freed)
	}
}

// When podman run returns before the container is seen running, the lock
// is released then. The dir record plays no part.
func TestMiseLockReleasedWhenRunReturns(t *testing.T) {
	r, project := newMiseRecorder(t)
	r.containerStopped = true
	name := r.mise.VolumeName(project)
	heldInRun := false
	r.onRun = func() {
		time.Sleep(3 * lockPoll)
		heldInRun = !lockFree(t, r.mise, name)
	}
	m := doMiseStart(t, r, project, t.Context(), nil)
	if m.err != nil || !heldInRun {
		t.Fatalf("err=%v, lock held in run: %v", m.err, heldInRun)
	}
	if !lockFree(t, r.mise, name) {
		t.Error("lock held after the run")
	}
	// Released before the stop step.
	if i, j := strings.Index(r.log.String(), "lock released"), strings.Index(r.log.String(), "container exit"); i < 0 || j < i {
		t.Errorf("log:\n%s", r.log.String())
	}
}

// A failed start after step 10 removes the install container and frees
// the lock.
func TestMiseFailedStartAfterInstall(t *testing.T) {
	r, project := newMiseRecorder(t)
	r.failAt = "proxy"
	m := doMiseStart(t, r, project, t.Context(), nil)
	if m.err == nil || m.code != 1 {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	if !contains(r.events, "rm stillsuit-test-2") || !lockFree(t, r.mise, m.volume) {
		t.Errorf("events: %v", r.events)
	}
	// The stamp of the successful install stays.
	if m.stamp(t) != fakeImageID {
		t.Errorf("stamp %q", m.stamp(t))
	}
}

// Without a mise config there is no volume, no lock and no install step.
func TestMiseWithoutConfig(t *testing.T) {
	for _, rebuild := range []bool{false, true} {
		t.Run(fmt.Sprint("rebuild=", rebuild), func(t *testing.T) {
			r, _ := newMiseRecorder(t)
			project := t.TempDir()
			m := doMiseStart(t, r, project, t.Context(), func(o *Options) { o.RebuildMise = rebuild })
			if m.err != nil || m.code != 0 {
				t.Fatalf("code=%d err=%v", m.code, m.err)
			}
			if len(r.misePodman.calls) != 0 || contains(r.events, "install") || r.spec.MiseVolume != "" {
				t.Errorf("calls %v, events %v, volume %q", r.misePodman.calls, r.events, r.spec.MiseVolume)
			}
			if entries, _ := os.ReadDir(r.mise.Dir); len(entries) != 0 {
				t.Errorf("files in the mise dir: %v", entries)
			}
			line := "stillsuit: --rebuild-mise: the project dir has no mise config, there is nothing to refill\n"
			if strings.Contains(m.stderr, line) != rebuild {
				t.Errorf("stderr: %q", m.stderr)
			}
		})
	}
}

// The prune runs after a build only, after the image cleanup. A failure
// is a warning.
func TestMisePruneAfterBuild(t *testing.T) {
	r, project := newMiseRecorder(t)
	r.imageBuilt = true
	r.pruneErr = errors.New("list mise volumes: boom")
	m := doMiseStart(t, r, project, t.Context(), nil)
	if m.err != nil || m.code != 0 {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	if len(r.prunes) != 1 || r.prunes[0].Command || r.prunes[0].Stderr == nil || r.prunes[0].Logf == nil {
		t.Fatalf("prunes: %+v", r.prunes)
	}
	if i, j := indexOf(r.events, "prunemise"), indexOf(r.events, "install"); i < 0 || j < i {
		t.Errorf("events: %v", r.events)
	}
	if !strings.Contains(m.stderr, "stillsuit: warning: prune mise volumes: list mise volumes: boom\n") {
		t.Errorf("stderr: %q", m.stderr)
	}

	// Failed removals got their own warnings. The summary goes to the log
	// only.
	r3, project3 := newMiseRecorder(t)
	r3.imageBuilt = true
	r3.pruneErr = &misevol.NotRemovedError{Count: 1}
	m3 := doMiseStart(t, r3, project3, t.Context(), nil)
	if m3.err != nil || m3.code != 0 {
		t.Fatalf("code=%d err=%v", m3.code, m3.err)
	}
	if strings.Contains(m3.stderr, "prune mise volumes") {
		t.Errorf("stderr: %q", m3.stderr)
	}
	if !strings.Contains(r3.log.String(), "warning: prune mise volumes: prune: 1 mise volumes or files could not be removed\n") {
		t.Errorf("log:\n%s", r3.log.String())
	}

	r2, project2 := newMiseRecorder(t)
	doMiseStart(t, r2, project2, t.Context(), nil)
	if len(r2.prunes) != 0 {
		t.Errorf("prune without a build")
	}
}
