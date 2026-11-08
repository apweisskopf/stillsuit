package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"stillsuit/internal/app"
	"stillsuit/internal/control"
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
	h.startKindSession(control.KindDir, dirSessionKind{items: []app.DirItem{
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

func TestDirCannotBeAddedOrRemoved(t *testing.T) {
	h := newHarness(t)
	h.startKindSession(control.KindDir, dirSessionKind{})
	for _, args := range [][]string{{"add", "dir"}, {"add", "dir", "/x"}, {"remove", "dir", "/x"}} {
		if code := h.run("", args...); code != 2 || !strings.Contains(h.errb.String(), "dir is not available yet") {
			t.Errorf("%v: code %d, %q", args, code, h.errb.String())
		}
	}
	if _, err := (dirCmd{}).AddArgs(nil, nil, false); err == nil {
		t.Error("AddArgs worked")
	}
	if _, err := (dirCmd{}).RemoveArgs(nil); err == nil {
		t.Error("RemoveArgs worked")
	}
}

// dirSessionKind is the session side of dir in these tests.
type dirSessionKind struct{ items []app.DirItem }

func (dirSessionKind) Add(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, control.UsageError("no")
}

func (dirSessionKind) Remove(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, control.UsageError("no")
}

func (k dirSessionKind) List() (json.RawMessage, error) { return json.Marshal(k.items) }

func (k dirSessionKind) Count() (int, bool) {
	n := max(len(k.items)-1, 0)
	return n, n > 0
}
