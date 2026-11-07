package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSubdirRejectsBadNames(t *testing.T) {
	s, err := New(t.TempDir(), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, n := range []string{"", ".", "..", "a/b", "../x", "/abs", "a/", "./a"} {
		if _, err := s.Subdir(n); err == nil {
			t.Errorf("Subdir(%q) accepted", n)
		}
	}
	if _, err := s.Subdir("ok"); err != nil {
		t.Error(err)
	}
}

func TestNewProjectPath(t *testing.T) {
	home := t.TempDir()
	if _, err := New(filepath.Join(t.TempDir(), "missing"), home, nil); err == nil {
		t.Error("missing project dir accepted")
	}
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	s, err := New(link, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want, _ := filepath.EvalSymlinks(real)
	if s.ProjectPath != want {
		t.Errorf("ProjectPath = %s, want %s", s.ProjectPath, want)
	}
}

func TestNewFixesModes(t *testing.T) {
	home := t.TempDir()
	for _, d := range []string{StateDir(home), SessionsDir(home)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, d := range []string{StateDir(home), SessionsDir(home)} {
		if st, err := os.Stat(d); err != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", d, st, err)
		}
	}
}

func TestNewRetriesAndGivesUp(t *testing.T) {
	orig := lockSessionDir
	defer func() { lockSessionDir = orig }()
	home := t.TempDir()
	calls := 0
	lockSessionDir = func(dir string) (*os.File, error) {
		calls++
		if calls < 3 {
			return nil, os.ErrPermission
		}
		return orig(dir)
	}
	s, err := New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if calls != 3 {
		t.Errorf("calls = %d", calls)
	}
	// Failed attempts leave no dirs behind.
	if es, _ := os.ReadDir(SessionsDir(home)); len(es) != 0 {
		t.Errorf("leftover dirs: %v", es)
	}
	lockSessionDir = func(string) (*os.File, error) { return nil, os.ErrPermission }
	if _, err := New(t.TempDir(), home, nil); err == nil {
		t.Error("want error after 5 tries")
	}
}

func TestOrphaned(t *testing.T) {
	if !locksSupported {
		t.Skip("no file locks")
	}
	home := t.TempDir()
	live, err := New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if Orphaned(home, filepath.Base(live.Dir)) {
		t.Error("live session reported as orphaned")
	}
	dead := filepath.Join(SessionsDir(home), "dead")
	os.MkdirAll(dead, 0o700)
	os.WriteFile(filepath.Join(dead, lockName), nil, 0o600)
	if !Orphaned(home, "dead") {
		t.Error("unlocked dir not orphaned")
	}
	if !Orphaned(home, "gone") {
		t.Error("missing dir not orphaned")
	}
	os.MkdirAll(filepath.Join(SessionsDir(home), "young"), 0o700)
	if Orphaned(home, "young") {
		t.Error("young dir without lock reported as orphaned")
	}
	for _, id := range []string{"", "..", "a/b"} {
		if Orphaned(home, id) {
			t.Errorf("bad id %q reported as orphaned", id)
		}
	}
}

func TestRunning(t *testing.T) {
	if !locksSupported {
		t.Skip("no file locks")
	}
	home := t.TempDir()
	live, err := New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if !Running(live.Dir) {
		t.Error("live session reported as not running")
	}
	// The probe lets go of a free lock, so it does not keep a live session
	// from the lock or count itself as the holder.
	if !Running(live.Dir) {
		t.Error("second probe of a live session failed")
	}
	dead := filepath.Join(SessionsDir(home), "dead")
	os.MkdirAll(dead, 0o700)
	os.WriteFile(filepath.Join(dead, lockName), nil, 0o600)
	if Running(dead) || Running(dead) {
		t.Error("unlocked dir reported as running")
	}
	if Running(filepath.Join(SessionsDir(home), "gone")) {
		t.Error("missing dir reported as running")
	}
	young := filepath.Join(SessionsDir(home), "young")
	os.MkdirAll(young, 0o700)
	if !Running(young) {
		t.Error("young dir without lock reported as not running")
	}
}
