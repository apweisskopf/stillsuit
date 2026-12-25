package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"stillsuit/internal/app"
	"stillsuit/internal/control"
	"stillsuit/internal/picker"
)

func TestDirFormatList(t *testing.T) {
	items, _ := json.Marshal([]app.DirItem{
		{Path: "~/src/app", Mode: "rw", Role: "project"},
		{Path: "~/src/shared", Mode: "rw", Role: "added"},
	})
	got, err := dirCmd{}.FormatList(items)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"~/src/app     rw  project", "~/src/shared  rw  added"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A kind with the project dir only has one line and counts "-" in ps.
func TestDirListAndPS(t *testing.T) {
	h := newHarness(t)
	h.startKindSession(control.KindDir, &dirSessionKind{items: []app.DirItem{
		{Path: "/w/p", Mode: "rw", Role: "project"},
		{Path: "~/shared", Mode: "rw", Role: "added"},
		{Path: "~/other", Mode: "rw", Role: "added"},
	}})
	if code := h.run("", "list", "dir"); code != 0 {
		t.Fatal(h.errb.String())
	}
	if want := "dir\n  /w/p      rw  project\n  ~/shared  rw  added\n  ~/other   rw  added\n"; h.out.String() != want {
		t.Errorf("got %q, want %q", h.out.String(), want)
	}
	if code := h.run("", "ps"); code != 0 {
		t.Fatal(h.errb.String())
	}
	lines := strings.Split(strings.TrimRight(h.out.String(), "\n"), "\n")
	f := strings.Fields(lines[1])
	if f[len(f)-1] != "2" || f[len(f)-2] != "-" {
		t.Errorf("ps %q", lines[1])
	}
}

// dirSessionKind is the session side of dir in these tests. It records the
// payloads and answers with the canned results.
type dirSessionKind struct {
	items     []app.DirItem
	adds      []app.DirAddArgs
	removes   []app.DirRemoveArgs
	addRes    app.DirAddResult
	removeRes app.DirRemoveResult
}

func (k *dirSessionKind) Add(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	var a app.DirAddArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, control.UsageError("bad payload")
	}
	k.adds = append(k.adds, a)
	return json.Marshal(k.addRes)
}

func (k *dirSessionKind) Remove(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	var a app.DirRemoveArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, control.UsageError("bad payload")
	}
	k.removes = append(k.removes, a)
	return json.Marshal(k.removeRes)
}

func (k *dirSessionKind) List() (json.RawMessage, error) { return json.Marshal(k.items) }

func (k *dirSessionKind) Count() (int, bool) {
	n := max(len(k.items)-1, 0)
	return n, n > 0
}

// dirEnv is a harness with a project dir as the current dir, a home dir
// with some dirs and a dir session.
type dirEnv struct {
	*harness
	proj, shared, file, link string
	k                        *dirSessionKind
}

func newDirEnv(t *testing.T) *dirEnv {
	t.Helper()
	h := newHarness(t)
	e := &dirEnv{harness: h, k: &dirSessionKind{}}
	e.proj = filepath.Join(h.home, "proj")
	e.shared = filepath.Join(h.home, "shared")
	e.file = filepath.Join(h.home, "file")
	e.link = filepath.Join(h.home, "link")
	for _, d := range []string{e.proj, e.shared} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(e.file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(e.shared, e.link); err != nil {
		t.Fatal(err)
	}
	h.env.Cwd = e.proj
	h.startKindSession(control.KindDir, e.k)
	return e
}

func TestDirAddResolvesPaths(t *testing.T) {
	e := newDirEnv(t)
	other := filepath.Join(e.home, "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	e.k.addRes = app.DirAddResult{Dirs: []app.DirAddItem{{Path: "~/shared", Abs: e.shared, Mode: "ro", Outcome: app.DirOutcomeMounted, Hint: true}}}
	// Relative to the current dir, with .., ~ and through a symlink. A
	// plain path is ro, the suffix of --add-dir sets the mode.
	if code := e.run("", "add", "dir", "../shared", "~/other:rw", e.link+":ro"); code != 0 {
		t.Fatalf("code %d, %s", code, e.errb.String())
	}
	want := []app.DirAddArgs{{Dirs: []app.DirArg{{Path: e.shared, Mode: "ro"}, {Path: other, Mode: "rw"}, {Path: e.shared, Mode: "ro"}}}}
	if !reflect.DeepEqual(e.k.adds, want) {
		t.Errorf("sent %+v, want %+v", e.k.adds, want)
	}
}

// A bad mode is a bad argument, nothing is sent. remove dir takes no mode.
func TestDirModeSuffix(t *testing.T) {
	e := newDirEnv(t)
	for _, v := range []string{e.shared + ":RO", e.shared + ":", e.shared + ":x", ":ro"} {
		if code := e.run("", "add", "dir", e.shared, v); code != 2 || !strings.Contains(e.errb.String(), "add dir ") {
			t.Errorf("%s: code %d, %q", v, code, e.errb.String())
		}
	}
	for _, v := range []string{e.shared + ":ro", e.shared + ":rw"} {
		if code := e.run("", "remove", "dir", v); code != 2 || !strings.Contains(e.errb.String(), "remove dir takes no mode") {
			t.Errorf("%s: code %d, %q", v, code, e.errb.String())
		}
	}
	if len(e.k.adds) != 0 || len(e.k.removes) != 0 {
		t.Errorf("sent %+v %+v", e.k.adds, e.k.removes)
	}
}

func TestDirRelativeToProcessCwd(t *testing.T) {
	e := newDirEnv(t)
	// An empty Cwd falls back to the process working dir.
	e.env.Cwd = ""
	t.Chdir(e.proj)
	e.k.addRes = app.DirAddResult{Dirs: []app.DirAddItem{{Path: "../shared", Abs: e.shared, Outcome: app.DirOutcomeMounted}}}
	if code := e.run("", "add", "dir", "../shared"); code != 0 {
		t.Fatalf("add: code %d, %s", code, e.errb.String())
	}
	if want := []app.DirAddArgs{{Dirs: []app.DirArg{{Path: e.shared, Mode: "ro"}}}}; !reflect.DeepEqual(e.k.adds, want) {
		t.Errorf("add sent %+v, want %+v", e.k.adds, want)
	}
	e.k.removeRes = app.DirRemoveResult{Dirs: []app.DirRemoveItem{{Path: "../shared"}}}
	if code := e.run("", "remove", "dir", "../shared"); code != 0 {
		t.Fatalf("remove: code %d, %s", code, e.errb.String())
	}
	if want := []app.DirRemoveArgs{{Paths: []string{e.shared}}}; !reflect.DeepEqual(e.k.removes, want) {
		t.Errorf("remove sent %+v, want %+v", e.k.removes, want)
	}
}

func TestDirAddBadPathSendsNothing(t *testing.T) {
	e := newDirEnv(t)
	for _, tc := range []struct{ path, msg string }{
		{"nope", "add dir nope: no such dir"},
		{e.file, "not a dir"},
		{"~root", "only ~ and ~/ are expanded"},
	} {
		// The good path comes first, the bad one must stop the whole command.
		if code := e.run("", "add", "dir", e.shared, tc.path); code != 2 || !strings.Contains(e.errb.String(), tc.msg) {
			t.Errorf("%s: code %d, %q", tc.path, code, e.errb.String())
		}
	}
	if len(e.k.adds) != 0 {
		t.Errorf("sent %+v", e.k.adds)
	}
}

func TestDirAddPrompt(t *testing.T) {
	e := newDirEnv(t)
	e.env.Interactive = true
	e.k.addRes = app.DirAddResult{Dirs: []app.DirAddItem{{Path: "~/shared", Abs: e.shared, Outcome: app.DirOutcomeMounted, Hint: true}}}
	if code := e.run("../shared:rw\n", "add", "dir"); code != 0 {
		t.Fatalf("code %d, %s", code, e.errb.String())
	}
	if !strings.Contains(e.errb.String(), "Dir to add (path, :rw for read-write): ") || !reflect.DeepEqual(e.k.adds, []app.DirAddArgs{{Dirs: []app.DirArg{{Path: e.shared, Mode: "rw"}}}}) {
		t.Errorf("stderr %q, sent %+v", e.errb.String(), e.k.adds)
	}
	// egress follows dir in the menu. This session has no gitlab section.
	e.k.adds = nil
	e.script(pickItem(3))
	if code := e.run("../shared\n", "add"); code != 0 || len(e.k.adds) != 1 {
		t.Errorf("code %d, %q", code, e.errb.String())
	}
	e.wantMenu(0, "Add what?", "aws", "github", "ssh", "dir", "egress")
	// A bad answer sends nothing. No answer aborts.
	e.k.adds = nil
	if code := e.run("nope\n", "add", "dir"); code != 2 || len(e.k.adds) != 0 {
		t.Errorf("bad answer: code %d", code)
	}
	if code := e.run("", "add", "dir"); code != 1 || len(e.k.adds) != 0 {
		t.Errorf("no answer: code %d", code)
	}
	// Without a terminal there is no prompt.
	e.env.Interactive = false
	if code := e.run("", "add", "dir"); code != 2 || !strings.Contains(e.errb.String(), "add dir needs a path") {
		t.Errorf("no terminal: code %d, %q", code, e.errb.String())
	}
}

func TestDirAddLines(t *testing.T) {
	e := newDirEnv(t)
	e.k.addRes = app.DirAddResult{Dirs: []app.DirAddItem{
		{Path: "~/src/shared", Abs: "/home/me/src/shared", Mode: "ro", Outcome: app.DirOutcomeMounted, Hint: true},
		{Path: "~/src/other", Abs: "/home/me/src/other", Mode: "rw", Outcome: app.DirOutcomeSame, Hint: true},
		{Path: "~/src/shared/lib", Abs: "/home/me/src/shared/lib", Mode: "ro", Outcome: app.DirOutcomeCovered, By: "~/src/shared", Hint: true},
		{Path: "~/src/app", Abs: "/home/me/src/app", Mode: "rw", Outcome: app.DirOutcomeProject},
	}}
	if code := e.run("", "add", "dir", e.shared); code != 0 {
		t.Fatal(e.errb.String())
	}
	hint := func(p string) string {
		return "stillsuit: claude does not know the dir yet. In claude run: /add-dir " + p + "\n"
	}
	want := "stillsuit: added ~/src/shared (ro)\n" + hint("/home/me/src/shared") +
		"stillsuit: ~/src/other (rw) is already in the session\n" + hint("/home/me/src/other") +
		"stillsuit: ~/src/shared/lib (ro) is already covered by ~/src/shared\n" + hint("/home/me/src/shared/lib") +
		"stillsuit: ~/src/app is the project dir, always read-write\n"
	if got := stripNote(e.errb.String()); got != want || e.out.String() != "" {
		t.Errorf("stderr %q, stdout %q", got, e.out.String())
	}
}

func TestDirRemovePaths(t *testing.T) {
	e := newDirEnv(t)
	gone := filepath.Join(e.home, "gone")
	e.k.removeRes = app.DirRemoveResult{Dirs: []app.DirRemoveItem{{Path: "~/shared"}}}
	// A symlink is resolved, a path that is gone is taken as written, with
	// ~ expanded and made absolute, also with a dir that is gone in the middle.
	if code := e.run("", "remove", "dir", e.link, "~/gone", "../gone/./x/..", "gone2"); code != 0 {
		t.Fatalf("code %d, %s", code, e.errb.String())
	}
	want := []app.DirRemoveArgs{{Paths: []string{e.shared, gone, gone, filepath.Join(e.proj, "gone2")}}}
	if !reflect.DeepEqual(e.k.removes, want) {
		t.Errorf("sent %+v, want %+v", e.k.removes, want)
	}
	// A file is no dir, nothing is sent.
	e.k.removes = nil
	if code := e.run("", "remove", "dir", e.shared, e.file); code != 2 || !strings.Contains(e.errb.String(), "not a dir") || len(e.k.removes) != 0 {
		t.Errorf("file: code %d, %q", code, e.errb.String())
	}
	if code := e.run("", "remove", "dir", "~bob"); code != 2 || len(e.k.removes) != 0 {
		t.Errorf("~user: code %d", code)
	}
}

func TestDirRemoveMenu(t *testing.T) {
	e := newDirEnv(t)
	e.env.Interactive = true
	e.k.items = []app.DirItem{
		{Path: "~/proj", Mode: "rw", Role: app.DirProject, Abs: e.proj},
		{Path: `~/a\x20b`, Mode: "rw", Role: app.DirAdded, Abs: "/h/a b"},
		{Path: "~/shared", Mode: "ro", Role: app.DirAdded, Abs: e.shared},
	}
	e.k.removeRes = app.DirRemoveResult{Dirs: []app.DirRemoveItem{{Path: "~/a\\x20b"}}}
	e.script(pickItem(0))
	if code := e.run("", "remove", "dir"); code != 0 {
		t.Fatalf("code %d, %s", code, e.errb.String())
	}
	// No project dir in the menu, the mode of each dir. The raw path goes
	// to the session, not the escaped one.
	e.wantMenu(0, "Remove what?", "~/a\\x20b  rw", "~/shared  ro")
	if !reflect.DeepEqual(e.k.removes, []app.DirRemoveArgs{{Paths: []string{"/h/a b"}}}) {
		t.Errorf("sent %+v", e.k.removes)
	}
	// Across kinds, with the kind in front. Without added dirs the project
	// dir is no choice, so there is nothing to choose.
	e.script(pickErr(picker.ErrAborted))
	if code := e.run("", "remove"); code != 1 {
		t.Errorf("remove menu: code %d, %q", code, e.errb.String())
	}
	if m := e.menus[0].Items; len(m) != 2 || !strings.HasPrefix(m[1], "dir     ~/shared  ro") {
		t.Errorf("remove menu %q", m)
	}
	e.k.items = e.k.items[:1]
	if code := e.run("", "remove", "dir"); code != 1 || strings.Contains(e.errb.String(), "~/proj") {
		t.Errorf("no added dir: code %d, %q", code, e.errb.String())
	}
}

func TestDirRemoveLines(t *testing.T) {
	e := newDirEnv(t)
	e.k.removeRes = app.DirRemoveResult{Dirs: []app.DirRemoveItem{
		{Path: "~/a"},
		{Path: "~/b", Gone: true},
		{Path: "~/c", Dropped: []string{"~/c/x", "~/c/y"}},
	}}
	if code := e.run("", "remove", "dir", e.shared); code != 0 {
		t.Fatal(e.errb.String())
	}
	want := "stillsuit: removed ~/a\n" +
		"stillsuit: ~/b was no longer mounted, its line is removed\n" +
		"stillsuit: removed ~/c\n" +
		"stillsuit: also removed ~/c/x, it was inside ~/c\n" +
		"stillsuit: also removed ~/c/y, it was inside ~/c\n"
	if got := stripNote(e.errb.String()); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// stripNote drops the "Using session" line.
func stripNote(s string) string {
	if strings.HasPrefix(s, "Using session") {
		_, s, _ = strings.Cut(s, "\n")
	}
	return s
}

func TestDirDoneBadOutcomeAndHint(t *testing.T) {
	var b strings.Builder
	err := dirCmd{}.Done(&b, control.OpAdd, json.RawMessage(`{"dirs":[{"path":"~/x","outcome":"weird"}]}`))
	if err == nil || b.Len() != 0 {
		t.Errorf("unknown outcome: err %v, out %q", err, b.String())
	}
	b.Reset()
	res, _ := json.Marshal(app.DirAddResult{Dirs: []app.DirAddItem{
		{Path: "~/a", Abs: "/h/a b\n\x1b[31m", Outcome: app.DirOutcomeMounted, Hint: true},
	}})
	if err := (dirCmd{}).Done(&b, control.OpAdd, res); err != nil {
		t.Fatal(err)
	}
	if want := "/add-dir /h/a b\\x0a\\x1b[31m\n"; !strings.HasSuffix(b.String(), want) {
		t.Errorf("hint %q", b.String())
	}
}
