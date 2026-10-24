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
	return f, nil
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
