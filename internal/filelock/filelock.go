// Package filelock takes an exclusive lock on a lock file with flock. The
// pins file and the MCP token files use it.
package filelock

import (
	"errors"
	"time"
)

// ErrTimeout means the lock wait ran out.
var ErrTimeout = errors.New("timed out waiting for the lock")

// ErrSymlink means the lock file is a symlink.
var ErrSymlink = errors.New("the lock file is a symlink")

// Options set how Lock waits and opens the file.
type Options struct {
	// Wait is the longest wait for the lock.
	Wait time.Duration
	// Poll is the pause between two tries.
	Poll time.Duration
	// Flock is the lock call. nil means syscall.Flock. Tests replace it.
	Flock func(fd, how int) error
}
