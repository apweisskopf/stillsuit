package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/control"
	"stillsuit/internal/picker"
	"stillsuit/internal/session"
)

// deadSession makes a session dir with a record and a free lock.
func (h *harness) deadSession(id string) string {
	h.t.Helper()
	dir := filepath.Join(session.SessionsDir(h.home), id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".lock"), nil, 0o600); err != nil {
		h.t.Fatal(err)
	}
	rec := control.Record{ID: id, Project: "/p", Started: time.Now(), Version: testVersion}
	if err := control.WriteRecord(dir, rec); err != nil {
		h.t.Fatal(err)
	}
	return dir
}

func TestHelpPrintsUsageOnStdout(t *testing.T) {
	h := newHarness(t)
	for _, name := range []string{"ps", "list", "add", "remove", "exec", "prune"} {
		if code := h.run("", name, "-h"); code != 0 {
			t.Errorf("%s -h: code %d", name, code)
		}
		if !strings.HasPrefix(h.out.String(), "Usage: stillsuit "+name) || h.errb.Len() != 0 {
			t.Errorf("%s -h: out %q err %q", name, h.out.String(), h.errb.String())
		}
	}
}

func TestParseErrorsExit2WithUsage(t *testing.T) {
	h := newHarness(t)
	if code := h.run("", "list", "--bogus"); code != 2 {
		t.Errorf("code %d", code)
	}
	if !strings.Contains(h.errb.String(), "stillsuit: unknown flag --bogus") || !strings.Contains(h.errb.String(), "Usage: stillsuit list") {
		t.Errorf("stderr %q", h.errb.String())
	}
	if h.out.Len() != 0 {
		t.Errorf("stdout %q", h.out.String())
	}
}

func TestInitAndReservedKinds(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.startSession(sessionOpts{kinds: allKinds()})
	for _, args := range [][]string{{"init"}, {"add", "dir"}, {"remove", "dir", "x"}, {"add", "foo"}} {
		if code := h.run("", args...); code != 2 {
			t.Errorf("%v: code %d", args, code)
		}
	}
	h.run("", "init")
	if !strings.Contains(h.errb.String(), "not available yet") {
		t.Errorf("stderr %q", h.errb.String())
	}
}

func TestRefusesRoot(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.startSession(sessionOpts{kinds: allKinds()})
	h.env.EUID = 0
	for _, args := range [][]string{{"ps"}, {"list"}, {"add", "aws", "x"}, {"remove", "aws", "x"}, {"exec"}, {"prune"}} {
		if code := h.run("", args...); code != 1 {
			t.Errorf("%v: code %d", args, code)
		}
		if !strings.Contains(h.errb.String(), "must not run as root") {
			t.Errorf("%v: stderr %q", args, h.errb.String())
		}
	}
	// -h still works.
	if code := h.run("", "ps", "-h"); code != 0 {
		t.Errorf("-h as root: %d", code)
	}
}

// Until a kind has a command side, its word is not available.
func TestKindWithoutCommandSide(t *testing.T) {
	old := kindCmds
	kindCmds = map[string]kindCmd{}
	t.Cleanup(func() { kindCmds = old })
	h := newHarness(t)
	h.startSession(sessionOpts{kinds: allKinds()})
	for _, args := range [][]string{{"add", "aws", "x"}, {"remove", "github", "x"}} {
		if code := h.run("", args...); code != 2 {
			t.Errorf("%v: code %d", args, code)
		}
		if !strings.Contains(h.errb.String(), "not available yet") {
			t.Errorf("%v: stderr %q", args, h.errb.String())
		}
	}
	// list still shows the raw items, so no data is hidden.
	if code := h.run("", "list"); code != 0 {
		t.Fatalf("list: %d %s", code, h.errb.String())
	}
	if !strings.Contains(h.out.String(), "aws\n  null\n") {
		t.Errorf("list: %q", h.out.String())
	}
	// With the menu empty, add has nothing to choose.
	h.env.Interactive = true
	if code := h.run("", "add"); code != 1 {
		t.Errorf("add menu: %d", code)
	}
}

func TestNoRunningSession(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	for _, args := range [][]string{{"list"}, {"add", "aws", "x"}, {"remove", "aws", "x"}, {"exec"}} {
		if code := h.run("", args...); code != 1 {
			t.Errorf("%v: code %d", args, code)
		}
		if !strings.Contains(h.errb.String(), "no running session") {
			t.Errorf("%v: stderr %q", args, h.errb.String())
		}
	}
	// -s with no running session is an unknown id.
	if code := h.run("", "list", "-s", "123"); code != 2 {
		t.Errorf("-s: code %d", code)
	}
	// A dead session does not count as running.
	h.deadSession("4242")
	if code := h.run("", "list"); code != 1 {
		t.Errorf("dead: code %d", code)
	}
}

func TestOneSessionIsUsedAndNamed(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	proj := filepath.Join(h.home, "src", "app")
	s := h.startSession(sessionOpts{project: proj, kinds: allKinds()})
	// Without a terminal too.
	if code := h.run("", "list", "aws"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	want := "Using session " + s.ID + "  ~/src/app\n"
	if h.errb.String() != want {
		t.Errorf("stderr %q, want %q", h.errb.String(), want)
	}
	if h.out.String() != "aws\n  none\n" {
		t.Errorf("stdout %q", h.out.String())
	}
}

func TestSeveralSessionsWithoutTerminal(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	a := h.startSession(sessionOpts{kinds: allKinds(), started: time.Now().Add(-time.Hour)})
	b := h.startSession(sessionOpts{kinds: allKinds()})
	if code := h.run("", "list"); code != 2 {
		t.Fatalf("code %d", code)
	}
	e := h.errb.String()
	if !strings.Contains(e, "-s ID") || !strings.Contains(e, a.ID) || !strings.Contains(e, b.ID) {
		t.Errorf("stderr %q", e)
	}
	// Also when a menu would have one entry left after a failed session.
	if code := h.run("", "exec"); code != 2 {
		t.Errorf("exec: %d", code)
	}
}

func TestSeveralSessionsMenu(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.env.Interactive = true
	old := h.startSession(sessionOpts{kinds: allKinds(), started: time.Now().Add(-time.Hour)})
	project := t.TempDir()
	newer := h.startSession(sessionOpts{kinds: allKinds(), project: project})
	// 0 is the newest session.
	h.script(pickItem(0))
	if code := h.run("", "add", "aws", "dev"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if got := newer.Kinds["aws"].Items(); len(got) != 1 || got[0] != "dev" {
		t.Errorf("newest session: %v", got)
	}
	if got := old.Kinds["aws"].Items(); len(got) != 0 {
		t.Errorf("older session: %v", got)
	}
	// The header and both sessions, newest first.
	cfg := h.menus[0]
	if cfg.Title != "Several sessions run. Choose one." || len(cfg.Header) != 1 || !strings.HasPrefix(cfg.Header[0], "ID") || len(cfg.Items) != 2 ||
		!strings.HasPrefix(cfg.Items[0], newer.ID) || !strings.HasPrefix(cfg.Items[1], old.ID) {
		t.Errorf("menu: %+v", cfg)
	}
	// The picked session is named as in the one-session case.
	if want := "Using session " + newer.ID + "  " + h.env.tilde(project); !strings.Contains(h.errb.String(), want) {
		t.Errorf("stderr %q, want %q", h.errb.String(), want)
	}
	// Esc and Ctrl-D abort, Ctrl-C prints nothing.
	h.script(pickErr(picker.ErrAborted))
	if code := h.run("", "add", "aws", "x"); code != 1 || !strings.Contains(h.errb.String(), "aborted, nothing changed") {
		t.Errorf("esc: %d, %q", code, h.errb.String())
	}
	h.script(pickErr(picker.ErrInterrupted))
	if code := h.run("", "add", "aws", "x"); code != 130 || h.errb.Len() != 0 {
		t.Errorf("ctrl-c: %d, %q", code, h.errb.String())
	}
	// 1 is the older one.
	h.script(pickItem(1))
	if code := h.run("", "add", "aws", "prod"); code != 0 {
		t.Fatal(h.errb.String())
	}
	if got := old.Kinds["aws"].Items(); len(got) != 1 || got[0] != "prod" {
		t.Errorf("older session: %v", got)
	}
}

func TestSessionByID(t *testing.T) {
	h := newHarness(t)
	mk := func(id string, running bool) control.Info {
		return control.Info{Dir: "/d/" + id, Record: control.Record{ID: id, Project: "/p/" + id}, Running: running}
	}
	infos := []control.Info{mk("1234", true), mk("12", true), mk("1299", true), mk("777", true), mk("7770", false)}
	var running []control.Info
	for _, i := range infos {
		if i.Running {
			running = append(running, i)
		}
	}
	tests := []struct {
		id   string
		want string
		code int
	}{
		// An exact id wins over a prefix of another.
		{"12", "12", 0},
		{"1234", "1234", 0},
		{"123", "1234", 0},
		{"129", "1299", 0},
		// 1 fits three sessions.
		{"1", "", 2},
		{"9", "", 2},
		{"12345", "", 2},
		{"777", "777", 0},
		// A full id of a session that is not running.
		{"7770", "", 1},
	}
	for _, tc := range tests {
		got, err := h.env.sessionByID(tc.id, infos, running)
		if tc.code == 0 {
			if err != nil || got.Record.ID != tc.want {
				t.Errorf("%s: %v, %v", tc.id, got.Record.ID, err)
			}
			continue
		}
		ce, ok := err.(*cmdError)
		if !ok || ce.code != tc.code {
			t.Errorf("%s: %v", tc.id, err)
		}
	}
	_, err := h.env.sessionByID("1", infos, running)
	for _, id := range []string{"1234", "12", "1299"} {
		if !strings.Contains(err.Error(), id) {
			t.Errorf("ambiguous prefix does not list %s: %v", id, err)
		}
	}
	if strings.Contains(err.Error(), "777") {
		t.Errorf("lists a session that does not fit: %v", err)
	}
}

func TestSessionByIDOnDisk(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	s := h.startSession(sessionOpts{kinds: allKinds()})
	h.startSession(sessionOpts{kinds: allKinds()})
	prefix := s.ID[:len(s.ID)-1]
	if code := h.run("", "list", "aws", "-s", s.ID); code != 0 {
		t.Fatalf("full id: %d %s", code, h.errb.String())
	}
	// The prefix may fit the other session too, with ids of different
	// length that is rare. Either it works or it is ambiguous.
	if code := h.run("", "list", "aws", "-s", prefix); code != 0 && code != 2 {
		t.Errorf("prefix: %d", code)
	}
	// Not running, with a session dir: 1.
	h.deadSession("8888")
	if code := h.run("", "list", "-s", "8888"); code != 1 {
		t.Errorf("dead: %d", code)
	}
	if !strings.Contains(h.errb.String(), "not running") {
		t.Errorf("stderr %q", h.errb.String())
	}
	// A dead session is not matched by a prefix.
	if code := h.run("", "list", "-s", "888"); code != 2 {
		t.Errorf("dead prefix: %d", code)
	}
	// No session dir: 2.
	for _, id := range []string{"9999", "..", "a/b", "."} {
		if code := h.run("", "list", "-s", id); code != 2 {
			t.Errorf("%s: %d", id, code)
		}
	}
	// A dir without a record that is still young is starting.
	young := filepath.Join(session.SessionsDir(h.home), "5555")
	os.MkdirAll(young, 0o700)
	if code := h.run("", "list", "-s", "5555"); code != 1 || !strings.Contains(h.errb.String(), "starting") {
		t.Errorf("young: %d %q", code, h.errb.String())
	}
}

func TestSessionStates(t *testing.T) {
	useFakeCmds(t)
	tests := []struct {
		name string
		opts sessionOpts
		want string
	}{
		{"starting", sessionOpts{noServer: true}, "starting"},
		{"ending", sessionOpts{noServer: true, stopping: true}, "ending"},
		{"other version", sessionOpts{version: "other"}, "another stillsuit version"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			tc.opts.kinds = allKinds()
			h.startSession(tc.opts)
			for _, args := range [][]string{{"list"}, {"add", "aws", "x"}, {"remove", "aws", "x"}, {"exec"}} {
				if code := h.run("", args...); code != 1 {
					t.Errorf("%v: code %d", args, code)
				}
				if !strings.Contains(h.errb.String(), tc.want) {
					t.Errorf("%v: stderr %q", args, h.errb.String())
				}
			}
		})
	}
}

func TestNoControlChannel(t *testing.T) {
	useFakeCmds(t)
	// A session dir that makes the socket path too long.
	h := newHarnessIn(t, strings.Repeat("d", 90))
	h.startSession(sessionOpts{noServer: true, kinds: allKinds()})
	if code := h.run("", "list"); code != 1 || !strings.Contains(h.errb.String(), "no control channel") {
		t.Errorf("%d %q", code, h.errb.String())
	}
}

func TestCtrlCBeforeSend(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	s := h.startSession(sessionOpts{kinds: allKinds()})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := h.runCtx(ctx, "", "add", "aws", "dev"); code != 130 {
		t.Errorf("code %d, stderr %q", code, h.errb.String())
	}
	if got := s.Kinds["aws"].Items(); len(got) != 0 {
		t.Errorf("changed: %v", got)
	}
}

func TestCtrlCWhileChoosingASession(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.startSession(sessionOpts{kinds: allKinds()})
	h.startSession(sessionOpts{kinds: allKinds()})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Without a terminal this was the usage error of several sessions.
	if code := h.runCtx(ctx, "", "list"); code != 130 {
		t.Errorf("code %d, stderr %q", code, h.errb.String())
	}
}

func TestCtrlCAfterSend(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	kinds := allKinds()
	kinds["aws"].block = make(chan struct{})
	kinds["aws"].entered = make(chan struct{}, 1)
	s := h.startSession(sessionOpts{kinds: kinds})
	t.Cleanup(func() { close(kinds["aws"].block) })
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-kinds["aws"].entered
		cancel()
	}()
	code := h.runCtx(ctx, "", "add", "aws", "dev")
	if code != 130 {
		t.Errorf("code %d", code)
	}
	if !strings.Contains(h.errb.String(), "result is unknown") || !strings.Contains(h.errb.String(), "stillsuit list") {
		t.Errorf("stderr %q", h.errb.String())
	}
	_ = s
}

func TestSessionRefusalsKeepTheirCode(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	s := h.startSession(sessionOpts{kinds: allKinds()})
	// A value the session does not have is a usage error.
	if code := h.run("", "remove", "aws", "nope"); code != 2 {
		t.Errorf("remove: %d", code)
	}
	if !strings.Contains(h.errb.String(), "does not have nope") {
		t.Errorf("stderr %q", h.errb.String())
	}
	_ = s
}

func TestSessionLineSanitizesTheProject(t *testing.T) {
	h := newHarness(t)
	i := control.Info{Record: control.Record{ID: "abc", Project: "/p/a\x1b[2Jb\nc"}}
	got := h.env.sessionLine(i)
	if want := "Using session abc  /p/a [2Jb c"; got != want {
		t.Errorf("sessionLine = %q, want %q", got, want)
	}
}
