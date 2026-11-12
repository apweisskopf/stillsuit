//go:build unix

package misevol

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// held reports whether another open file holds the lock on path.
func held(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		return false
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal(err)
	}
	return true
}

func TestLockDirMode(t *testing.T) {
	s, _ := testStore(t)
	name := s.VolumeName("/p")
	l, err := s.Lock(context.Background(), name, nil)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(s.Dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("new dir mode %v, %v", st.Mode(), err)
	}
	if st, err := os.Stat(l.Path()); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("lock file mode %v, %v", st.Mode(), err)
	}
	if !held(t, l.Path()) {
		t.Error("lock not held")
	}
	l.Release()
	if held(t, l.Path()) {
		t.Error("lock held after release")
	}
	// A dir that exists with another mode gets 0700.
	if err := os.Chmod(s.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err = s.TryLock(name)
	if err != nil || l == nil {
		t.Fatalf("TryLock = %v, %v", l, err)
	}
	l.Release()
	if st, _ := os.Stat(s.Dir); st.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v", st.Mode())
	}
}

func TestLockWaitsAndCtrlC(t *testing.T) {
	s, _ := testStore(t)
	name := s.VolumeName("/p")
	first, err := s.TryLock(name)
	if err != nil || first == nil {
		t.Fatalf("TryLock = %v, %v", first, err)
	}
	// A second try does not wait.
	if l, err := s.TryLock(name); l != nil || err != nil {
		t.Fatalf("second TryLock = %v, %v", l, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	var wait bytes.Buffer
	l, err := s.Lock(ctx, name, &wait)
	if l != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("Lock = %v, %v", l, err)
	}
	if wait.String() != WaitLine+"\n" {
		t.Errorf("wait output %q", wait.String())
	}

	// The wait ends when the first lock goes.
	released := make(chan struct{})
	time.AfterFunc(200*time.Millisecond, func() { first.Release(); close(released) })
	wait.Reset()
	l, err = s.Lock(context.Background(), name, &wait)
	<-released
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
	if wait.String() != WaitLine+"\n" {
		t.Errorf("wait output %q", wait.String())
	}
	// A free lock prints nothing.
	wait.Reset()
	l, err = s.Lock(context.Background(), name, &wait)
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
	if wait.Len() != 0 {
		t.Errorf("wait output %q", wait.String())
	}
}

func TestLockOtherVolume(t *testing.T) {
	s, _ := testStore(t)
	a, err := s.Lock(context.Background(), s.VolumeName("/a"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var wait bytes.Buffer
	b, err := s.Lock(ctx, s.VolumeName("/b"), &wait)
	if err != nil {
		t.Fatal(err)
	}
	b.Release()
	if wait.Len() != 0 {
		t.Errorf("waited for another volume: %q", wait.String())
	}
}

func TestLockRecheckDeletedFile(t *testing.T) {
	s, _ := testStore(t)
	name := s.VolumeName("/p")
	path, _ := s.LockPath(name)
	calls := 0
	afterLock = func(p string) {
		calls++
		// A prune deletes the lock file in the gap, once.
		if calls == 1 {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer func() { afterLock = func(string) {} }()
	l, err := s.Lock(context.Background(), name, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	if calls != 2 {
		t.Errorf("locked %d times, want 2", calls)
	}
	locked, _ := l.f.Stat()
	cur, err := os.Stat(path)
	if err != nil || !os.SameFile(locked, cur) {
		t.Errorf("holds a lock on another file than %s: %v", path, err)
	}
	if !held(t, path) {
		t.Error("lock file not held")
	}
}

func TestTryLockRecheckReplacedFile(t *testing.T) {
	s, _ := testStore(t)
	name := s.VolumeName("/p")
	afterLock = func(p string) {
		// The file is replaced by another one in the gap.
		os.Remove(p)
		os.WriteFile(p, nil, 0o600)
	}
	defer func() { afterLock = func(string) {} }()
	l, err := s.TryLock(name)
	if l != nil || err != nil {
		t.Errorf("TryLock = %v, %v", l, err)
	}
}

func TestLockFails(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores file modes")
	}
	s, _ := testStore(t)
	name := s.VolumeName("/p")
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path, _ := s.LockPath(name)
	// A dir in place of the lock file cannot be opened for writing.
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := s.Lock(context.Background(), name, nil)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("Lock error = %v, want it to name %s", err, path)
	}
	os.Remove(path)
	// A symlink in place of the lock file is refused.
	if err := os.Symlink(t.TempDir()+"/x", path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TryLock(name); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("TryLock error = %v", err)
	}
}
