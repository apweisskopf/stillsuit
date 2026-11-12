//go:build !unix

package misevol

import (
	"context"
	"errors"
	"io"
)

// No file locks here, so every lock call fails.
var errNoLocks = errors.New("mise volume lock: file locks are not supported")

// Lock is a held lock on the lock file of one volume.
type Lock struct{ path string }

// Path returns the lock file.
func (l *Lock) Path() string { return l.path }

// Release does nothing here.
func (l *Lock) Release() error { return nil }

// WaitLine is the line Lock prints when another process holds the lock.
const WaitLine = "stillsuit: waiting for another start of this project to fill the mise volume"

func (s *Store) Lock(ctx context.Context, name string, wait io.Writer) (*Lock, error) {
	return nil, errNoLocks
}

func (s *Store) TryLock(name string) (*Lock, error) { return nil, errNoLocks }
