//go:build unix

package filelock

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

// Lock creates the lock file at path with mode 0600 and takes an exclusive
// lock on it. It refuses a lock file that is a symlink and sets the mode of
// an existing lock file to 0600. It tries without blocking and waits up to
// o.Wait, or until ctx is done. The lock lasts until the file is closed or
// the process dies. The lock file stays.
//
// A file system without working locks gives ENOLCK, EOPNOTSUPP, ENOTSUP or
// ENOSYS. Then Lock returns a nil file and no error, and the caller goes on
// without the lock. macOS has ENOTSUP and EOPNOTSUPP as two values, Linux
// as one.
func Lock(ctx context.Context, path string, o Options) (*os.File, error) {
	flock := o.Flock
	if flock == nil {
		flock = syscall.Flock
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, &os.PathError{Op: "open", Path: path, Err: ErrSymlink}
		}
		return nil, err
	}
	if err := tighten(f); err != nil {
		f.Close()
		return nil, err
	}
	deadline := time.Now().Add(o.Wait)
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
				return nil, ErrTimeout
			}
			select {
			case <-ctx.Done():
				f.Close()
				return nil, ctx.Err()
			case <-time.After(o.Poll):
			}
		default:
			f.Close()
			return nil, err
		}
	}
}

// tighten sets the mode of the open file f to 0600 if it is looser. It
// works on the open file, so it never follows a symlink.
func tighten(f *os.File) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&^0o600 == 0 {
		return nil
	}
	return f.Chmod(0o600)
}

func noLocks(err error) bool {
	return errors.Is(err, syscall.ENOLCK) || errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS)
}
