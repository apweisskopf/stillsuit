package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"stillsuit/internal/control"
	"stillsuit/internal/picker"
	"stillsuit/internal/session"
)

const testVersion = "test-1"

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// sessionKind is the session side of a fake kind. It keeps strings.
type sessionKind struct {
	mu    sync.Mutex
	items []string
	// block makes Add wait until it is closed. entered gets a value when
	// Add waits.
	block   chan struct{}
	entered chan struct{}
	// countDelay makes Count slow.
	countDelay time.Duration
	noCount    bool
	// answer replaces the result of Add and Remove when set.
	answer json.RawMessage
}

func (k *sessionKind) Add(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	var vals []string
	if err := json.Unmarshal(args, &vals); err != nil {
		return nil, control.UsageError("bad values")
	}
	if k.block != nil {
		k.entered <- struct{}{}
		<-k.block
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.items = append(k.items, vals...)
	if k.answer != nil {
		return k.answer, nil
	}
	return json.Marshal(len(vals))
}

func (k *sessionKind) Remove(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	var vals []string
	if err := json.Unmarshal(args, &vals); err != nil {
		return nil, control.UsageError("bad values")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, v := range vals {
		found := false
		for i, it := range k.items {
			if it == v {
				k.items = append(k.items[:i:i], k.items[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			return nil, control.UsageError("the session does not have %s", v)
		}
	}
	if k.answer != nil {
		return k.answer, nil
	}
	return json.Marshal(len(vals))
}

func (k *sessionKind) List() (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return json.Marshal(k.items)
}

func (k *sessionKind) Count() (int, bool) {
	time.Sleep(k.countDelay)
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.items), !k.noCount
}

func (k *sessionKind) Items() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.items...)
}

// fakeCmd is the command side of a fake kind. It asks for one value.
type fakeCmd struct{ kind string }

func (f fakeCmd) AddArgs(e *kindEnv, values []string, last bool) (any, error) {
	if len(values) == 0 {
		if !e.Interactive() {
			return nil, usagef("add %s needs a value", f.kind)
		}
		v, err := e.Ask("Value: ")
		if err != nil {
			return nil, err
		}
		values = []string{v}
	}
	if last {
		values = append(values, "(last)")
	}
	return values, nil
}

func (f fakeCmd) RemoveArgs(_ *kindEnv, values []string) (any, error) { return values, nil }

func (f fakeCmd) RemoveChoices(items json.RawMessage) ([]removeChoice, error) {
	var it []string
	if err := json.Unmarshal(items, &it); err != nil {
		return nil, err
	}
	var out []removeChoice
	for _, s := range it {
		out = append(out, removeChoice{Label: s, Values: []string{s}})
	}
	return out, nil
}

func (f fakeCmd) FormatList(items json.RawMessage) ([]string, error) {
	var it []string
	if err := json.Unmarshal(items, &it); err != nil {
		return nil, err
	}
	var rows [][]string
	for _, s := range it {
		rows = append(rows, []string{s, "item"})
	}
	return columns(rows), nil
}

func (f fakeCmd) Done(w io.Writer, op string, result json.RawMessage) error {
	if string(result) == `"bad"` {
		return errors.New("bad result")
	}
	fmt.Fprintf(w, "%s %s done: %s\n", op, f.kind, result)
	return nil
}

// useFakeCmds registers fake command sides for all five kinds.
func useFakeCmds(t *testing.T) {
	t.Helper()
	old := kindCmds
	kindCmds = map[string]kindCmd{}
	for _, k := range psKinds {
		kindCmds[k] = fakeCmd{k}
	}
	kindCmds[control.KindTFC] = tfcCmd{}
	t.Cleanup(func() { kindCmds = old })
}

// harness is a home dir with sessions and the env of a command.
type harness struct {
	t    *testing.T
	home string
	env  *cmdEnv
	out  *bytes.Buffer
	errb *bytes.Buffer
	// steps are the scripted answers left for the picker. menus are the
	// configs of the menus shown.
	steps []pickStep
	menus []picker.Config
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessIn(t, "")
}

// newHarnessIn makes the home dir under /tmp, with sub as extra path
// elements. A short path keeps the socket path within the limit.
func newHarnessIn(t *testing.T, sub string) *harness {
	t.Helper()
	base := "/tmp"
	if _, err := os.Stat(base); err != nil {
		base = ""
	}
	home, err := os.MkdirTemp(base, "sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if sub != "" {
		home = filepath.Join(home, sub)
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h := &harness{t: t, home: home, out: &bytes.Buffer{}, errb: &bytes.Buffer{}}
	h.env = &cmdEnv{
		Picker:    h.scriptedPicker,
		Stdin:     strings.NewReader(""),
		Stdout:    h.out,
		Stderr:    h.errb,
		Home:      home,
		Client:    &control.Client{Version: testVersion, Timeout: 5 * time.Second},
		EUID:      1000,
		UID:       1000,
		GID:       1001,
		Getenv:    func(string) string { return "" },
		PSTimeout: 2 * time.Second,
	}
	return h
}

// pickStep is one scripted answer of the picker: the index of the item, or an
// error such as picker.ErrAborted.
type pickStep struct {
	index int
	err   error
}

// pickItem is the answer that picks item i.
func pickItem(i int) pickStep { return pickStep{index: i} }

// pickErr is the answer that ends the picker with err.
func pickErr(err error) pickStep { return pickStep{err: err} }

// script sets the answers of the next pickers, one per menu.
func (h *harness) script(steps ...pickStep) {
	h.steps = steps
	h.menus = nil
}

// scriptedPicker stands in for the picker. It records the config of each menu
// and answers from the script. After a pick it writes the collapsed line as
// the real picker does.
func (h *harness) scriptedPicker(_ context.Context, cfg picker.Config) (int, error) {
	h.t.Helper()
	h.menus = append(h.menus, cfg)
	if len(h.steps) == 0 {
		h.t.Fatalf("unexpected menu %q", cfg.Title)
	}
	st := h.steps[0]
	h.steps = h.steps[1:]
	if st.err != nil {
		return -1, st.err
	}
	if line := picker.CollapsedLine(cfg, st.index); line != "" {
		fmt.Fprintln(h.errb, line)
	}
	return st.index, nil
}

// wantMenu checks the title and the items of the menu shown as number n
// (from 0).
func (h *harness) wantMenu(n int, title string, items ...string) picker.Config {
	h.t.Helper()
	if n >= len(h.menus) {
		h.t.Fatalf("menu %d not shown, %d menus shown", n, len(h.menus))
	}
	cfg := h.menus[n]
	if cfg.Title != title || strings.Join(cfg.Items, "\n") != strings.Join(items, "\n") {
		h.t.Errorf("menu %d: title %q items %q, want %q %q", n, cfg.Title, cfg.Items, title, items)
	}
	return cfg
}

// run runs a command line. stdin is the scripted input.
func (h *harness) run(stdin string, args ...string) int {
	return h.runCtx(context.Background(), stdin, args...)
}

func (h *harness) runCtx(ctx context.Context, stdin string, args ...string) int {
	h.t.Helper()
	h.out.Reset()
	h.errb.Reset()
	h.env.Stdin = strings.NewReader(stdin)
	h.env.p = nil
	return runCommand(ctx, h.env, args)
}

// testSession is a live session of the harness.
type testSession struct {
	ID    string
	Dir   string
	Log   *syncBuffer
	Kinds map[string]*sessionKind
	srv   *control.Server
}

type sessionOpts struct {
	project string
	started time.Time
	version string
	// kinds are the fake kinds on the session, by name.
	kinds map[string]*sessionKind
	// noServer leaves the socket out, so the session is starting.
	noServer bool
	// stopping adds the stopping file, so the session is ending.
	stopping bool
	// exec answers an exec request. Nil refuses every exec.
	exec func(context.Context, string) (string, error)
}

func (h *harness) startSession(o sessionOpts) *testSession {
	h.t.Helper()
	proj := o.project
	if proj == "" {
		proj = h.t.TempDir()
	}
	s, err := session.New(h.t.TempDir(), h.home, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { s.Close() })
	if o.started.IsZero() {
		o.started = time.Now()
	}
	ver := o.version
	if ver == "" {
		ver = testVersion
	}
	id := filepath.Base(s.Dir)
	if err := control.WriteRecord(s.Dir, control.Record{ID: id, Project: proj, Started: o.started, Version: ver}); err != nil {
		h.t.Fatal(err)
	}
	ts := &testSession{ID: id, Dir: s.Dir, Log: &syncBuffer{}, Kinds: o.kinds}
	if o.stopping {
		if err := os.WriteFile(filepath.Join(s.Dir, control.StoppingName), nil, 0o600); err != nil {
			h.t.Fatal(err)
		}
	}
	if o.noServer {
		return ts
	}
	reg := control.NewRegistry()
	for _, k := range psKinds {
		if sk := o.kinds[k]; sk != nil {
			if err := reg.Register(k, sk); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	srv, err := control.Start(control.Config{Dir: s.Dir, Version: ver, Kinds: reg, Exec: o.exec, Log: ts.Log})
	if err != nil {
		h.t.Fatal(err)
	}
	ts.srv = srv
	h.t.Cleanup(func() { srv.Close() })
	return ts
}

// allKinds returns five empty fake kinds.
func allKinds() map[string]*sessionKind {
	m := map[string]*sessionKind{}
	for _, k := range psKinds {
		m[k] = &sessionKind{}
	}
	return m
}
