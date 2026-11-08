//go:build unix

package currentrepo

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// flock is syscall.Flock. Tests replace it.
var flock = syscall.Flock

// lockPins creates the lock file at path and takes an exclusive lock on it.
// It tries without blocking and waits up to pinsLockWait. The lock lasts
// until the file is closed or the process dies. The lock file stays.
//
// A file system without working locks gives ENOLCK, EOPNOTSUPP, ENOTSUP or
// ENOSYS. Then lockPins returns a nil file and no error, and the write runs
// without the lock. macOS has ENOTSUP and EOPNOTSUPP as two values, Linux
// as one.
func lockPins(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(pinsLockWait)
	for {
		err := flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return f, nil
		case noLocks(err):
			f.Close()
			return nil, nil
		case errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR):
			if !time.Now().Before(deadline) {
				f.Close()
				return nil, errLockTimeout
			}
			time.Sleep(pinsLockPoll)
		default:
			f.Close()
			return nil, err
		}
	}
}

func noLocks(err error) bool {
	return errors.Is(err, syscall.ENOLCK) || errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS)
}
