package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/control"
	"stillsuit/internal/dirmount"
)

// fakeMounter is the injected dir mount helper. By default a record reads
// an id for each dir, an attach mounts each dir with a new id, and a new id
// for the project clone of a dir with a project, and a detach removes each.
type fakeMounter struct {
	reqs   []dirmount.Request
	nextID uint64
	// answer replaces the default answer for one op.
	answer map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error)
	// held, when set, gets a value once a run starts. The run then waits
	// for release and fails if its ctx ended, like a real run.
	held, release chan struct{}
}

func (m *fakeMounter) Run(ctx context.Context, req dirmount.Request) (dirmount.Result, error) {
	if err := req.Validate(); err != nil {
		return dirmount.Result{}, err
	}
	if m.held != nil {
		m.held <- struct{}{}
		<-m.release
		if err := ctx.Err(); err != nil {
			return dirmount.Result{}, err
		}
	}
	m.reqs = append(m.reqs, req)
	if f := m.answer[req.Op]; f != nil {
		return f(req)
	}
	res := dirmount.Result{MntNS: 7}
	for _, it := range req.Items {
		r := dirmount.ItemResult{Path: it.Path}
		switch req.Op {
		case dirmount.OpRecord:
			m.nextID++
			r.State, r.MountID = dirmount.StateRecorded, m.nextID
		case dirmount.OpAttach:
			m.nextID++
			r.State, r.MountID = dirmount.StateMounted, m.nextID
			if it.Project != nil {
				m.nextID++
				r.ProjectMountID = m.nextID
			}
		case dirmount.OpDetach:
			r.State = dirmount.StateRemoved
		}
		res.Items = append(res.Items, r)
	}
	return res, nil
}

// dirEnv is a home dir with a project dir in it, all resolved.
type dirEnv struct {
	home, cfg, proj string
	log             bytes.Buffer
	m               *fakeMounter
	plat            dirPlatform
	running         bool
	// env is the fake host env of the session.
	env map[string]string
}

func newDirEnv(t *testing.T) *dirEnv {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &dirEnv{home: filepath.Join(root, "home"), m: &fakeMounter{nextID: 400}, running: true}
	e.cfg = filepath.Join(e.home, ".config", "stillsuit")
	e.proj = e.dir(t, "src/app")
	e.plat = dirPlatform{
		rootless: func(context.Context) (bool, error) { return true, nil },
		pid:      func(context.Context, string) (int, error) { return 42, nil },
		runner:   e.m,
	}
	return e
}

// dir makes a dir under home and returns its path.
func (e *dirEnv) dir(t *testing.T, rel string) string {
	t.Helper()
	p := filepath.Join(e.home, rel)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// testMode splits a path of these tests into path and mode. A path takes
// a :ro or :rw suffix. Without one it is rw, so the tests of the overlaps
// that do not depend on modes read as before the modes.
func testMode(p string) (string, string) {
	for _, m := range []string{DirRO, DirRW} {
		if s, ok := strings.CutSuffix(p, ":"+m); ok {
			return s, m
		}
	}
	return p, DirRW
}

// kind returns a dir kind with the start dirs, before the record. A dir
// takes the suffix of testMode.
func (e *dirEnv) kind(added ...string) *dirKind {
	var dirs []AddedDir
	for _, v := range added {
		p, m := testMode(v)
		dirs = append(dirs, AddedDir{Given: p, Path: p, Mode: m})
	}
	return newDirKind(dirKindConfig{
		Project:   e.proj,
		Home:      e.home,
		ConfigDir: e.cfg,
		Getenv:    func(k string) string { return e.env[k] },
		Added:     mustPlan(e.proj, dirs),
		Container: func(context.Context) (string, error) {
			if !e.running {
				return "", errors.New("the container does not run")
			}
			return "c", nil
		},
		Platform: e.plat,
		Log:      &e.log,
	})
}

// recorded returns a dir kind after a record that worked.
func (e *dirEnv) recorded(t *testing.T, added ...string) *dirKind {
	t.Helper()
	k := e.kind(added...)
	k.record(t.Context(), "c")
	if k.state != recordDone {
		t.Fatalf("record state %d, log %s", k.state, e.log.String())
	}
	e.log.Reset()
	e.m.reqs = nil
	return k
}

func (e *dirEnv) tilde(p string) string { return "~" + strings.TrimPrefix(p, e.home) }

// payload is the payload of add dir and of remove dir for the paths. A
// path takes the suffix of testMode, which goes to the add only.
func payload(paths ...string) json.RawMessage {
	var add DirAddArgs
	var rm DirRemoveArgs
	for _, v := range paths {
		p, m := testMode(v)
		add.Dirs = append(add.Dirs, DirArg{Path: p, Mode: m})
		rm.Paths = append(rm.Paths, p)
	}
	b, _ := json.Marshal(struct {
		DirAddArgs
		DirRemoveArgs
	}{add, rm})
	return b
}

func addDirs(t *testing.T, k *dirKind, paths ...string) (DirAddResult, error) {
	t.Helper()
	raw, err := k.Add(t.Context(), payload(paths...))
	var res DirAddResult
	if err == nil {
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
	}
	return res, err
}

func removeDirs(t *testing.T, k *dirKind, paths ...string) (DirRemoveResult, error) {
	t.Helper()
	raw, err := k.Remove(t.Context(), payload(paths...))
	var res DirRemoveResult
	if err == nil {
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
	}
	return res, err
}

// wantCode checks the control error code and that the message holds want.
func wantCode(t *testing.T, err error, code, want string) {
	t.Helper()
	var ce *control.Error
	if !errors.As(err, &ce) {
		t.Fatalf("err %v, want a control error", err)
	}
	if ce.Code != code || !strings.Contains(ce.Message, want) {
		t.Errorf("err %q code %s, want %q code %s", ce.Message, ce.Code, want, code)
	}
}

// listPaths returns the list lines as "path role".
func listPaths(t *testing.T, k *dirKind) []string {
	t.Helper()
	var out []string
	for _, d := range dirLines(t, k) {
		out = append(out, d.Path+" "+d.Role)
	}
	return out
}

func logLines(e *dirEnv) []string {
	s := strings.TrimSpace(e.log.String())
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func TestDirRecord(t *testing.T) {
	e := newDirEnv(t)
	inner := e.dir(t, "src/app/sub")
	other := e.dir(t, "w/other")
	k := e.kind(inner, other)
	k.record(t.Context(), "c")
	if k.state != recordDone || k.pid != 42 || k.mntNS != 7 {
		t.Fatalf("state %d pid %d ns %d", k.state, k.pid, k.mntNS)
	}
	// Only the dirs with a mount of their own: the project dir and other.
	want := []dirmount.Item{{Path: e.proj}, {Path: other}}
	if len(e.m.reqs) != 1 || e.m.reqs[0].Op != dirmount.OpRecord || e.m.reqs[0].Pid != 42 || !reflect.DeepEqual(e.m.reqs[0].Items, want) {
		t.Errorf("record request %+v", e.m.reqs)
	}
	wantLog := []string{
		"dir record: pid=42 mnt_ns=7",
		"dir record: " + e.proj + " mount=401",
		"dir record: " + other + " mount=402",
	}
	if got := logLines(e); !reflect.DeepEqual(got, wantLog) {
		t.Errorf("log %q, want %q", got, wantLog)
	}
	select {
	case <-k.recordDone:
	default:
		t.Error("recordDone not closed")
	}
}

// An added dir that contains the project dir replaces the project mount.
// The record asks only for the added dir.
func TestDirRecordProjectInsideAddedDir(t *testing.T) {
	e := newDirEnv(t)
	outer := filepath.Join(e.home, "src")
	k := e.kind(outer)
	k.record(t.Context(), "c")
	if len(e.m.reqs) != 1 || !reflect.DeepEqual(e.m.reqs[0].Items, []dirmount.Item{{Path: outer}}) {
		t.Errorf("record request %+v", e.m.reqs)
	}
}

// The record step waits until the container runs.
func TestDirRecordWaitsForTheContainer(t *testing.T) {
	e := newDirEnv(t)
	calls := 0
	e.plat.pid = func(context.Context, string) (int, error) {
		calls++
		if calls < 3 {
			return 0, nil
		}
		return 42, nil
	}
	e.plat.poll = 1
	k := e.kind()
	k.record(t.Context(), "c")
	if calls != 3 || k.state != recordDone {
		t.Errorf("calls %d state %d", calls, k.state)
	}

	// A podman error is retried.
	e = newDirEnv(t)
	calls = 0
	e.plat.pid = func(context.Context, string) (int, error) {
		calls++
		if calls == 1 {
			return 0, errors.New("inspect: hiccup")
		}
		return 42, nil
	}
	e.plat.poll = 1
	k = e.kind()
	k.record(t.Context(), "c")
	if calls != 2 || k.state != recordDone {
		t.Errorf("calls %d state %d log %q", calls, k.state, e.log.String())
	}

	// A container that ends first leaves no record, only a log line.
	e = newDirEnv(t)
	e.plat.pid = func(context.Context, string) (int, error) { return 0, nil }
	e.plat.poll = 1
	k = e.kind()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	k.record(ctx, "c")
	if got := logLines(e); len(e.m.reqs) != 0 || k.state != recordPending || !reflect.DeepEqual(got, []string{"dir record: cancelled, the container ended"}) {
		t.Errorf("reqs %v state %d log %q", e.m.reqs, k.state, got)
	}
}

// Without a helper the record does not run and asks podman nothing.
func TestDirRecordNoHelper(t *testing.T) {
	e := newDirEnv(t)
	e.plat.runner = nil
	e.plat.pid = func(context.Context, string) (int, error) {
		t.Error("pid asked")
		return 42, nil
	}
	e.plat.rootless = func(context.Context) (bool, error) {
		t.Error("rootless asked")
		return true, nil
	}
	k := e.kind()
	k.record(t.Context(), "c")
	if got := logLines(e); !reflect.DeepEqual(got, []string{"dir record: skipped, the dir mount helper is not built in"}) {
		t.Errorf("log %q", got)
	}
	_, err := addDirs(t, k, e.dir(t, "w/a"))
	wantCode(t, err, control.CodeFailed, "the dir mount helper is not built in")
}

func TestDirRecordFailures(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(e *dirEnv)
		state  recordState
		log    string
		change string
	}{
		{"rootful", func(e *dirEnv) {
			e.plat.rootless = func(context.Context) (bool, error) { return false, nil }
		}, recordRootful, "dir record: skipped, podman runs rootful", "only with rootless podman. Start a new session with --add-dir"},
		{"podman info fails", func(e *dirEnv) {
			e.plat.rootless = func(context.Context) (bool, error) { return false, errors.New("podman info: boom") }
		}, recordFailed, "dir record: failed: podman info: boom", "Start a new session to change dirs"},
		{"pid fails", func(e *dirEnv) {
			e.plat.pid = func(context.Context, string) (int, error) { return 0, errors.New("inspect: boom") }
			e.plat.poll = 1
		}, recordFailed, "dir record: failed: inspect: boom", "Start a new session to change dirs"},
		{"helper error", func(e *dirEnv) {
			e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){
				dirmount.OpRecord: func(dirmount.Request) (dirmount.Result, error) { return dirmount.Result{}, dirmount.ErrTimeout },
			}
		}, recordFailed, "dir record: failed: " + dirmount.ErrTimeout.Error(), "Start a new session to change dirs"},
		{"helper fails", func(e *dirEnv) {
			e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){
				dirmount.OpRecord: func(dirmount.Request) (dirmount.Result, error) {
					return dirmount.Result{Err: "setns: operation not permitted"}, nil
				},
			}
		}, recordFailed, "dir record: failed: setns: operation not permitted", "Start a new session to change dirs"},
		{"missing call", func(e *dirEnv) {
			e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){
				dirmount.OpRecord: func(dirmount.Request) (dirmount.Result, error) {
					return dirmount.Result{Err: "statmount: not implemented", MissingCall: "statmount"}, nil
				},
			}
		}, recordFailed, "dir record: failed: statmount: not implemented", "the kernel lacks the call statmount. Changing dirs in a running session needs Linux 6.8"},
		{"not built in", func(e *dirEnv) {
			e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){
				dirmount.OpRecord: func(dirmount.Request) (dirmount.Result, error) { return dirmount.Result{}, dirmount.ErrNotBuiltIn },
			}
		}, recordFailed, "dir record: failed: " + dirmount.ErrNotBuiltIn.Error(), "the dir mount helper is not built in, so this session cannot change dirs"},
		{"share covers the copy", func(e *dirEnv) {
			e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){
				dirmount.OpRecord: func(dirmount.Request) (dirmount.Result, error) {
					return dirmount.Result{}, fmt.Errorf("%w: share / covers /home/core", dirmount.ErrShared)
				},
			}
		}, recordFailed, "dir record: failed: " + dirmount.ErrShared.Error() + ": share / covers /home/core", dirmount.ErrShared.Error()},
		{"copy fails its check", func(e *dirEnv) {
			e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){
				dirmount.OpRecord: func(dirmount.Request) (dirmount.Result, error) { return dirmount.Result{}, dirmount.ErrCopy },
			}
		}, recordFailed, "dir record: failed: " + dirmount.ErrCopy.Error(), "Start a new session to change dirs"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newDirEnv(t)
			added := e.dir(t, "w/a")
			tc.setup(e)
			k := e.kind(added)
			k.record(t.Context(), "c")
			if k.state != tc.state {
				t.Errorf("state %d, want %d", k.state, tc.state)
			}
			if got := logLines(e); len(got) != 1 || got[0] != tc.log {
				t.Errorf("log %q, want %q", got, tc.log)
			}
			e.log.Reset()
			e.m.reqs = nil
			_, err := addDirs(t, k, e.dir(t, "w/b"))
			wantCode(t, err, control.CodeFailed, tc.change)
			_, err = removeDirs(t, k, added)
			wantCode(t, err, control.CodeFailed, tc.change)
			if tc.name == "missing call" && strings.Contains(err.Error(), "new session") {
				t.Errorf("missing call says to start a new session: %v", err)
			}
			if len(e.m.reqs) != 0 {
				t.Errorf("helper ran: %+v", e.m.reqs)
			}
			reason := map[recordState]string{recordRootful: "rootful", recordFailed: "no-record"}[tc.state]
			switch tc.name {
			case "missing call":
				reason = "missing-call"
			case "not built in":
				reason = "no-helper"
			case "share covers the copy":
				reason = "helper-shared"
			}
			want := []string{
				"control: fail add dir " + filepath.Join(e.home, "w/b") + " reason=" + reason,
				"control: fail remove dir " + added + " reason=" + reason,
			}
			if got := logLines(e); !reflect.DeepEqual(got, want) {
				t.Errorf("log %q, want %q", got, want)
			}
			// list dir works.
			if got := listPaths(t, k); len(got) != 2 {
				t.Errorf("list %v", got)
			}
		})
	}
}

// A start dir whose id the record could not read cannot be removed.
func TestDirRecordNoMountID(t *testing.T) {
	e := newDirEnv(t)
	a := e.dir(t, "w/a")
	b := e.dir(t, "w/b")
	e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){
		dirmount.OpRecord: func(req dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{MntNS: 7, Items: []dirmount.ItemResult{
				{Path: e.proj, State: dirmount.StateRecorded, MountID: 1},
				{Path: a, State: dirmount.StateFailed, Err: "not a mount root"},
				{Path: b, State: dirmount.StateRecorded, MountID: 3},
			}}, nil
		},
	}
	k := e.kind(a, b)
	k.record(t.Context(), "c")
	if k.state != recordDone {
		t.Fatalf("state %d", k.state)
	}
	if !strings.Contains(e.log.String(), "dir record: "+a+" no mount id: not a mount root\n") {
		t.Errorf("log %q", e.log.String())
	}
	e.m.answer = nil
	e.m.reqs = nil
	_, err := removeDirs(t, k, a)
	wantCode(t, err, control.CodeFailed, "could not read the mount id of ~/w/a at start. Start a new session without it")
	// The other start dir is removed by its id.
	if _, err := removeDirs(t, k, b); err != nil {
		t.Fatal(err)
	}
	if got := e.m.reqs; len(got) != 1 || !reflect.DeepEqual(got[0].Items, []dirmount.Item{{Path: b, MountID: 3}}) {
		t.Errorf("detach %+v", got)
	}
	if got := listPaths(t, k); !reflect.DeepEqual(got, []string{"~/src/app project", "~/w/a added"}) {
		t.Errorf("list %v", got)
	}
}

func TestDirChangeBeforeTheContainerRuns(t *testing.T) {
	e := newDirEnv(t)
	e.running = false
	k := e.kind()
	_, err := addDirs(t, k, e.dir(t, "w/a"))
	wantCode(t, err, control.CodeFailed, "the container does not run")
	_, err = removeDirs(t, k, e.dir(t, "w/a"))
	wantCode(t, err, control.CodeFailed, "the container does not run")
	if !strings.Contains(e.log.String(), "reason=no-container") {
		t.Errorf("log %q", e.log.String())
	}

	// While the record still runs, the session is starting.
	e.running = true
	_, err = addDirs(t, k, e.dir(t, "w/a"))
	wantCode(t, err, control.CodeFailed, "the session is starting")
	if !strings.Contains(e.log.String(), "reason=starting") {
		t.Errorf("log %q", e.log.String())
	}
	if len(e.m.reqs) != 0 {
		t.Errorf("helper ran: %+v", e.m.reqs)
	}
}

// The container check of add and remove has its own short timeout.
func TestDirChangeContainerCheckTimeout(t *testing.T) {
	e := newDirEnv(t)
	k := e.recorded(t)
	var got []time.Duration
	k.cfg.Container = func(ctx context.Context) (string, error) {
		d, ok := ctx.Deadline()
		if !ok {
			t.Error("the container check has no deadline")
		}
		got = append(got, time.Until(d))
		return "c", nil
	}
	_, _ = addDirs(t, k, e.dir(t, "w/a"))
	_, _ = removeDirs(t, k, e.dir(t, "w/a"))
	if len(got) != 2 {
		t.Fatalf("%d container checks, want 2", len(got))
	}
	for _, d := range got {
		if d > containerCheckTimeout {
			t.Errorf("container check deadline in %v, want at most %v", d, containerCheckTimeout)
		}
	}
}

func TestDirChangeWithoutHelper(t *testing.T) {
	e := newDirEnv(t)
	e.plat.runner = nil
	k := e.kind()
	k.record(t.Context(), "c")
	_, err := addDirs(t, k, e.dir(t, "w/a"))
	wantCode(t, err, control.CodeFailed, "the dir mount helper is not built in")
	_, err = removeDirs(t, k, e.dir(t, "w/a"))
	wantCode(t, err, control.CodeFailed, "the dir mount helper is not built in")
}

func TestDirAddOverlaps(t *testing.T) {
	e := newDirEnv(t)
	inProj := e.dir(t, "src/app/sub")
	shared := e.dir(t, "src/shared")
	inShared := e.dir(t, "src/shared/lib")
	fresh := e.dir(t, "w/new")
	freshInner := e.dir(t, "w/new/inner")
	outer := filepath.Join(e.home, "src")
	k := e.recorded(t, shared)

	tests := []struct {
		name string
		path string
		want DirAddItem
	}{
		{"equal to the project dir", e.proj, DirAddItem{Mode: "rw", Outcome: DirOutcomeProject, Hint: false}},
		{"equal to an added dir", shared, DirAddItem{Mode: "rw", Outcome: DirOutcomeSame, Hint: true}},
		{"inside the project dir", inProj, DirAddItem{Mode: "rw", Outcome: DirOutcomeCovered, By: "~/src/app", Hint: true}},
		{"inside an added dir", inShared, DirAddItem{Mode: "rw", Outcome: DirOutcomeCovered, By: "~/src/shared", Hint: true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e.log.Reset()
			res, err := addDirs(t, k, tc.path)
			if err != nil {
				t.Fatal(err)
			}
			tc.want.Path, tc.want.Abs = e.tilde(tc.path), tc.path
			if len(res.Dirs) != 1 || res.Dirs[0] != tc.want {
				t.Errorf("got %+v, want %+v", res.Dirs, tc.want)
			}
			by := tc.path
			if tc.want.Outcome == DirOutcomeCovered {
				by = filepath.Join(e.home, strings.TrimPrefix(tc.want.By, "~/"))
			}
			if got := logLines(e); !reflect.DeepEqual(got, []string{"control: add dir " + tc.path + " mode=rw covered-by=" + by}) {
				t.Errorf("log %q", got)
			}
			if len(e.m.reqs) != 0 {
				t.Errorf("helper ran: %+v", e.m.reqs)
			}
			if got := listPaths(t, k); !reflect.DeepEqual(got, []string{"~/src/app project", "~/src/shared added"}) {
				t.Errorf("list %v", got)
			}
		})
	}

	// A new dir, a path inside it in the same command, the same path twice
	// and a dir that contains the project dir. Only the first and the last
	// get a mount.
	e.log.Reset()
	res, err := addDirs(t, k, fresh, freshInner, fresh, outer)
	if err != nil {
		t.Fatal(err)
	}
	want := []DirAddItem{
		{Path: "~/w/new", Abs: fresh, Mode: "rw", Outcome: DirOutcomeMounted, Hint: true},
		{Path: "~/w/new/inner", Abs: freshInner, Mode: "rw", Outcome: DirOutcomeCovered, By: "~/w/new", Hint: true},
		{Path: "~/w/new", Abs: fresh, Mode: "rw", Outcome: DirOutcomeSame, Hint: true},
		{Path: "~/src", Abs: outer, Mode: "rw", Outcome: DirOutcomeMounted, Hint: true},
	}
	if !reflect.DeepEqual(res.Dirs, want) {
		t.Errorf("got %+v\nwant %+v", res.Dirs, want)
	}
	if len(e.m.reqs) != 1 {
		t.Fatalf("helper runs %+v", e.m.reqs)
	}
	req := e.m.reqs[0]
	if req.Op != dirmount.OpAttach || req.Pid != 42 || req.MntNS != 7 || !reflect.DeepEqual(req.Items, []dirmount.Item{{Path: fresh}, {Path: outer}}) {
		t.Errorf("attach %+v", req)
	}
	wantLog := []string{
		"control: add dir " + fresh + " mode=rw mount=403",
		"control: add dir " + freshInner + " mode=rw covered-by=" + fresh,
		"control: add dir " + fresh + " mode=rw covered-by=" + fresh,
		"control: add dir " + outer + " mode=rw mount=404",
	}
	if got := logLines(e); !reflect.DeepEqual(got, wantLog) {
		t.Errorf("log %q\nwant %q", got, wantLog)
	}
	wantList := []string{"~/src/app project", "~/src/shared added", "~/w/new added", "~/src added"}
	if got := listPaths(t, k); !reflect.DeepEqual(got, wantList) {
		t.Errorf("list %v", got)
	}
	if n, ok := k.Count(); n != 3 || !ok {
		t.Errorf("count %d", n)
	}
	// The line holds the unescaped path too.
	if got := dirLines(t, k)[2].Abs; got != fresh {
		t.Errorf("abs %q", got)
	}
}

func TestDirAddChecks(t *testing.T) {
	e := newDirEnv(t)
	k := e.recorded(t)
	ok := e.dir(t, "w/ok")

	// A refused dir is a bad argument, as at start. Nothing is mounted,
	// also not the good path before it.
	_, err := addDirs(t, k, ok, e.dir(t, ".ssh"))
	wantCode(t, err, control.CodeUsage, "refusing add dir "+filepath.Join(e.home, ".ssh")+", it overlaps")
	_, err = addDirs(t, k, e.dir(t, ".config/stillsuit/x"))
	wantCode(t, err, control.CodeUsage, "refusing add dir")
	// : or , in the path.
	_, err = addDirs(t, k, ok, e.dir(t, "w/a:b"))
	wantCode(t, err, control.CodeFailed, "contains ':' or ','")
	_, err = addDirs(t, k, e.dir(t, "w/a,b"))
	wantCode(t, err, control.CodeFailed, "contains ':' or ','")
	// A bad payload.
	_, err = k.Add(t.Context(), json.RawMessage(`{`))
	wantCode(t, err, control.CodeUsage, "bad add dir payload")
	_, err = k.Add(t.Context(), payload("rel/path"))
	wantCode(t, err, control.CodeUsage, "not a clean absolute path")
	_, err = k.Add(t.Context(), payload(ok+"/../ok"))
	wantCode(t, err, control.CodeUsage, "not a clean absolute path")

	if len(e.m.reqs) != 0 {
		t.Errorf("helper ran: %+v", e.m.reqs)
	}
	want := []string{
		"control: fail add dir " + ok + " " + filepath.Join(e.home, ".ssh") + " reason=refused",
		"control: fail add dir " + filepath.Join(e.home, ".config/stillsuit/x") + " reason=refused",
		"control: fail add dir " + ok + " " + filepath.Join(e.home, "w/a:b") + " reason=bad-path",
		"control: fail add dir " + filepath.Join(e.home, "w/a,b") + " reason=bad-path",
		"control: fail add dir reason=bad-request",
		"control: fail add dir reason=bad-request",
		"control: fail add dir reason=bad-request",
	}
	if got := logLines(e); !reflect.DeepEqual(got, want) {
		t.Errorf("log %q\nwant %q", got, want)
	}
	if got := listPaths(t, k); !reflect.DeepEqual(got, []string{"~/src/app project"}) {
		t.Errorf("list %v", got)
	}
}

// The record reads the machine shares once for the session.
func TestDirAddMachineShares(t *testing.T) {
	e := newDirEnv(t)
	shares := []string{filepath.Join(e.home, "src")}
	reads := 0
	e.plat.runner = nil
	e.plat.machine = func(context.Context) ([]string, dirmount.Runner, error) {
		reads++
		return shares, e.m, nil
	}
	k := e.recorded(t)

	if _, err := addDirs(t, k, e.dir(t, "src/lib")); err != nil {
		t.Fatal(err)
	}
	outside := e.dir(t, "w/out")
	_, err := addDirs(t, k, e.dir(t, "src/lib2"), outside)
	wantCode(t, err, control.CodeFailed, "the podman machine does not share ~/w/out at the same path. A new share needs a restart of the machine")
	if _, err := addDirs(t, k, e.dir(t, "src/lib3")); err != nil {
		t.Fatal(err)
	}
	if reads != 1 || len(e.m.reqs) != 2 {
		t.Errorf("share reads %d helper runs %+v", reads, e.m.reqs)
	}
	if !strings.Contains(e.log.String(), "reason=machine-share") {
		t.Errorf("log has no reason=machine-share: %q", e.log.String())
	}
	if got := listPaths(t, k); !reflect.DeepEqual(got, []string{"~/src/app project", "~/src/lib added", "~/src/lib3 added"}) {
		t.Errorf("list %v", got)
	}

	// A failed read fails the record before the helper runs, and every
	// add and remove fails closed. Without the shares the runner cannot
	// check its copy in the machine.
	e = newDirEnv(t)
	e.plat.runner = nil
	e.plat.machine = func(context.Context) ([]string, dirmount.Runner, error) {
		return nil, nil, errors.New("stillsuit cannot read the shares of the podman machine from /m/x.json: no Mounts list")
	}
	k = e.kind()
	k.record(t.Context(), "c")
	if got := logLines(e); k.state != recordFailed || !reflect.DeepEqual(got, []string{"dir record: failed: stillsuit cannot read the shares of the podman machine from /m/x.json: no Mounts list"}) {
		t.Errorf("state %d log %q", k.state, got)
	}
	e.log.Reset()
	_, err = addDirs(t, k, e.dir(t, "src/lib"))
	wantCode(t, err, control.CodeFailed, "/m/x.json")
	_, err = addDirs(t, k, e.proj)
	wantCode(t, err, control.CodeFailed, "/m/x.json")
	_, err = removeDirs(t, k, e.proj)
	wantCode(t, err, control.CodeFailed, "/m/x.json")
	if len(e.m.reqs) != 0 || strings.Count(e.log.String(), "reason=machine-config") != 3 {
		t.Errorf("helper runs %+v log %q", e.m.reqs, e.log.String())
	}
}

func TestDirAddFailures(t *testing.T) {
	type answer = func(dirmount.Request) (dirmount.Result, error)
	tests := []struct {
		name    string
		answer  answer
		code    string
		msg     string
		reason  string
		stays   []string // relative to home
		logStay []string
		// clone puts the project dir inside ~/w/a and adds ~/w/a as ro,
		// so its attach asks for a project clone. The record gives the
		// project dir 401.
		clone bool
		// projID and under are the ids the project dir and the entry of
		// ~/w/a have after the failed add, for a clone case.
		projID, under uint64
	}{
		{"undo of a failed mount", func(req dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{MntNS: 7, Items: []dirmount.ItemResult{
				{Path: req.Items[0].Path, State: dirmount.StateUndone},
				{Path: req.Items[1].Path, State: dirmount.StateFailed, Err: "a symlink on the way"},
				{Path: req.Items[2].Path, State: dirmount.StateSkipped},
			}}, nil
		}, control.CodeFailed, "add dir ~/w/b failed: a symlink on the way", "mount", nil, nil, false, 0, 0},
		{"failed undo", func(req dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{MntNS: 7, Items: []dirmount.ItemResult{
				{Path: req.Items[0].Path, State: dirmount.StateMounted, MountID: 501, Err: "detach: busy"},
				{Path: req.Items[1].Path, State: dirmount.StateFailed, Err: "a symlink on the way"},
				{Path: req.Items[2].Path, State: dirmount.StateSkipped},
			}}, nil
		}, control.CodeFailed, "~/w/a stays mounted, the undo failed: detach: busy", "mount", []string{"w/a"}, []string{"control: add dir HOME/w/a mode=rw mount=501"}, false, 0, 0},
		{"clone undone after a later mount fails", func(req dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{MntNS: 7, Items: []dirmount.ItemResult{
				{Path: req.Items[0].Path, State: dirmount.StateUndone},
				{Path: req.Items[1].Path, State: dirmount.StateFailed, Err: "a symlink on the way"},
				{Path: req.Items[2].Path, State: dirmount.StateSkipped},
			}}, nil
		}, control.CodeFailed, "add dir ~/w/b failed: a symlink on the way", "mount", nil, nil, true, 401, 0},
		{"clone stays with a clone id", func(req dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{MntNS: 7, Items: []dirmount.ItemResult{
				{Path: req.Items[0].Path, State: dirmount.StateMounted, MountID: 501, ProjectMountID: 502, Err: "detach: busy"},
				{Path: req.Items[1].Path, State: dirmount.StateFailed, Err: "a symlink on the way"},
				{Path: req.Items[2].Path, State: dirmount.StateSkipped},
			}}, nil
		}, control.CodeFailed, "~/w/a stays mounted, the undo failed: detach: busy", "mount", []string{"w/a"}, []string{"control: add dir HOME/w/a mode=ro mount=501"}, true, 502, 401},
		{"clone stays with no clone id", func(req dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{MntNS: 7, Items: []dirmount.ItemResult{
				{Path: req.Items[0].Path, State: dirmount.StateMounted, MountID: 501, Err: "detach: busy"},
				{Path: req.Items[1].Path, State: dirmount.StateFailed, Err: "a symlink on the way"},
				{Path: req.Items[2].Path, State: dirmount.StateSkipped},
			}}, nil
		}, control.CodeFailed, "~/w/a stays mounted, the undo failed: detach: busy. The project dir is read-only until you remove it", "mount", []string{"w/a"}, []string{"control: add dir HOME/w/a mode=ro mount=501"}, true, 401, 0},
		{"helper timeout", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{}, dirmount.ErrTimeout
		}, control.CodeFailed, "ran out of time", "helper-timeout", nil, nil, false, 0, 0},
		{"helper fails", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{Err: "mount namespace 9 is not the recorded 7"}, nil
		}, control.CodeFailed, "mount namespace 9 is not the recorded 7", "helper", nil, nil, false, 0, 0},
		{"missing call", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{Err: "open_tree: not implemented", MissingCall: "open_tree"}, nil
		}, control.CodeFailed, "the kernel lacks the call open_tree", "missing-call", nil, nil, false, 0, 0},
		{"incomplete answer", func(req dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{MntNS: 7}, nil
		}, control.CodeFailed, "incomplete answer", "mount", nil, nil, false, 0, 0},
		{"not built in", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{}, fmt.Errorf("%w for the arch aarch64 of the podman machine", dirmount.ErrNotBuiltIn)
		}, control.CodeFailed, "the dir mount helper is not built in for the arch aarch64 of the podman machine, so this session cannot change dirs", "no-helper", nil, nil, false, 0, 0},
		{"copy fails its check", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{}, dirmount.ErrCopy
		}, control.CodeFailed, dirmount.ErrCopy.Error() + ". Nothing changed", "helper-copy", nil, nil, false, 0, 0},
		{"copy timeout", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{}, dirmount.ErrCopyTimeout
		}, control.CodeFailed, dirmount.ErrCopyTimeout.Error() + ". Nothing changed. Try again", "helper-copy-timeout", nil, nil, false, 0, 0},
		{"share covers the copy", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{}, fmt.Errorf("%w: share /var covers /var/home/core", dirmount.ErrShared)
		}, control.CodeFailed, dirmount.ErrShared.Error() + ": share /var covers /var/home/core. Nothing changed", "helper-shared", nil, nil, false, 0, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newDirEnv(t)
			a, b, c := e.dir(t, "w/a"), e.dir(t, "w/b"), e.dir(t, "w/c")
			first := a
			if tc.clone {
				e.proj = e.dir(t, "w/a/app")
				first = a + ":ro"
			}
			k := e.recorded(t)
			e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){dirmount.OpAttach: tc.answer}
			_, err := addDirs(t, k, first, b, c)
			wantCode(t, err, tc.code, strings.ReplaceAll(tc.msg, "HOME", e.home))
			want := []string{e.tilde(e.proj) + " project"}
			for _, s := range tc.stays {
				want = append(want, "~/"+s+" added")
			}
			if got := listPaths(t, k); !reflect.DeepEqual(got, want) {
				t.Errorf("list %v, want %v", got, want)
			}
			var wantLog []string
			for _, l := range tc.logStay {
				wantLog = append(wantLog, strings.ReplaceAll(l, "HOME", e.home))
			}
			wantLog = append(wantLog, "control: fail add dir "+a+" "+b+" "+c+" reason="+tc.reason)
			if got := logLines(e); !reflect.DeepEqual(got, wantLog) {
				t.Errorf("log %q\nwant %q", got, wantLog)
			}
			if tc.clone {
				checkFailedClone(t, e, k, err, a, tc.projID, tc.under, len(tc.stays) != 0)
			}
		})
	}
}

// checkFailedClone checks the project dir after a failed add of the ro dir
// a with a project clone. The project dir has the id of the newest mount on
// top of it, and a later remove of a gives the id from before back.
func checkFailedClone(t *testing.T, e *dirEnv, k *dirKind, err error, a string, projID, under uint64, stays bool) {
	t.Helper()
	readOnly := strings.Contains(err.Error(), "The project dir is read-only")
	if got := k.entries[0].mountID; got != projID {
		t.Errorf("project id %d, want %d", got, projID)
	}
	e.m.answer = nil
	e.m.reqs = nil
	if !stays {
		if len(k.entries) != 1 || readOnly {
			t.Errorf("entries %+v, err %v", k.entries, err)
		}
		// A new add clones the project mount of the record.
		if _, err := addDirs(t, k, a+":ro"); err != nil {
			t.Fatal(err)
		}
		want := []dirmount.Item{{Path: a, ReadOnly: true, Project: &dirmount.Project{Path: e.proj, MountID: 401}}}
		if len(e.m.reqs) != 1 || !reflect.DeepEqual(e.m.reqs[0].Items, want) {
			t.Errorf("attach %+v", e.m.reqs)
		}
		return
	}
	// With a clone the entry holds the clone id, without one the project
	// dir keeps its id.
	clone := uint64(0)
	if under != 0 {
		clone = projID
	}
	if len(k.entries) != 2 || k.entries[1].under != under || k.entries[1].clone != clone {
		t.Errorf("entries %+v", k.entries)
	}
	if readOnly != (under == 0) {
		t.Errorf("err %v", err)
	}
	if _, err := removeDirs(t, k, a); err != nil {
		t.Fatal(err)
	}
	if len(e.m.reqs) != 1 || !reflect.DeepEqual(e.m.reqs[0].Items, []dirmount.Item{{Path: a, MountID: 501}}) {
		t.Errorf("detach %+v", e.m.reqs)
	}
	if got := k.entries[0].mountID; got != 401 || len(k.entries) != 1 {
		t.Errorf("project id %d after the remove, entries %+v", got, k.entries)
	}
}

func TestDirRemove(t *testing.T) {
	e := newDirEnv(t)
	a := e.dir(t, "w/a")
	ab := e.dir(t, "w/a/b")
	abc := e.dir(t, "w/a/b/c")
	other := e.dir(t, "w/other")
	k := e.recorded(t, a, ab, abc, other)
	// The record gave the project dir 401, a 402 and other 403.
	if got := listPaths(t, k); !reflect.DeepEqual(got, []string{"~/src/app project", "~/w/a added", "~/w/a/b added", "~/w/a/b/c added", "~/w/other added"}) {
		t.Fatalf("list %v", got)
	}
	added := e.dir(t, "x/new")
	if _, err := addDirs(t, k, added); err != nil {
		t.Fatal(err)
	}
	e.log.Reset()
	e.m.reqs = nil

	// Removing an outer --add-dir dir drops the dirs inside it. Removed in
	// the order given, the mount is gone already for other.
	e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){
		dirmount.OpDetach: func(req dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{MntNS: 7, Items: []dirmount.ItemResult{
				{Path: req.Items[0].Path, State: dirmount.StateRemoved},
				{Path: req.Items[1].Path, State: dirmount.StateGone},
				{Path: req.Items[2].Path, State: dirmount.StateRemoved},
			}}, nil
		},
	}
	res, err := removeDirs(t, k, added, other, a)
	if err != nil {
		t.Fatal(err)
	}
	want := []DirRemoveItem{
		{Path: "~/x/new"},
		{Path: "~/w/other", Gone: true},
		{Path: "~/w/a", Dropped: []string{"~/w/a/b", "~/w/a/b/c"}},
	}
	if !reflect.DeepEqual(res.Dirs, want) {
		t.Errorf("got %+v\nwant %+v", res.Dirs, want)
	}
	wantItems := []dirmount.Item{{Path: added, MountID: 404}, {Path: other, MountID: 403}, {Path: a, MountID: 402}}
	if len(e.m.reqs) != 1 || e.m.reqs[0].Op != dirmount.OpDetach || e.m.reqs[0].MntNS != 7 || !reflect.DeepEqual(e.m.reqs[0].Items, wantItems) {
		t.Errorf("detach %+v", e.m.reqs)
	}
	wantLog := []string{
		"control: remove dir " + added + " mount=404",
		"control: remove dir " + other + " mount=403 gone",
		"control: remove dir " + a + " mount=402",
	}
	if got := logLines(e); !reflect.DeepEqual(got, wantLog) {
		t.Errorf("log %q\nwant %q", got, wantLog)
	}
	if got := listPaths(t, k); !reflect.DeepEqual(got, []string{"~/src/app project"}) {
		t.Errorf("list %v", got)
	}
	if n, ok := k.Count(); n != 0 || ok {
		t.Errorf("count %d", n)
	}
}

// An inner dir in the same command as its outer dir: after the outer it is
// dropped already, before the outer it is refused.
func TestDirRemoveInnerWithOuter(t *testing.T) {
	e := newDirEnv(t)
	a := e.dir(t, "w/a")
	ab := e.dir(t, "w/a/b")
	k := e.recorded(t, a, ab)
	_, err := removeDirs(t, k, ab, a)
	wantCode(t, err, control.CodeFailed, "~/w/a/b has no mount of its own, it is inside ~/w/a")
	res, err := removeDirs(t, k, a, ab)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dirs) != 1 || !reflect.DeepEqual(res.Dirs[0].Dropped, []string{"~/w/a/b"}) {
		t.Errorf("got %+v", res.Dirs)
	}
}

// A dir from --add-dir inside an outer dir that is still mounted after the
// remove keeps its line.
func TestDirRemoveKeepsCoveredLine(t *testing.T) {
	e := newDirEnv(t)
	a := e.dir(t, "w/a")
	ab := e.dir(t, "w/a/b")
	k := e.recorded(t, a, ab)
	if _, err := addDirs(t, k, filepath.Join(e.home, "w")); err != nil {
		t.Fatal(err)
	}
	// a lies under w now.
	_, err := removeDirs(t, k, a)
	wantCode(t, err, control.CodeFailed, "~/w/a lies under ~/w. Remove ~/w first")
	res, err := removeDirs(t, k, filepath.Join(e.home, "w"))
	if err != nil || len(res.Dirs) != 1 || res.Dirs[0].Dropped != nil {
		t.Fatalf("res %+v err %v", res, err)
	}
	// Remove w first, then a in one command. b goes with a.
	if _, err := addDirs(t, k, filepath.Join(e.home, "w")); err != nil {
		t.Fatal(err)
	}
	res, err = removeDirs(t, k, filepath.Join(e.home, "w"), a)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Dirs) != 2 || res.Dirs[0].Dropped != nil || !reflect.DeepEqual(res.Dirs[1].Dropped, []string{"~/w/a/b"}) {
		t.Errorf("res %+v", res.Dirs)
	}
}

func TestDirRemoveRefusals(t *testing.T) {
	e := newDirEnv(t)
	inProj := e.dir(t, "src/app/sub")
	a := e.dir(t, "w/a")
	k := e.recorded(t, inProj, a)
	outerAdded := e.dir(t, "w")
	if _, err := addDirs(t, k, outerAdded); err != nil {
		t.Fatal(err)
	}
	e.log.Reset()
	e.m.reqs = nil
	tests := []struct {
		name  string
		paths []string
		code  string
		msg   string
		why   string
	}{
		{"project dir", []string{e.proj}, control.CodeFailed, "the project dir cannot be removed", "project"},
		{"no mount of its own", []string{inProj}, control.CodeFailed, "~/src/app/sub has no mount of its own, it is inside ~/src/app", "no-mount"},
		{"hidden", []string{a}, control.CodeFailed, "~/w/a lies under ~/w. Remove ~/w first", "hidden"},
		{"not an added dir", []string{e.dir(t, "x/y")}, control.CodeUsage, "~/x/y is not an added dir of this session", "not-found"},
		{"a path that is gone", []string{filepath.Join(e.home, "gone")}, control.CodeUsage, "~/gone is not an added dir", "not-found"},
		{"all or nothing", []string{outerAdded, e.proj}, control.CodeFailed, "the project dir cannot be removed", "project"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e.log.Reset()
			_, err := removeDirs(t, k, tc.paths...)
			wantCode(t, err, tc.code, tc.msg)
			if got := logLines(e); !reflect.DeepEqual(got, []string{"control: fail remove dir " + strings.Join(tc.paths, " ") + " reason=" + tc.why}) {
				t.Errorf("log %q", got)
			}
		})
	}
	if len(e.m.reqs) != 0 {
		t.Errorf("helper ran: %+v", e.m.reqs)
	}
	want := []string{"~/src/app project", "~/src/app/sub added", "~/w/a added", "~/w added"}
	if got := listPaths(t, k); !reflect.DeepEqual(got, want) {
		t.Errorf("list %v", got)
	}
}

// A dir from --add-dir that contains the project dir replaced the project
// mount at start. It cannot be removed.
func TestDirRemoveContainsProject(t *testing.T) {
	e := newDirEnv(t)
	outer := filepath.Join(e.home, "src")
	k := e.recorded(t, outer)
	_, err := removeDirs(t, k, outer)
	wantCode(t, err, control.CodeFailed, "~/src contains the project dir")
	if !strings.Contains(e.log.String(), "reason=contains-project") {
		t.Errorf("log %q", e.log.String())
	}
	// A dir added during the session that contains the project dir lies
	// on top of the project mount. It can be removed.
	e2 := newDirEnv(t)
	k2 := e2.recorded(t)
	if _, err := addDirs(t, k2, filepath.Join(e2.home, "src")); err != nil {
		t.Fatal(err)
	}
	if _, err := removeDirs(t, k2, filepath.Join(e2.home, "src")); err != nil {
		t.Fatal(err)
	}
}

func TestDirRemoveFailures(t *testing.T) {
	tests := []struct {
		name   string
		answer func(dirmount.Request) (dirmount.Result, error)
		msg    string
		reason string
		// removed are the dirs that lost their line, relative to home.
		removed []string
	}{
		{"failed detach in the middle", func(req dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{MntNS: 7, Items: []dirmount.ItemResult{
				{Path: req.Items[0].Path, State: dirmount.StateRemoved},
				{Path: req.Items[1].Path, State: dirmount.StateFailed, Err: "not the recorded mount"},
				{Path: req.Items[2].Path, State: dirmount.StateSkipped},
			}}, nil
		}, "remove dir ~/w/b failed: not the recorded mount. It and the dirs after it stay mounted", "detach", []string{"w/a"}},
		{"helper timeout", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{}, dirmount.ErrTimeout
		}, "ran out of time. Run remove dir again, a dir already detached is reported as gone", "helper-timeout", nil},
		{"missing call", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{Err: "statmount: not implemented", MissingCall: "statmount"}, nil
		}, "the kernel lacks the call statmount", "missing-call", nil},
		{"not built in", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{}, dirmount.ErrNotBuiltIn
		}, "the dir mount helper is not built in, so this session cannot change dirs", "no-helper", nil},
		{"copy fails its check", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{}, dirmount.ErrCopy
		}, dirmount.ErrCopy.Error() + ". Nothing changed", "helper-copy", nil},
		{"copy timeout", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{}, dirmount.ErrCopyTimeout
		}, dirmount.ErrCopyTimeout.Error() + ". Nothing changed", "helper-copy-timeout", nil},
		{"share covers the copy", func(dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{}, fmt.Errorf("%w: share / covers /home/core", dirmount.ErrShared)
		}, dirmount.ErrShared.Error() + ": share / covers /home/core. Nothing changed", "helper-shared", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newDirEnv(t)
			a, b, c := e.dir(t, "w/a"), e.dir(t, "w/b"), e.dir(t, "w/c")
			k := e.recorded(t, a, b, c)
			e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){dirmount.OpDetach: tc.answer}
			_, err := removeDirs(t, k, a, b, c)
			wantCode(t, err, control.CodeFailed, strings.ReplaceAll(tc.msg, "HOME", e.home))
			var wantLog []string
			want := []string{"~/src/app project"}
			for _, rel := range []string{"w/a", "w/b", "w/c"} {
				if slices.Contains(tc.removed, rel) {
					wantLog = append(wantLog, "control: remove dir "+filepath.Join(e.home, rel)+" mount=402")
					continue
				}
				want = append(want, "~/"+rel+" added")
			}
			wantLog = append(wantLog, "control: fail remove dir "+a+" "+b+" "+c+" reason="+tc.reason)
			if got := logLines(e); !reflect.DeepEqual(got, wantLog) {
				t.Errorf("log %q\nwant %q", got, wantLog)
			}
			if got := listPaths(t, k); !reflect.DeepEqual(got, want) {
				t.Errorf("list %v, want %v", got, want)
			}
		})
	}
}

// Text of the helper can hold a path that the agent controls. Its control
// characters are escaped in the message and the log.
func TestDirHelperTextEscaped(t *testing.T) {
	e := newDirEnv(t)
	a := e.dir(t, "w/a")
	e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){
		dirmount.OpRecord: func(req dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{MntNS: 7, Items: []dirmount.ItemResult{
				{Path: e.proj, State: dirmount.StateRecorded, MountID: 1},
				{Path: a, State: dirmount.StateFailed, Err: "not a mount root: /x\x1b[2J\ty"},
			}}, nil
		},
		dirmount.OpAttach: func(req dirmount.Request) (dirmount.Result, error) {
			return dirmount.Result{MntNS: 7, Items: []dirmount.ItemResult{
				{Path: req.Items[0].Path, State: dirmount.StateFailed, Err: "/x\x1b[2J\n y"},
			}}, nil
		},
	}
	k := e.kind(a)
	k.record(t.Context(), "c")
	if want := "dir record: " + a + " no mount id: not a mount root: /x\\x1b[2J y\n"; !strings.Contains(e.log.String(), want) {
		t.Errorf("log %q, want %q", e.log.String(), want)
	}
	b := e.dir(t, "w/b")
	_, err := addDirs(t, k, b)
	wantCode(t, err, control.CodeFailed, "add dir ~/w/b failed: /x\\x1b[2J y")
	if strings.ContainsRune(e.log.String(), 0x1b) || strings.ContainsRune(err.Error(), 0x1b) {
		t.Errorf("raw ESC in log %q or message %q", e.log.String(), err.Error())
	}

	// The error of a whole helper run. c has a mount to remove.
	c := e.dir(t, "w/c")
	delete(e.m.answer, dirmount.OpAttach)
	if _, err := addDirs(t, k, c); err != nil {
		t.Fatal(err)
	}
	runErr := func(dirmount.Request) (dirmount.Result, error) {
		return dirmount.Result{Err: "/x\x1b[2J y"}, nil
	}
	e.m.answer[dirmount.OpAttach] = runErr
	e.m.answer[dirmount.OpDetach] = runErr
	e.log.Reset()
	_, err = addDirs(t, k, b)
	wantCode(t, err, control.CodeFailed, "the dir mount helper failed: /x\\x1b[2J y")
	if got := logLines(e); !reflect.DeepEqual(got, []string{"control: fail add dir " + b + " reason=helper"}) {
		t.Errorf("log %q", got)
	}
	e.log.Reset()
	_, err = removeDirs(t, k, c)
	wantCode(t, err, control.CodeFailed, "the dir mount helper failed: /x\\x1b[2J y")
	if got := logLines(e); !reflect.DeepEqual(got, []string{"control: fail remove dir " + c + " reason=helper"}) {
		t.Errorf("log %q", got)
	}

	// A runner error holds the stderr of the helper.
	e.m.answer[dirmount.OpAttach] = func(dirmount.Request) (dirmount.Result, error) {
		return dirmount.Result{}, fmt.Errorf("%w: /x\x1b[2J y", dirmount.ErrCopy)
	}
	e.log.Reset()
	_, err = addDirs(t, k, b)
	wantCode(t, err, control.CodeFailed, dirmount.ErrCopy.Error()+": /x\\x1b[2J y. Nothing changed")
	if got := logLines(e); !reflect.DeepEqual(got, []string{"control: fail add dir " + b + " reason=helper-copy"}) {
		t.Errorf("log %q", got)
	}
}

// A change that runs when the request ends is finished.
func TestDirChangeFinishesAfterCancel(t *testing.T) {
	e := newDirEnv(t)
	k := e.recorded(t)
	a := e.dir(t, "w/a")
	e.m.held, e.m.release = make(chan struct{}), make(chan struct{})
	run := func(op func(context.Context, json.RawMessage) (json.RawMessage, error)) error {
		ctx, cancel := context.WithCancel(t.Context())
		errc := make(chan error, 1)
		go func() {
			_, err := op(ctx, payload(a))
			errc <- err
		}()
		<-e.m.held
		cancel()
		e.m.release <- struct{}{}
		return <-errc
	}

	if err := run(k.Add); err != nil {
		t.Fatalf("add: %v", err)
	}
	if got := listPaths(t, k); !reflect.DeepEqual(got, []string{"~/src/app project", "~/w/a added"}) {
		t.Errorf("list %v", got)
	}
	if got := logLines(e); !reflect.DeepEqual(got, []string{"control: add dir " + a + " mode=rw mount=402"}) {
		t.Errorf("log %q", got)
	}

	e.log.Reset()
	if err := run(k.Remove); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if got := listPaths(t, k); !reflect.DeepEqual(got, []string{"~/src/app project"}) {
		t.Errorf("list %v", got)
	}
	if got := logLines(e); !reflect.DeepEqual(got, []string{"control: remove dir " + a + " mount=402"}) {
		t.Errorf("log %q", got)
	}
}

// A path with odd characters is escaped in the list, the result and the
// log, and matches as written.
func TestDirEscapedPath(t *testing.T) {
	e := newDirEnv(t)
	k := e.recorded(t)
	odd := e.dir(t, "w/a b")
	res, err := addDirs(t, k, odd)
	if err != nil {
		t.Fatal(err)
	}
	if res.Dirs[0].Path != `~/w/a\x20b` || res.Dirs[0].Abs != odd {
		t.Errorf("got %+v", res.Dirs[0])
	}
	if !strings.Contains(e.log.String(), "control: add dir "+filepath.Join(e.home, `w/a\x20b`)+" mode=rw mount=") {
		t.Errorf("log %q", e.log.String())
	}
	if _, err := removeDirs(t, k, odd); err != nil {
		t.Fatal(err)
	}
}

// Start step 18 runs after the container starts. A failure goes to the
// session log and does not end the start. With rootful podman the helper
// does not run.
func TestRunDirRecordStep(t *testing.T) {
	tests := []struct {
		name   string
		r      *recorder
		events []string
		log    string
	}{
		{"recorded", &recorder{code: 7}, []string{"run", "dir rootless", "dir record", "stopping"}, "dir record: pid=4242 mnt_ns=4026531840\n"},
		{"failed", &recorder{code: 7, failAt: "dir record"}, []string{"run", "dir rootless", "dir record", "stopping"}, "dir record: failed: dir record failed\n"},
		{"rootful", &recorder{code: 7, rootful: true}, []string{"run", "dir rootless", "stopping"}, "dir record: skipped, podman runs rootful\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, err, stderr := doRun(t, tc.r, t.Context())
			if err != nil || code != 7 {
				t.Fatalf("code=%d err=%v", code, err)
			}
			i := indexOf(tc.r.events, "run")
			if got := tc.r.events[i : i+len(tc.events)]; !reflect.DeepEqual(got, tc.events) {
				t.Errorf("events %v, want %v", got, tc.events)
			}
			if !strings.Contains(tc.r.log.String(), tc.log) {
				t.Errorf("log has no %q:\n%s", tc.log, tc.r.log.String())
			}
			if strings.Contains(stderr, "dir record") {
				t.Errorf("stderr %q", stderr)
			}
		})
	}
	// A container that never runs gets no record, only the cancel line.
	// The start still ends.
	r := &recorder{containerStopped: true}
	if code, err, _ := doRun(t, r, t.Context()); err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if slices.Contains(r.events, "dir rootless") || strings.Count(r.log.String(), "dir record") != 1 || !strings.Contains(r.log.String(), "dir record: cancelled, the container ended\n") {
		t.Errorf("events %v log %q", r.events, r.log.String())
	}
}

// The record asks for the start dirs that have a mount of their own.
func TestRunDirRecordRequest(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	proj := t.TempDir()
	other := t.TempDir()
	code, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: proj,
		AddDirs:    []string{other, filepath.Join(other, ".")},
	})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	p, _ := filepath.EvalSymlinks(proj)
	o, _ := filepath.EvalSymlinks(other)
	want := []dirmount.Item{{Path: p}, {Path: o}}
	if len(r.dirRequests) != 1 || r.dirRequests[0].Pid != 4242 || !reflect.DeepEqual(r.dirRequests[0].Items, want) {
		t.Errorf("requests %+v", r.dirRequests)
	}
}

// stubPodmanScript puts a podman on PATH that runs body as sh.
func stubPodmanScript(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestPodmanRootless(t *testing.T) {
	for _, tc := range []struct {
		out  string
		want bool
		err  bool
	}{{"true", true, false}, {"false", false, false}, {"maybe", false, true}} {
		stubPodmanScript(t, `[ "$*" = "info --format {{.Host.Security.Rootless}}" ] || exit 9
echo `+tc.out+"\n")
		got, err := podmanRootless(t.Context())
		if got != tc.want || (err != nil) != tc.err {
			t.Errorf("%s: got %v err %v", tc.out, got, err)
		}
	}
	stubPodmanScript(t, "echo boom >&2; exit 125\n")
	if _, err := podmanRootless(t.Context()); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err %v", err)
	}
}

func TestContainerPid(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int
		err  bool
	}{
		{`[ "$*" = "container inspect --format {{.State.Running}} {{.State.Pid}} c1" ] || exit 9
echo "true 1234"`, 1234, false},
		{`echo "false 0"`, 0, false},
		{`echo "Error: no such container c1" >&2; exit 125`, 0, false},
		{`echo "Error: boom" >&2; exit 125`, 0, true},
		{`echo "true x"`, 0, true},
		{`echo ""`, 0, true},
	} {
		stubPodmanScript(t, tc.body+"\n")
		got, err := containerPid(t.Context(), "c1")
		if got != tc.want || (err != nil) != tc.err {
			t.Errorf("%q: got %d err %v", tc.body, got, err)
		}
	}
}

// writeMachine writes a fake machine config dir and a stub podman that
// names it for the machine of the default connection.
func writeMachine(t *testing.T, config string) (file string) {
	t.Helper()
	dir := t.TempDir()
	file = filepath.Join(dir, "dev.json")
	if config != "" {
		if err := os.WriteFile(file, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stubPodmanScript(t, `case "$*" in
"system connection list --format {{.Name}} {{.Default}}") printf 'podman-machine-default false\ndev true\ndev-root false\n' ;;
"machine inspect --format {{.ConfigDir.Path}} dev") echo '`+dir+`' ;;
*) echo "unexpected: $*" >&2; exit 9 ;;
esac
`)
	return file
}

func TestMachineShares(t *testing.T) {
	t.Setenv("CONTAINER_CONNECTION", "")
	file := writeMachine(t, `{"Name":"dev","Mounts":[
		{"Source":"/Users","Target":"/Users","Type":"virtiofs"},
		{"Source":"/private","Target":"/private"},
		{"Source":"/Volumes/data","Target":"/mnt/data"}
	]}`)
	m, err := activeMachine(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if m.name != "dev" {
		t.Errorf("name %q, want dev", m.name)
	}
	got := m.shares
	if want := []string{"/Users", "/private"}; !reflect.DeepEqual(got, want) {
		t.Errorf("shares %v, want %v", got, want)
	}
	if want := []string{"/Users", "/private", "/mnt/data"}; !reflect.DeepEqual(m.targets, want) {
		t.Errorf("targets %v, want %v", m.targets, want)
	}
	if !shared("/Users/me/src", got) || !shared("/Users", got) || shared("/Volumes/data/x", got) || shared("/Usersx", got) {
		t.Error("shared")
	}

	bad := []struct{ name, config, why string }{
		{"missing", "", "no such file"},
		{"not JSON", "{", "not valid JSON"},
		{"no Mounts list", `{"Name":"dev"}`, "no Mounts list"},
		{"null Mounts", `{"Mounts":null}`, "no Mounts list"},
		{"no Source", `{"Mounts":[{"Target":"/Users"}]}`, "mount 1 has no Source or Target"},
		{"no Target", `{"Mounts":[{"Source":"/Users","Target":""}]}`, "mount 1 has no Source or Target"},
		{"relative Target", `{"Mounts":[{"Source":"/Users","Target":"Users"}]}`, "mount 1 has a relative Target"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			file = writeMachine(t, tc.config)
			_, err := activeMachine(t.Context())
			if err == nil || !strings.Contains(err.Error(), "stillsuit cannot read the shares of the podman machine from "+file) || !strings.Contains(err.Error(), tc.why) {
				t.Errorf("err %v", err)
			}
		})
	}

	// CONTAINER_CONNECTION picks the connection.
	t.Setenv("CONTAINER_CONNECTION", "other")
	writeMachine(t, `{"Mounts":[]}`)
	if _, err := activeMachine(t.Context()); err == nil || !strings.Contains(err.Error(), "the connection other") {
		t.Errorf("err %v", err)
	}
	// No default connection.
	t.Setenv("CONTAINER_CONNECTION", "")
	stubPodmanScript(t, "printf 'a false\\n'\n")
	if _, err := activeMachine(t.Context()); err == nil || !strings.Contains(err.Error(), "no default") {
		t.Errorf("err %v", err)
	}
}

// A dir kind with the machine shares from the stub fails closed and
// mounts nothing.
func TestDirAddMachineConfigFailsClosed(t *testing.T) {
	t.Setenv("CONTAINER_CONNECTION", "")
	for name, config := range map[string]string{
		"no Target":       `{"Mounts":[{"Source":"/Users"}]}`,
		"relative Target": `{"Mounts":[{"Source":"/Users","Target":"Users"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			file := writeMachine(t, config)
			e := newDirEnv(t)
			e.plat.runner = nil
			e.plat.machine = func(ctx context.Context) ([]string, dirmount.Runner, error) {
				m, err := activeMachine(ctx)
				return m.shares, e.m, err
			}
			k := e.kind()
			k.record(t.Context(), "c")
			_, err := addDirs(t, k, e.dir(t, "w/a"))
			wantCode(t, err, control.CodeFailed, "from "+file)
			if len(e.m.reqs) != 0 || len(listPaths(t, k)) != 1 {
				t.Errorf("reqs %v", e.m.reqs)
			}
		})
	}
}

func TestDirAddStorageDir(t *testing.T) {
	e := newDirEnv(t)
	storage := e.dir(t, ".local/share/containers/storage")
	inside := e.dir(t, ".local/share/containers/storage/volumes/v/_data")
	link := filepath.Join(e.home, "w", "link")
	e.dir(t, "w")
	if err := os.Symlink(storage, link); err != nil {
		t.Fatal(err)
	}
	// A volume path outside graphroot, as containers.conf can set.
	volumes := e.dir(t, "data/volumes")
	volInside := e.dir(t, "data/volumes/v/_data")
	vlink := filepath.Join(e.home, "w", "vlink")
	if err := os.Symlink(volumes, vlink); err != nil {
		t.Fatal(err)
	}
	reads := 0
	answer, answerErr := []string{storage, volumes}, error(nil)
	e.plat.storage = func(context.Context) ([]string, error) {
		reads++
		return answer, answerErr
	}
	k := e.recorded(t)
	ok := e.dir(t, "w/ok")
	reason := ", it overlaps the podman storage dir " + storage

	// The command resolves symlinks before it sends a path, see
	// ResolveDirArg, so the session gets the target of link.
	resolved, err := ResolveDirArg(link, e.home, e.home)
	if err != nil || resolved != storage {
		t.Fatalf("ResolveDirArg(%s) = %q, %v", link, resolved, err)
	}
	for _, p := range []string{resolved, inside, filepath.Join(e.home, ".local", "share")} {
		_, err := addDirs(t, k, ok, p)
		wantCode(t, err, control.CodeUsage, "refusing add dir "+p+reason)
	}
	// The volume path: equal, inside, contains, and through a symlink.
	volReason := ", it overlaps the podman storage dir " + volumes
	resolved, err = ResolveDirArg(filepath.Join(vlink, "v"), e.home, e.home)
	if err != nil || resolved != filepath.Join(volumes, "v") {
		t.Fatalf("ResolveDirArg(%s) = %q, %v", vlink, resolved, err)
	}
	for _, p := range []string{volumes, volInside, filepath.Join(e.home, "data"), resolved} {
		_, err := addDirs(t, k, p)
		wantCode(t, err, control.CodeUsage, "refusing add dir "+p+volReason)
	}
	// The storage dirs spelt through a symlink.
	answer = []string{filepath.Join(link, "volumes"), vlink}
	_, err = addDirs(t, k, inside)
	wantCode(t, err, control.CodeUsage, "refusing add dir "+inside+", it overlaps the podman storage dir "+filepath.Join(storage, "volumes"))
	_, err = addDirs(t, k, volInside)
	wantCode(t, err, control.CodeUsage, "refusing add dir "+volInside+volReason)

	// A failed read fails as at start, with exit code 1.
	answer, answerErr = nil, errors.New("podman info: exit status 125: boom")
	_, err = addDirs(t, k, ok)
	wantCode(t, err, control.CodeFailed, "podman is not usable, is the podman machine or service running? podman info: exit status 125: boom")

	if len(e.m.reqs) != 0 {
		t.Errorf("helper ran: %+v", e.m.reqs)
	}
	if reads != 10 {
		t.Errorf("%d reads, want one per add", reads)
	}
	want := []string{
		"control: fail add dir " + ok + " " + storage + " reason=refused",
		"control: fail add dir " + ok + " " + inside + " reason=refused",
		"control: fail add dir " + ok + " " + filepath.Join(e.home, ".local", "share") + " reason=refused",
		"control: fail add dir " + volumes + " reason=refused",
		"control: fail add dir " + volInside + " reason=refused",
		"control: fail add dir " + filepath.Join(e.home, "data") + " reason=refused",
		"control: fail add dir " + filepath.Join(volumes, "v") + " reason=refused",
		"control: fail add dir " + inside + " reason=refused",
		"control: fail add dir " + volInside + " reason=refused",
		"control: fail add dir " + ok + " reason=storage-dir",
	}
	if got := logLines(e); !reflect.DeepEqual(got, want) {
		t.Errorf("log %q\nwant %q", got, want)
	}

	// A dir beside the storage dirs is fine.
	answer, answerErr = []string{storage, volumes}, nil
	if _, err := addDirs(t, k, ok); err != nil {
		t.Errorf("add %s: %v", ok, err)
	}
}

// On macOS the storage dir is a path inside the podman machine. add dir
// never refuses for it and podman is not asked.
func TestDirAddStorageDirMacOS(t *testing.T) {
	e := newDirEnv(t)
	storage := e.dir(t, ".local/share/containers/storage")
	reads := 0
	e.plat.storage = storageDirsOn("darwin", func(context.Context) ([]string, error) {
		reads++
		return []string{storage}, nil
	})
	k := e.recorded(t)
	if _, err := addDirs(t, k, storage); err != nil || reads != 0 {
		t.Errorf("add %s: %v, %d reads", storage, err, reads)
	}
}

func TestPodmanStorageDirs(t *testing.T) {
	for _, tc := range []struct {
		out  string
		want []string
		err  bool
	}{
		{`"/home/u/.local/share/containers/storage" "/home/u/.local/share/containers/storage/volumes"`, []string{"/home/u/.local/share/containers/storage", "/home/u/.local/share/containers/storage/volumes"}, false},
		{`"/var/lib/containers/storage/" "/srv/volumes/"`, []string{"/var/lib/containers/storage", "/srv/volumes"}, false},
		{`"/a b/storage" "/a\nb/volumes"`, []string{"/a b/storage", "/a\nb/volumes"}, false},
		{`"" "/srv/volumes"`, nil, true},
		{`"storage" "/srv/volumes"`, nil, true},
		{`"/var/lib/containers/storage" ""`, nil, true},
		{`"/var/lib/containers/storage" "volumes"`, nil, true},
		{`"/var/lib/containers/storage"`, nil, true},
		{``, nil, true},
	} {
		stubPodmanScript(t, `[ "$*" = "info --format {{json .Store.GraphRoot}} {{json .Store.VolumePath}}" ] || exit 9
cat <<'EOF'
`+tc.out+"\nEOF\n")
		got, err := podmanStorageDirs(t.Context())
		if !reflect.DeepEqual(got, tc.want) || (err != nil) != tc.err {
			t.Errorf("%q: got %q err %v", tc.out, got, err)
		}
	}
	stubPodmanScript(t, "echo boom >&2; exit 125\n")
	if _, err := podmanStorageDirs(t.Context()); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err %v", err)
	}
}

// listModes returns the list lines as "path mode role".
func listModes(t *testing.T, k *dirKind) []string {
	t.Helper()
	var out []string
	for _, d := range dirLines(t, k) {
		out = append(out, d.Path+" "+d.Mode+" "+d.Role)
	}
	return out
}

// Each overlap case with the same and with another mode. The project dir
// in any mode is the project dir notice.
func TestDirAddModes(t *testing.T) {
	type item = DirAddItem
	tests := []struct {
		name string
		// path is relative to home, with the mode suffix.
		path string
		want item
		// by is the covered-by= dir of the log, relative to home.
		by string
		// ro is the read-only flag of the attach.
		ro                bool
		code, msg, reason string
	}{
		{name: "equal with same mode", path: "src/shared:ro", want: item{Mode: "ro", Outcome: DirOutcomeSame, Hint: true}, by: "src/shared"},
		{name: "equal with other mode", path: "src/shared:rw", code: control.CodeUsage, msg: "~/src/shared is in the session as ro. Remove it first to add it as rw", reason: "mode"},
		{name: "equal with other mode with no mount of its own", path: "src/shared/in:rw", code: control.CodeUsage, msg: "~/src/shared/in is in the session as ro", reason: "mode"},
		{name: "inside an added dir with same mode", path: "src/shared/lib:ro", want: item{Mode: "ro", Outcome: DirOutcomeCovered, By: "~/src/shared", Hint: true}, by: "src/shared"},
		{name: "inside an added dir with other mode", path: "src/shared/lib:rw", want: item{Mode: "rw", Outcome: DirOutcomeMounted, Hint: true}},
		{name: "inside the project dir with same mode", path: "src/app/sub:rw", want: item{Mode: "rw", Outcome: DirOutcomeCovered, By: "~/src/app", Hint: true}, by: "src/app"},
		{name: "inside the project dir with other mode", path: "src/app/sub:ro", want: item{Mode: "ro", Outcome: DirOutcomeMounted, Hint: true}, ro: true},
		{name: "contains with same mode", path: "w:ro", want: item{Mode: "ro", Outcome: DirOutcomeMounted, Hint: true}, ro: true},
		{name: "contains with other mode", path: "w:rw", code: control.CodeFailed, msg: "~/w contains ~/w/a (ro), a dir with another mode. Remove ~/w/a, add ~/w:rw, then add ~/w/a:ro again", reason: "contains-mode"},
		{name: "none with ro", path: "x/new:ro", want: item{Mode: "ro", Outcome: DirOutcomeMounted, Hint: true}, ro: true},
		{name: "none with rw", path: "x/new:rw", want: item{Mode: "rw", Outcome: DirOutcomeMounted, Hint: true}},
		{name: "the project dir as ro", path: "src/app:ro", want: item{Mode: "rw", Outcome: DirOutcomeProject}, by: "src/app"},
		{name: "the project dir as rw", path: "src/app:rw", want: item{Mode: "rw", Outcome: DirOutcomeProject}, by: "src/app"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newDirEnv(t)
			for _, d := range []string{"src/shared/lib", "src/shared/in", "src/app/sub", "w/a", "x/new"} {
				e.dir(t, d)
			}
			shared, in, a := filepath.Join(e.home, "src/shared"), filepath.Join(e.home, "src/shared/in"), filepath.Join(e.home, "w/a")
			// The record gives the project dir 401, shared 402 and a 403.
			k := e.recorded(t, shared+":ro", in+":ro", a+":ro")
			before := listModes(t, k)
			rel, mode := testMode(tc.path)
			abs := filepath.Join(e.home, rel)
			res, err := addDirs(t, k, filepath.Join(e.home, tc.path))
			if tc.code != "" {
				wantCode(t, err, tc.code, tc.msg)
				if got := logLines(e); !reflect.DeepEqual(got, []string{"control: fail add dir " + abs + " reason=" + tc.reason}) {
					t.Errorf("log %q", got)
				}
				if len(e.m.reqs) != 0 {
					t.Errorf("helper ran: %+v", e.m.reqs)
				}
				if got := listModes(t, k); !reflect.DeepEqual(got, before) {
					t.Errorf("list %v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tc.want.Path, tc.want.Abs = e.tilde(abs), abs
			if len(res.Dirs) != 1 || res.Dirs[0] != tc.want {
				t.Errorf("got %+v, want %+v", res.Dirs, tc.want)
			}
			// The project dir logs the mode it has, not the asked one.
			wantLog := "control: add dir " + abs + " mode=" + tc.want.Mode + " covered-by=" + filepath.Join(e.home, tc.by)
			wantList := before
			if tc.want.Outcome == DirOutcomeMounted {
				wantLog = "control: add dir " + abs + " mode=" + mode + " mount=404"
				wantList = append(slices.Clone(before), e.tilde(abs)+" "+mode+" added")
				if len(e.m.reqs) != 1 || !reflect.DeepEqual(e.m.reqs[0].Items, []dirmount.Item{{Path: abs, ReadOnly: tc.ro}}) {
					t.Errorf("attach %+v", e.m.reqs)
				}
			} else if len(e.m.reqs) != 0 {
				t.Errorf("helper ran: %+v", e.m.reqs)
			}
			if got := logLines(e); !reflect.DeepEqual(got, []string{wantLog}) {
				t.Errorf("log %q, want %q", got, wantLog)
			}
			if got := listModes(t, k); !reflect.DeepEqual(got, wantList) {
				t.Errorf("list %v, want %v", got, wantList)
			}
		})
	}
}

// An earlier path of the same command counts as a dir of the session, with
// its mode.
func TestDirAddModesInOneCommand(t *testing.T) {
	e := newDirEnv(t)
	k := e.recorded(t)
	p := func(rel string) string { return filepath.Join(e.home, rel) }
	for _, d := range []string{"x/a/b", "y/a/b", "z/a", "q/a/b"} {
		e.dir(t, d)
	}
	res, err := addDirs(t, k, p("x/a:ro"), p("x/a/b:ro"), p("y/a:ro"), p("y/a/b:rw"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range res.Dirs {
		got = append(got, d.Path+" "+d.Mode+" "+d.Outcome)
	}
	want := []string{"~/x/a ro mounted", "~/x/a/b ro covered", "~/y/a ro mounted", "~/y/a/b rw mounted"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	wantItems := []dirmount.Item{{Path: p("x/a"), ReadOnly: true}, {Path: p("y/a"), ReadOnly: true}, {Path: p("y/a/b")}}
	if len(e.m.reqs) != 1 || !reflect.DeepEqual(e.m.reqs[0].Items, wantItems) {
		t.Errorf("attach %+v", e.m.reqs)
	}
	e.m.reqs = nil
	_, err = addDirs(t, k, p("z/a:ro"), p("z/a:rw"))
	wantCode(t, err, control.CodeUsage, "~/z/a is in the session as ro. Remove it first to add it as rw")
	_, err = addDirs(t, k, p("q/a/b:rw"), p("q/a:ro"))
	wantCode(t, err, control.CodeFailed, "~/q/a contains ~/q/a/b (rw), a dir with another mode")
	if len(e.m.reqs) != 0 {
		t.Errorf("helper ran: %+v", e.m.reqs)
	}
	wantList := []string{"~/src/app rw project", "~/x/a ro added", "~/y/a ro added", "~/y/a/b rw added"}
	if got := listModes(t, k); !reflect.DeepEqual(got, wantList) {
		t.Errorf("list %v", got)
	}
}

// A ro dir that contains the rw project dir gets the project clone on top.
// The project dir has the id of the newest clone, a second outer dir clones
// that clone, and each remove gives the id below back.
func TestDirAddROOverProject(t *testing.T) {
	e := newDirEnv(t)
	e.proj = e.dir(t, "w/x/app")
	lib := e.dir(t, "w/x/app/lib")
	x, w := filepath.Join(e.home, "w/x"), filepath.Join(e.home, "w")
	// The record gives the project dir 401 and lib 402.
	k := e.recorded(t, lib+":ro")
	projID := func() uint64 { return k.entries[0].mountID }

	// Two clones in one command are refused.
	_, err := addDirs(t, k, x+":ro", w+":ro")
	wantCode(t, err, control.CodeFailed, "~/w/x and ~/w both contain the project dir. Add them in separate commands")
	if len(e.m.reqs) != 0 || !strings.Contains(e.log.String(), "reason=project-clone") {
		t.Errorf("helper runs %+v log %q", e.m.reqs, e.log.String())
	}

	res, err := addDirs(t, k, x+":ro")
	if err != nil {
		t.Fatal(err)
	}
	if res.Dirs[0].Outcome != DirOutcomeMounted || res.Dirs[0].Mode != "ro" {
		t.Errorf("got %+v", res.Dirs)
	}
	want := []dirmount.Item{{Path: x, ReadOnly: true, Project: &dirmount.Project{Path: e.proj, MountID: 401}}}
	if len(e.m.reqs) != 1 || !reflect.DeepEqual(e.m.reqs[0].Items, want) {
		t.Errorf("attach %+v", e.m.reqs)
	}
	// x got 403, its project clone 404.
	if projID() != 404 {
		t.Errorf("project id %d", projID())
	}
	if !strings.Contains(e.log.String(), "control: add dir "+x+" mode=ro mount=403\n") {
		t.Errorf("log %q", e.log.String())
	}
	wantList := []string{"~/w/x/app rw project", "~/w/x/app/lib ro added", "~/w/x ro added"}
	if got := listModes(t, k); !reflect.DeepEqual(got, wantList) {
		t.Errorf("list %v", got)
	}

	// The clone gave the mounts inside the project dir new ids. lib lies
	// under x, so its remove is refused.
	_, err = removeDirs(t, k, lib)
	wantCode(t, err, control.CodeFailed, "~/w/x/app/lib lies under ~/w/x. Remove ~/w/x first")

	// A second outer dir clones the clone.
	e.m.reqs = nil
	if _, err := addDirs(t, k, w+":ro"); err != nil {
		t.Fatal(err)
	}
	want = []dirmount.Item{{Path: w, ReadOnly: true, Project: &dirmount.Project{Path: e.proj, MountID: 404}}}
	if len(e.m.reqs) != 1 || !reflect.DeepEqual(e.m.reqs[0].Items, want) {
		t.Errorf("attach %+v", e.m.reqs)
	}
	if projID() != 406 {
		t.Errorf("project id %d", projID())
	}
	_, err = removeDirs(t, k, x)
	wantCode(t, err, control.CodeFailed, "~/w/x lies under ~/w. Remove ~/w first")

	// Each remove takes its clone along and gives the id below back.
	e.m.reqs = nil
	for _, step := range []struct {
		dir string
		id  uint64
		pid uint64
	}{{w, 405, 404}, {x, 403, 401}, {lib, 402, 401}} {
		if _, err := removeDirs(t, k, step.dir); err != nil {
			t.Fatal(err)
		}
		last := e.m.reqs[len(e.m.reqs)-1]
		if !reflect.DeepEqual(last.Items, []dirmount.Item{{Path: step.dir, MountID: step.id}}) || projID() != step.pid {
			t.Errorf("%s: detach %+v project id %d", step.dir, last.Items, projID())
		}
	}
	if got := listModes(t, k); !reflect.DeepEqual(got, []string{"~/w/x/app rw project"}) {
		t.Errorf("list %v", got)
	}
}

// The project clone keeps the dirs inside the project dir with their modes,
// so they do not refuse a ro dir over the project dir. Without the clone a
// rw dir over the project dir would hide them.
func TestDirAddROOverProjectKeepsInnerModes(t *testing.T) {
	e := newDirEnv(t)
	e.proj = e.dir(t, "w/x/app")
	sub := e.dir(t, "w/x/app/sub")
	docs := e.dir(t, "w/x/app/docs")
	gen := e.dir(t, "w/x/app/docs/gen")
	x, w := filepath.Join(e.home, "w/x"), filepath.Join(e.home, "w")
	// sub has no mount of its own. The record gives the project dir 401
	// and docs 402.
	k := e.recorded(t, sub+":rw", docs+":ro")
	if _, err := addDirs(t, k, gen+":rw"); err != nil {
		t.Fatal(err)
	}
	_, err := addDirs(t, k, w+":rw")
	wantCode(t, err, control.CodeFailed, "~/w contains ~/w/x/app/docs (ro), a dir with another mode")
	e.m.reqs = nil
	if _, err := addDirs(t, k, x+":ro"); err != nil {
		t.Fatal(err)
	}
	want := []dirmount.Item{{Path: x, ReadOnly: true, Project: &dirmount.Project{Path: e.proj, MountID: 401}}}
	if len(e.m.reqs) != 1 || !reflect.DeepEqual(e.m.reqs[0].Items, want) {
		t.Errorf("attach %+v", e.m.reqs)
	}
	wantList := []string{"~/w/x/app rw project", "~/w/x/app/sub rw added", "~/w/x/app/docs ro added", "~/w/x/app/docs/gen rw added", "~/w/x ro added"}
	if got := listModes(t, k); !reflect.DeepEqual(got, wantList) {
		t.Errorf("list %v", got)
	}
}

// A ro dir that contains the project dir needs a project mount with a
// known id.
func TestDirAddROOverProjectNoMount(t *testing.T) {
	const msg = "~/w/x contains the project dir, and the session knows no mount of the project dir to put back on top of it. Start a new session with --add-dir ~/w/x:ro"
	setup := func(t *testing.T) (*dirEnv, string, string) {
		e := newDirEnv(t)
		e.proj = e.dir(t, "w/x/app")
		return e, filepath.Join(e.home, "w"), filepath.Join(e.home, "w/x")
	}
	check := func(t *testing.T, e *dirEnv, err error) {
		t.Helper()
		wantCode(t, err, control.CodeFailed, msg)
		if !strings.Contains(e.log.String(), "reason=no-project-mount") {
			t.Errorf("log %q", e.log.String())
		}
	}
	t.Run("no id from the record", func(t *testing.T) {
		e, _, x := setup(t)
		e.m.answer = map[dirmount.Op]func(dirmount.Request) (dirmount.Result, error){
			dirmount.OpRecord: func(req dirmount.Request) (dirmount.Result, error) {
				return dirmount.Result{MntNS: 7, Items: []dirmount.ItemResult{{Path: e.proj, State: dirmount.StateFailed, Err: "not a mount root"}}}, nil
			},
		}
		k := e.recorded(t)
		_, err := addDirs(t, k, x+":ro")
		check(t, e, err)
		if len(e.m.reqs) != 0 {
			t.Errorf("helper ran: %+v", e.m.reqs)
		}
	})
	t.Run("a rw dir from --add-dir contains the project dir", func(t *testing.T) {
		e, w, x := setup(t)
		k := e.recorded(t, w+":rw")
		_, err := addDirs(t, k, x+":ro")
		check(t, e, err)
	})
	t.Run("a rw dir added during the session contains the project dir", func(t *testing.T) {
		e, w, x := setup(t)
		k := e.recorded(t)
		if _, err := addDirs(t, k, w+":rw"); err != nil {
			t.Fatal(err)
		}
		_, err := addDirs(t, k, x+":ro")
		check(t, e, err)
		// After its remove the project mount shows again.
		if _, err := removeDirs(t, k, w); err != nil {
			t.Fatal(err)
		}
		if _, err := addDirs(t, k, x+":ro"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a rw dir earlier in the same command", func(t *testing.T) {
		e, w, x := setup(t)
		k := e.recorded(t)
		_, err := addDirs(t, k, w+":rw", x+":ro")
		check(t, e, err)
		if len(e.m.reqs) != 0 {
			t.Errorf("helper ran: %+v", e.m.reqs)
		}
	})
}

// add dir has no host mount check. The helper makes the whole clone
// read-only, also the mounts below the dir.
func TestDirAddNoHostMountCheck(t *testing.T) {
	e := newDirEnv(t)
	k := e.recorded(t)
	d := e.dir(t, "w/data")
	below := e.dir(t, "w/data/mnt")
	mounts := func() ([]string, error) { return []string{"/", below}, nil }
	// The start refuses the dir with this mount table.
	if errs := checkROSubmounts(t.Context(), env{mounts: mounts}, mustPlan(e.proj, []AddedDir{{Given: d, Path: d, Mode: DirRO}})); len(errs) != 1 {
		t.Fatalf("start check %v", errs)
	}
	res, err := addDirs(t, k, d+":ro")
	if err != nil {
		t.Fatal(err)
	}
	if res.Dirs[0].Outcome != DirOutcomeMounted || len(e.m.reqs) != 1 || !reflect.DeepEqual(e.m.reqs[0].Items, []dirmount.Item{{Path: d, ReadOnly: true}}) {
		t.Errorf("got %+v, attach %+v", res.Dirs, e.m.reqs)
	}
}

// A dir with another added dir mounted on top of it inside it cannot be
// removed. A removed inner dir gives the path the mode of the outer dir
// back.
func TestDirRemoveModes(t *testing.T) {
	p := func(e *dirEnv, rel string) string { return filepath.Join(e.home, rel) }
	t.Run("start dirs", func(t *testing.T) {
		e := newDirEnv(t)
		e.dir(t, "w/s/t")
		// The inner dir is given first. At start it is mounted on top
		// anyway, the parents come first.
		k := e.recorded(t, p(e, "w/s")+":rw", p(e, "w")+":ro")
		_, err := removeDirs(t, k, p(e, "w"))
		wantCode(t, err, control.CodeFailed, "~/w/s is mounted on top of ~/w, inside it. Removing ~/w would take it along. Remove ~/w/s first")
		if !strings.Contains(e.log.String(), "reason=inner") {
			t.Errorf("log %q", e.log.String())
		}
		if _, err := removeDirs(t, k, p(e, "w/s")); err != nil {
			t.Fatal(err)
		}
		res, err := addDirs(t, k, p(e, "w/s/t:ro"))
		if err != nil || res.Dirs[0].Outcome != DirOutcomeCovered || res.Dirs[0].By != "~/w" {
			t.Errorf("res %+v err %v", res.Dirs, err)
		}
		if _, err := removeDirs(t, k, p(e, "w")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a dir added during the session", func(t *testing.T) {
		e := newDirEnv(t)
		e.dir(t, "w/s")
		k := e.recorded(t, p(e, "w")+":ro")
		if _, err := addDirs(t, k, p(e, "w/s:rw")); err != nil {
			t.Fatal(err)
		}
		_, err := removeDirs(t, k, p(e, "w"))
		wantCode(t, err, control.CodeFailed, "~/w/s is mounted on top of ~/w, inside it")
		// In one command the inner dir first works.
		if _, err := removeDirs(t, k, p(e, "w/s"), p(e, "w")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a ro dir from --add-dir that contains the project dir", func(t *testing.T) {
		e := newDirEnv(t)
		k := e.recorded(t, p(e, "src")+":ro")
		_, err := removeDirs(t, k, p(e, "src"))
		wantCode(t, err, control.CodeFailed, "~/src contains the project dir. Removing it would take the project dir away, so it stays for the whole session")
	})
}
