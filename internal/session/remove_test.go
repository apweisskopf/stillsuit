//go:build unix

package session

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestClaudeSubdirMode(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	home := t.TempDir()
	s, err := New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// An existing dir with another mode is fixed too.
	if err := os.Mkdir(filepath.Join(s.Dir, ClaudeSubdir), 0o700); err != nil {
		t.Fatal(err)
	}
	want := map[string]os.FileMode{ClaudeSubdir: 0o711, "aws": 0o700}
	for name, mode := range want {
		p, err := s.Subdir(name)
		if err != nil {
			t.Fatal(err)
		}
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != mode {
			t.Errorf("%s: %v %v, want %o", name, st.Mode(), err, mode)
		}
	}
	for _, d := range []string{s.Dir, StateDir(home), SessionsDir(home)} {
		if st, err := os.Stat(d); err != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v", d, st.Mode(), err)
		}
	}
}

// TestRemoveDirOrder checks that the lock is still held while the content
// goes, and released before .lock goes.
func TestRemoveDirOrder(t *testing.T) {
	skipIfRoot(t)
	home := t.TempDir()
	s, err := New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	sub, err := s.Subdir(ClaudeSubdir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Make the content fail to delete, so the order shows: the dir stays,
	// the lock is released, .lock is gone.
	if err := os.Chmod(sub, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(sub, 0o700)
	lockFile := s.lock
	checked := expectLockedBeforeUnlock(t)
	if err := s.Close(); err == nil {
		t.Fatal("want error")
	}
	if !*checked {
		t.Error("lock not checked before unlock")
	}
	if _, err := lockFile.Stat(); err == nil {
		t.Error("lock not released")
	}
	if _, err := os.Stat(filepath.Join(s.Dir, lockName)); !os.IsNotExist(err) {
		t.Errorf(".lock still exists: %v", err)
	}
	// Without a lock file, an old dir is swept.
	beforeUnlock = func(string) {}
	os.Chmod(sub, 0o700)
	past := time.Now().Add(-time.Hour)
	os.Chtimes(s.Dir, past, past)
	removed, err := Sweep(home)
	if err != nil || len(removed) != 1 {
		t.Errorf("sweep: %v %v", removed, err)
	}
}

// TestRemoveDirStoppingLast checks that the stopping file goes after the
// rest of the content and before the lock is released. A command that
// finds the lock held then sees the session as ending, not as starting.
func TestRemoveDirStoppingLast(t *testing.T) {
	s, err := New(t.TempDir(), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{StoppingName, "a", "session.json", "z"} {
		if err := os.WriteFile(filepath.Join(s.Dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	orig := removeEntry
	t.Cleanup(func() { removeEntry = orig })
	var order []string
	removeEntry = func(p string) error {
		order = append(order, filepath.Base(p))
		return orig(p)
	}
	checked := expectLockedBeforeUnlock(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !*checked {
		t.Error("lock not checked before unlock")
	}
	if len(order) != 4 || order[3] != StoppingName {
		t.Errorf("order %v, want %s last", order, StoppingName)
	}
	if _, err := os.Stat(s.Dir); !os.IsNotExist(err) {
		t.Error("dir still exists")
	}
}

func TestRemoveDirGoneCountsAsDeleted(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone")
	if err := removeDir(dir, nil); err != nil {
		t.Error(err)
	}
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeDir(dir, nil); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("dir still exists")
	}
}

// TestSweepHoldsLockWhileDeleting checks that a sweep deletes the content
// of a dead dir while it holds the lock.
func TestSweepHoldsLockWhileDeleting(t *testing.T) {
	skipIfRoot(t)
	home := t.TempDir()
	dead := filepath.Join(SessionsDir(home), "dead")
	if err := os.MkdirAll(dead, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dead, lockName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A dir in the content that cannot be deleted stops the sweep after
	// step 1. The lock must be free again and .lock gone.
	stuck := filepath.Join(dead, "stuck")
	if err := os.MkdirAll(filepath.Join(stuck, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.Chmod(stuck, 0o500)
	defer os.Chmod(stuck, 0o700)
	checked := expectLockedBeforeUnlock(t)
	if _, err := Sweep(home); err == nil {
		t.Fatal("want error")
	}
	if !*checked {
		t.Error("lock not checked before unlock")
	}
	if _, err := os.Stat(filepath.Join(dead, lockName)); !os.IsNotExist(err) {
		t.Errorf(".lock still exists: %v", err)
	}
	if _, err := os.Stat(stuck); err != nil {
		t.Errorf("stuck dir: %v", err)
	}
}

func TestLockDirDetectsReplacedLockFile(t *testing.T) {
	orig := afterLock
	defer func() { afterLock = orig }()
	cases := map[string]func(dir string){
		"deleted": func(dir string) { os.Remove(filepath.Join(dir, lockName)) },
		"replaced": func(dir string) {
			p := filepath.Join(dir, lockName)
			os.Remove(p)
			os.WriteFile(p, nil, 0o600)
		},
	}
	for name, race := range cases {
		t.Run(name, func(t *testing.T) {
			afterLock = race
			_, err := lockDir(t.TempDir())
			if !errors.Is(err, errLockFileGone) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestNewMovesOnAfterLockFileRace(t *testing.T) {
	orig := afterLock
	defer func() { afterLock = orig }()
	home := t.TempDir()
	var raced []string
	afterLock = func(dir string) {
		if len(raced) == 0 {
			// A sweep deletes the dir in the gap.
			os.RemoveAll(dir)
		}
		raced = append(raced, dir)
	}
	s, err := New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(raced) != 2 || s.Dir != raced[1] {
		t.Fatalf("tries %v, session %s", raced, s.Dir)
	}
	if _, err := os.Stat(raced[0]); !os.IsNotExist(err) {
		t.Errorf("first dir: %v", err)
	}
	if err := checkLockFile(s.lock, filepath.Join(s.Dir, lockName)); err != nil {
		t.Error(err)
	}
}

// skipIfRoot skips tests that rely on a read-only dir. root ignores it.
func skipIfRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores dir modes")
	}
}

// expectLockedBeforeUnlock makes removeDir check, right before it unlocks,
// that the lock is still held: a second non-blocking flock must fail. The
// returned flag is set once the check ran.
func expectLockedBeforeUnlock(t *testing.T) *bool {
	orig := beforeUnlock
	t.Cleanup(func() { beforeUnlock = orig })
	checked := new(bool)
	beforeUnlock = func(dir string) {
		*checked = true
		f, err := os.Open(filepath.Join(dir, lockName))
		if err != nil {
			t.Errorf("open lock file: %v", err)
			return
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Errorf("second flock before unlock: %v, want EWOULDBLOCK", err)
		}
	}
	return checked
}
