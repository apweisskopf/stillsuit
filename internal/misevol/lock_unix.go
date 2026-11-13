//go:build unix

package misevol

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"stillsuit/internal/session"
)

// Lock is a held lock on the lock file of one volume.
type Lock struct {
	f    *os.File
	path string
}

// Path returns the lock file.
func (l *Lock) Path() string { return l.path }

// Release releases the lock. It keeps the lock file.
func (l *Lock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// WaitLine is the line Lock prints when another process holds the lock.
const WaitLine = "stillsuit: waiting for another start of this project to fill the mise volume"

// pollInterval is how often Lock tries again while the lock is held.
var pollInterval = 100 * time.Millisecond

// Lock takes the lock of the volume. If another process holds it, Lock
// prints WaitLine on wait once and waits without a time limit. It returns
// ctx.Err() when ctx ends first. Any other error names the lock file.
// After it took the lock, it checks that the file at the path is still the
// file it locked. Prune may have deleted it. It then locks the new file.
func (s *Store) Lock(ctx context.Context, name string, wait io.Writer) (*Lock, error) {
	path, err := s.LockPath(name)
	if err != nil {
		return nil, err
	}
	if err := session.EnsurePrivateDir(s.Dir); err != nil {
		return nil, fmt.Errorf("mise volume lock %s: %w", path, err)
	}
	waited := false
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		l, err := tryLock(path)
		if err != nil {
			return nil, fmt.Errorf("mise volume lock %s: %w", path, err)
		}
		if l != nil {
			afterLock(path)
			err := checkLockFile(l.f, path)
			if err == nil {
				return l, nil
			}
			l.Release()
			if !errors.Is(err, errLockFileGone) {
				return nil, fmt.Errorf("mise volume lock %s: %w", path, err)
			}
			continue
		}
		if !waited && wait != nil {
			fmt.Fprintln(wait, WaitLine)
		}
		waited = true
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// TryLock takes the lock of the volume without waiting. It returns nil
// and no error when the lock is held, or when the lock file changed while
// it locked it.
func (s *Store) TryLock(name string) (*Lock, error) {
	path, err := s.LockPath(name)
	if err != nil {
		return nil, err
	}
	if err := session.EnsurePrivateDir(s.Dir); err != nil {
		return nil, fmt.Errorf("mise volume lock %s: %w", path, err)
	}
	l, err := tryLock(path)
	if err != nil {
		return nil, fmt.Errorf("mise volume lock %s: %w", path, err)
	}
	if l == nil {
		return nil, nil
	}
	afterLock(path)
	if err := checkLockFile(l.f, path); err != nil {
		l.Release()
		if errors.Is(err, errLockFileGone) {
			return nil, nil
		}
		return nil, fmt.Errorf("mise volume lock %s: %w", path, err)
	}
	return l, nil
}

// tryLock opens or creates the lock file and locks it without blocking.
// It returns nil and no error when another process holds the lock.
func tryLock(path string) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil
		}
		return nil, err
	}
	return &Lock{f: f, path: path}, nil
}

// afterLock runs between taking the lock and checking the lock file.
// Tests replace it to simulate a prune in that gap.
var afterLock = func(path string) {}

// errLockFileGone means the locked file is no longer the lock file.
var errLockFileGone = errors.New("lock file was deleted while locking")

// checkLockFile checks that f is still the file at path: it is not deleted
// and path has the same inode on the same device.
func checkLockFile(f *os.File, path string) error {
	locked, err := f.Stat()
	if err != nil {
		return err
	}
	if st, ok := locked.Sys().(*syscall.Stat_t); ok && st.Nlink == 0 {
		return errLockFileGone
	}
	cur, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return errLockFileGone
	}
	if err != nil {
		return err
	}
	if !os.SameFile(locked, cur) {
		return errLockFileGone
	}
	return nil
}
