package app

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/gitlab"
)

func dirLines(t *testing.T, k control.Kind) []DirItem {
	t.Helper()
	raw, err := k.List()
	if err != nil {
		t.Fatal(err)
	}
	var items []DirItem
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	return items
}

func TestDirKind(t *testing.T) {
	const home = "/h"
	const proj = "/h/src/app"
	item := func(p, role string) DirItem { return DirItem{Path: p, Mode: "rw", Role: role} }
	tests := []struct {
		name  string
		proj  string
		added []string
		want  []DirItem
		count int
		ok    bool
	}{
		{"no added dir", proj, nil, []DirItem{item("~/src/app", "project")}, 0, false},
		{"added dir", proj, []string{"/h/src/shared"},
			[]DirItem{item("~/src/app", "project"), item("~/src/shared", "added")}, 1, true},
		{"equal to the project dir has no line", proj, []string{proj},
			[]DirItem{item("~/src/app", "project")}, 0, false},
		{"given twice has one line", proj, []string{"/w/a", "/w/a"},
			[]DirItem{item("~/src/app", "project"), item("/w/a", "added")}, 1, true},
		{"inside the project dir has a line", proj, []string{"/h/src/app/sub"},
			[]DirItem{item("~/src/app", "project"), item("~/src/app/sub", "added")}, 1, true},
		{"inside another added dir has a line", proj, []string{"/w/a", "/w/a/b"},
			[]DirItem{item("~/src/app", "project"), item("/w/a", "added"), item("/w/a/b", "added")}, 2, true},
		{"containing the project dir", proj, []string{"/h/src"},
			[]DirItem{item("~/src/app", "project"), item("~/src", "added")}, 1, true},
		{"the home dir itself", "/w/p", []string{home},
			[]DirItem{item("/w/p", "project"), item("~", "added")}, 1, true},
		{"a dir that only starts like the home dir", "/w/p", []string{"/hx/a"},
			[]DirItem{item("/w/p", "project"), item("/hx/a", "added")}, 1, true},
		{"escaped path", "/w/p", []string{"/w/a b"},
			[]DirItem{item("/w/p", "project"), item(`/w/a\x20b`, "added")}, 1, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var dirs []AddedDir
			for _, p := range tc.added {
				dirs = append(dirs, AddedDir{Given: p, Path: p})
			}
			k := newDirKind(tc.proj, home, planAddedDirs(tc.proj, dirs))
			got := dirLines(t, k)
			for i := range got {
				got[i].Abs = ""
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
			if n, ok := k.Count(); n != tc.count || ok != tc.ok {
				t.Errorf("count %d %v, want %d %v", n, ok, tc.count, tc.ok)
			}
		})
	}
}

func TestDirKindCannotChange(t *testing.T) {
	k := newDirKind("/p", "/h", nil)
	if _, err := k.Add(context.Background(), nil); err == nil {
		t.Error("add worked")
	}
	if _, err := k.Remove(context.Background(), nil); err == nil {
		t.Error("remove worked")
	}
}

// The session registers all five kinds, in the order of list and ps. The
// dir kind lists the project dir and the planned added dirs.
func TestControlRegistersGitLabAndDir(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	proj := t.TempDir()
	inside := filepath.Join(proj, "sub")
	if err := os.Mkdir(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	code, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: proj,
		AddDirs:    []string{proj, inside, other, other},
		Stderr:     io.Discard,
	})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	names := r.controlConfig.Kinds.Names()
	if want := []string{control.KindGitHub, control.KindGitLab, control.KindSSH, control.KindDir}; !reflect.DeepEqual(names, want) {
		t.Errorf("kinds %v, want %v", names, want)
	}
	dk, _ := r.controlConfig.Kinds.Get(control.KindDir)
	got := dirLines(t, dk)
	resolvedProj, _ := filepath.EvalSymlinks(proj)
	resolvedOther, _ := filepath.EvalSymlinks(other)
	want := []DirItem{
		{Path: resolvedProj, Mode: "rw", Role: "project", Abs: resolvedProj},
		{Path: filepath.Join(resolvedProj, "sub"), Mode: "rw", Role: "added", Abs: filepath.Join(resolvedProj, "sub")},
		{Path: resolvedOther, Mode: "rw", Role: "added", Abs: resolvedOther},
	}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("dir list %+v, want %+v", got, want)
	}
	// Without a gitlab section the kind says so.
	gk, _ := r.controlConfig.Kinds.Get(control.KindGitLab)
	if n, ok := gk.Count(); n != 0 || ok {
		t.Errorf("gitlab count %d %v", n, ok)
	}
}

// The gitlab kind lists the rules of the config and the defaults that
// gitlab.Start handed back, also when no token was minted.
func TestControlGitLabKindFromStart(t *testing.T) {
	for _, noMint := range []bool{false, true} {
		r := &recorder{gitlabNoMint: noMint}
		r.home = t.TempDir()
		st := r.steps(t, newCA(t))
		inner := st.gitlabStart
		st.gitlabStart = func(ctx context.Context, c gitlab.Config) (gitlabToken, error) {
			c.OnDefaults([]gitlab.ListDefault{{Path: "g/app", Permissions: "read", Remote: "origin"}})
			return inner(ctx, c)
		}
		code, err := run(t.Context(), t.Context(), st, gitlabOptions(r, t, io.Discard))
		if err != nil || code != 0 {
			t.Fatalf("noMint=%v: code=%d err=%v", noMint, code, err)
		}
		gk, ok := r.controlConfig.Kinds.Get(control.KindGitLab)
		if !ok {
			t.Fatal("no gitlab kind")
		}
		raw, _ := gk.List()
		var got gitlab.ListItems
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		want := gitlab.ListItems{
			Section:  true,
			Rules:    []gitlab.ListRule{{Match: "group/*", Permissions: config.PermWrite, Source: "config"}},
			Defaults: []gitlab.ListDefault{{Path: "g/app", Permissions: "read", Remote: "origin"}},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("noMint=%v: got %+v, want %+v", noMint, got, want)
		}
		if n, ok := gk.Count(); n != 1 || !ok {
			t.Errorf("count %d %v", n, ok)
		}
		if d, ok := gk.(control.Defaulter); !ok || d.DefaultCount() != 1 {
			t.Errorf("default count %v", gk)
		}
	}
}
