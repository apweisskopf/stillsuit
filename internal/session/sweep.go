package session

import (
	"os"
	"path/filepath"
	"time"
)

// lockName is the lock file inside each session dir.
const lockName = ".lock"

// StoppingName is the empty file that marks a session as ending. The
// control channel creates it. removeDir deletes it right before it
// releases the lock, so a session that holds its lock and has no stopping
// file is not ending.
const StoppingName = "stopping"

// graceAge is how old a session dir without a lock file must be before
// Sweep removes it. A new dir has no lock file for a short moment.
const graceAge = time.Minute

// Sweep removes session dirs left by crashed runs. It removes a dir only
// if its lock can be taken without blocking, so a live session in another
// project is never touched. It returns the removed dirs. On systems
// without file locks it removes nothing.
func Sweep(homeDir string) ([]string, error) {
	if !locksSupported {
		return nil, nil
	}
	base := SessionsDir(homeDir)
	entries, err := os.ReadDir(base)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var removed []string
	var firstErr error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(base, e.Name())
		lock, err := lockDirIfExists(dir)
		if err != nil {
			// Locked by a live session, or locking failed.
			continue
		}
		if lock == nil {
			// No lock file. Leave young dirs alone.
			info, err := e.Info()
			if err != nil || time.Since(info.ModTime()) < graceAge {
				continue
			}
		}
		// removeDir releases the lock before it deletes .lock.
		if err := removeDir(dir, lock); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			removed = append(removed, dir)
		}
	}
	return removed, firstErr
}

// Orphaned reports whether the session dir with this id belongs to no live
// session. That is the case if the dir is gone, if its lock is free or if it
// has no lock file and is older than graceAge. The app uses it to decide
// whether a labelled container is left over from a crashed run. id must be
// one clean path element. On systems without file locks it returns false.
func Orphaned(homeDir, id string) bool {
	if id == "" || id != filepath.Base(id) || id == "." || id == ".." {
		return false
	}
	return orphanedDir(filepath.Join(SessionsDir(homeDir), id))
}

// Running reports whether a live session holds the session dir. It is the
// opposite of Orphaned and uses the same rule as the sweep. When the lock
// is free, it takes it and lets go of it at once. On systems without file
// locks it returns true.
func Running(dir string) bool {
	return !orphanedDir(dir)
}

// orphanedDir is Orphaned for a session dir path.
func orphanedDir(dir string) bool {
	if !locksSupported {
		return false
	}
	info, err := os.Stat(dir)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil {
		return false
	}
	lock, err := lockDirIfExists(dir)
	if err != nil {
		return false
	}
	if lock == nil {
		return time.Since(info.ModTime()) >= graceAge
	}
	lock.Close()
	return true
}
