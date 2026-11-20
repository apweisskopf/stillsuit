package currentrepo

import (
	"context"
	"errors"
	"os"

	"stillsuit/internal/filelock"
)

// flock is the lock call of filelock. nil means syscall.Flock. Tests
// replace it.
var flock func(fd, how int) error

// lockPins creates the lock file at path and takes an exclusive lock on it.
// It tries without blocking and waits up to pinsLockWait. The lock lasts
// until the file is closed or the process dies. The lock file stays.
//
// A file system without working locks, or a system without file locks,
// gives a nil file and no error, and the write runs without the lock. See
// filelock.Lock.
func lockPins(path string) (*os.File, error) {
	f, err := filelock.Lock(context.Background(), path, filelock.Options{Wait: pinsLockWait, Poll: pinsLockPoll, Flock: flock})
	if errors.Is(err, filelock.ErrTimeout) {
		return nil, errLockTimeout
	}
	return f, err
}
