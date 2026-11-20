//go:build unix

package filelock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

var quick = Options{Wait: 200 * time.Millisecond, Poll: 5 * time.Millisecond}

// hold takes the lock through another open file, as another process would.
func hold(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	f, err := Lock(context.Background(), path, quick)
	if err != nil || f == nil {
		t.Fatalf("Lock = %v, %v", f, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", fi.Mode().Perm(), err)
	}
	// A second lock waits for the first.
	if _, err := Lock(context.Background(), path, quick); !errors.Is(err, ErrTimeout) {
		t.Errorf("second Lock = %v", err)
	}
	f.Close()
	g, err := Lock(context.Background(), path, quick)
	if err != nil || g == nil {
		t.Fatalf("Lock after close = %v, %v", g, err)
	}
	g.Close()
}

func TestLockTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	hold(t, path)
	start := time.Now()
	if _, err := Lock(context.Background(), path, quick); !errors.Is(err, ErrTimeout) {
		t.Errorf("Lock = %v", err)
	}
	if d := time.Since(start); d < quick.Wait {
		t.Errorf("gave up after %v", d)
	}
}

func TestLockWaits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	h := hold(t, path)
	go func() {
		time.Sleep(50 * time.Millisecond)
		h.Close()
	}()
	o := quick
	o.Wait = 5 * time.Second
	f, err := Lock(context.Background(), path, o)
	if err != nil || f == nil {
		t.Fatalf("Lock = %v, %v", f, err)
	}
	f.Close()
}

func TestLockCanceled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	hold(t, path)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	o := quick
	o.Wait = 5 * time.Second
	if _, err := Lock(ctx, path, o); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Lock = %v", err)
	}
}

// Without working locks Lock returns no file and no error.
func TestNoLocks(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.ENOLCK, syscall.EOPNOTSUPP, syscall.ENOTSUP, syscall.ENOSYS} {
		o := quick
		o.Flock = func(int, int) error { return errno }
		f, err := Lock(context.Background(), filepath.Join(t.TempDir(), "x.lock"), o)
		if f != nil || err != nil {
			t.Errorf("%v: Lock = %v, %v", errno, f, err)
		}
	}
}

func TestLockError(t *testing.T) {
	o := quick
	o.Flock = func(int, int) error { return syscall.EIO }
	if _, err := Lock(context.Background(), filepath.Join(t.TempDir(), "x.lock"), o); !errors.Is(err, syscall.EIO) {
		t.Errorf("Lock = %v", err)
	}
}

// A lock tightens a loose mode and refuses a symlink.
func TestModeAndSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.lock")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := Lock(context.Background(), path, quick)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("lock left the mode %v", fi.Mode().Perm())
	}

	link := filepath.Join(dir, "link.lock")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(context.Background(), link, quick); !errors.Is(err, ErrSymlink) {
		t.Errorf("Lock on a symlink = %v", err)
	}
}
