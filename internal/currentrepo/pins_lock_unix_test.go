//go:build unix

package currentrepo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"stillsuit/internal/config"
)

func shortLockWait(t *testing.T) {
	t.Helper()
	oldWait, oldPoll := pinsLockWait, pinsLockPoll
	pinsLockWait, pinsLockPoll = 300*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { pinsLockWait, pinsLockPoll = oldWait, oldPoll })
}

func fakeFlock(t *testing.T, err error) {
	t.Helper()
	old := flock
	flock = func(int, int) error { return err }
	t.Cleanup(func() { flock = old })
}

// holdLock takes the pins lock through another open file, as another
// stillsuit start would.
func holdLock(t *testing.T, p Pins) *os.File {
	t.Helper()
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(p.Dir, pinsLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPinsLockTimeout(t *testing.T) {
	shortLockWait(t)
	p, _ := testPins(t)
	fakeRead(t, topLevel(), nil)
	s := check(t, p, config.Config{})
	holdLock(t, p)
	start := time.Now()
	_, err := s.Write()
	if err == nil || !strings.Contains(err.Error(), "the lock ~/.config/stillsuit/pins.lock") {
		t.Errorf("Write = %v", err)
	}
	if d := time.Since(start); d < pinsLockWait {
		t.Errorf("gave up after %v", d)
	}
	if _, err := os.Stat(pinsPath(p)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file written: %v", err)
	}
}

func TestPinsLockWaits(t *testing.T) {
	shortLockWait(t)
	pinsLockWait = 5 * time.Second
	p, _ := testPins(t)
	fakeRead(t, topLevel(), nil)
	s := check(t, p, config.Config{})
	f := holdLock(t, p)
	go func() {
		time.Sleep(100 * time.Millisecond)
		f.Close()
	}()
	if lines, err := s.Write(); err != nil || lines == nil {
		t.Errorf("Write = %v, %v", lines, err)
	}
}

func TestPinsLockDefaultWait(t *testing.T) {
	if pinsLockWait != 10*time.Second {
		t.Errorf("wait = %v", pinsLockWait)
	}
}

// Without working locks the write runs without the lock.
func TestPinsNoLocks(t *testing.T) {
	for _, e := range []syscall.Errno{syscall.ENOLCK, syscall.EOPNOTSUPP, syscall.ENOTSUP, syscall.ENOSYS} {
		fakeFlock(t, e)
		p, _ := testPins(t)
		fakeRead(t, topLevel(), nil)
		if lines, err := check(t, p, config.Config{}).Write(); err != nil || lines == nil {
			t.Errorf("%v: Write = %v, %v", e, lines, err)
		}
	}
}

func TestPinsLockError(t *testing.T) {
	fakeFlock(t, syscall.EIO)
	p, _ := testPins(t)
	fakeRead(t, topLevel(), nil)
	_, err := check(t, p, config.Config{}).Write()
	if err == nil || err.Error() != "pins: lock ~/.config/stillsuit/pins.lock: "+syscall.EIO.Error() {
		t.Errorf("Write = %v", err)
	}
	if _, err := os.Stat(pinsPath(p)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file written: %v", err)
	}
}

// A lock file that cannot be created fails the write.
func TestPinsLockOpenError(t *testing.T) {
	p, _ := testPins(t)
	if err := os.MkdirAll(filepath.Join(p.Dir, pinsLockName), 0o700); err != nil {
		t.Fatal(err)
	}
	fakeRead(t, topLevel(), nil)
	s, err := p.Check(context.Background(), testDir, config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(); err == nil || !strings.HasPrefix(err.Error(), "pins: lock ~/.config/stillsuit/pins.lock: ") {
		t.Errorf("Write = %v", err)
	}
}
