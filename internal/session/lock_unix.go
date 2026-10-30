//go:build unix

package session

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

const locksSupported = true

// lockDir creates the lock file in dir and takes an exclusive lock on it
// without blocking. The lock lasts until the file is closed or the
// process dies, so a crashed run leaves an unlocked dir behind.
func lockDir(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	afterLock(dir)
	// A sweep may have deleted .lock between our open and our lock. Then
	// we hold a lock on a deleted file, which protects nothing.
	if err := checkLockFile(f, filepath.Join(dir, lockName)); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// afterLock runs between taking the lock and checking the lock file.
// Tests replace it to simulate a sweep in that gap.
var afterLock = func(dir string) {}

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
	cur, err := os.Stat(path)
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

// lockDirIfExists is like lockDir but does not create the lock file. It
// returns a nil file and no error if there is none.
func lockDirIfExists(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
