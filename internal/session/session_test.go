package session

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSweepSkipsLockedDirs(t *testing.T) {
	if !locksSupported {
		t.Skip("no file locks")
	}
	home := t.TempDir()
	live, err := New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()

	// A crashed run: dir with a lock file nobody holds.
	dead := filepath.Join(SessionsDir(home), "dead")
	if err := os.MkdirAll(dead, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dead, lockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A young dir without a lock file is left alone, an old one goes.
	young := filepath.Join(SessionsDir(home), "young")
	old := filepath.Join(SessionsDir(home), "old")
	for _, d := range []string{young, old} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}

	removed, err := Sweep(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 2 {
		t.Errorf("removed %v", removed)
	}
	for _, d := range []string{dead, old} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Errorf("%s still exists", d)
		}
	}
	for _, d := range []string{live.Dir, young} {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("%s was removed", d)
		}
	}
}

func TestMerge(t *testing.T) {
	a := Contribution{Mounts: []Mount{{Host: "/a", Container: "/x"}}, Env: map[string]string{"A": "1"}}
	a.ClaudeArgs = []string{"--a"}
	b := Contribution{Mounts: []Mount{{Host: "/b", Container: "/y", ReadOnly: true}}, Env: map[string]string{"A": "1", "B": "2"}}
	b.ClaudeArgs = []string{"--b", "x"}
	m, err := Merge(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Mounts) != 2 || len(m.Env) != 2 || !reflect.DeepEqual(m.ClaudeArgs, []string{"--a", "--b", "x"}) {
		t.Fatalf("unexpected merge: %+v", m)
	}
}

func TestMergeGitConfig(t *testing.T) {
	a := Contribution{GitConfig: []GitConfigEntry{{Key: "a.x", Value: "1"}, {Key: "a.x", Value: "2"}}}
	b := Contribution{GitConfig: []GitConfigEntry{{Key: "b.x", Value: "3"}}}
	c := Contribution{GitConfig: []GitConfigEntry{{Key: "c.x", Value: "4"}}}
	m, err := Merge(a, Contribution{}, b)
	if err != nil {
		t.Fatal(err)
	}
	want := []GitConfigEntry{{Key: "a.x", Value: "1"}, {Key: "a.x", Value: "2"}, {Key: "b.x", Value: "3"}}
	if !reflect.DeepEqual(m.GitConfig, want) {
		t.Errorf("git config %v, want %v", m.GitConfig, want)
	}
	// Merges do not share entries with each other or with their inputs.
	n, err := Merge(a, c)
	if err != nil {
		t.Fatal(err)
	}
	m.GitConfig[0].Value = "changed"
	m.GitConfig = append(m.GitConfig, GitConfigEntry{Key: "m.x"})
	if a.GitConfig[0].Value != "1" || len(a.GitConfig) != 2 || len(b.GitConfig) != 1 {
		t.Errorf("inputs changed: %v %v", a.GitConfig, b.GitConfig)
	}
	wantN := []GitConfigEntry{{Key: "a.x", Value: "1"}, {Key: "a.x", Value: "2"}, {Key: "c.x", Value: "4"}}
	if !reflect.DeepEqual(n.GitConfig, wantN) {
		t.Errorf("second merge %v, want %v", n.GitConfig, wantN)
	}
	// Without entries there are none.
	if e, _ := Merge(Contribution{Env: map[string]string{"A": "1"}}); e.GitConfig != nil {
		t.Errorf("git config %v from no entries", e.GitConfig)
	}
}

func TestMergeConflicts(t *testing.T) {
	a := Contribution{Mounts: []Mount{{Container: "/x"}}, Env: map[string]string{"A": "1"}}
	if _, err := Merge(a, Contribution{Mounts: []Mount{{Container: "/x"}}}); err == nil {
		t.Error("want mount conflict")
	}
	if _, err := Merge(a, Contribution{Env: map[string]string{"A": "2"}}); err == nil {
		t.Error("want env conflict")
	}
}

func TestSessionLifecycle(t *testing.T) {
	home := t.TempDir()
	s, err := New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(s.Dir) != SessionsDir(home) {
		t.Errorf("session dir %s not under %s", s.Dir, SessionsDir(home))
	}
	d, err := s.Subdir("aws")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.Dir); !os.IsNotExist(err) {
		t.Error("session dir still exists")
	}
}
