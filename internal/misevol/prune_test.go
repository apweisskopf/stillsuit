//go:build unix

package misevol

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pruneSetup holds a store with volumes in each state that prune knows.
type pruneSetup struct {
	s       *Store
	p       *fakePodman
	project string
	fresh   string
	stale   string
	noStamp string
	used    string
	locked  string
	gone    string
	orphan  string
	lock    *Lock
}

func newPruneSetup(t *testing.T) *pruneSetup {
	t.Helper()
	s, p := testStore(t)
	ctx := context.Background()
	project := t.TempDir()
	x := &pruneSetup{s: s, p: p, project: project}
	p.images["stillsuit-test"] = []string{"live"}
	add := func(dir, stamp string) string {
		name := s.VolumeName(dir)
		if _, err := s.EnsureVolume(ctx, name, dir); err != nil {
			t.Fatal(err)
		}
		if stamp != "" {
			if err := s.WriteStamp(name, stamp); err != nil {
				t.Fatal(err)
			}
		}
		// Every volume has a lock file from its start.
		l, err := s.TryLock(name)
		if err != nil {
			t.Fatal(err)
		}
		l.Release()
		return name
	}
	mk := func(name string) string {
		d := filepath.Join(project, name)
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		return d
	}
	x.fresh = add(mk("fresh"), "live")
	x.stale = add(mk("stale"), "old")
	x.noStamp = add(mk("nostamp"), "")
	x.used = add(mk("used"), "old")
	p.users[x.used] = []string{"stillsuit-abc"}
	x.locked = add(mk("locked"), "old")
	l, err := s.TryLock(x.locked)
	if err != nil || l == nil {
		t.Fatal(err)
	}
	x.lock = l
	t.Cleanup(func() { l.Release() })
	x.gone = add(filepath.Join(project, "gone"), "live")
	// A stamp file with no volume, and a file prune does not know.
	x.orphan = s.VolumeName("/orphan")
	if err := s.WriteStamp(x.orphan, "live"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "other.stamp"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.calls = nil
	return x
}

func (x *pruneSetup) exists(name string) bool {
	_, ok := x.p.volumes[name]
	return ok
}

func (x *pruneSetup) files(t *testing.T, name string) (stamp, lock bool) {
	t.Helper()
	sp, _ := x.s.StampPath(name)
	lp, _ := x.s.LockPath(name)
	_, err := os.Stat(sp)
	stamp = err == nil
	_, err = os.Stat(lp)
	lock = err == nil
	return
}

func TestPruneAfterBuild(t *testing.T) {
	x := newPruneSetup(t)
	var stderr bytes.Buffer
	var log []string
	err := x.s.Prune(context.Background(), PruneOptions{
		Stderr: &stderr,
		Logf:   func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name         string
		kept         bool
		stamp, lockf bool
	}{
		{x.fresh, true, true, true},
		{x.stale, false, false, false},
		{x.noStamp, false, false, false},
		{x.used, true, true, true},
		{x.locked, true, true, true},
		// After a build the project dir does not count.
		{x.gone, true, true, true},
	} {
		if got := x.exists(c.name); got != c.kept {
			t.Errorf("%s kept = %v", c.name, got)
		}
		stamp, lockf := x.files(t, c.name)
		if stamp != c.stamp || lockf != c.lockf {
			t.Errorf("%s stamp %v lock %v", c.name, stamp, lockf)
		}
	}
	if stamp, lockf := x.files(t, x.orphan); stamp || lockf {
		t.Errorf("orphan stamp %v lock %v", stamp, lockf)
	}
	if _, err := os.Stat(filepath.Join(x.s.Dir, "other.stamp")); err != nil {
		t.Errorf("other.stamp: %v", err)
	}
	// A volume in use is never removed, also not tried without a check.
	// A volume to keep needs no in-use check.
	for _, c := range x.p.calls {
		if c == "rm "+x.used || c == "rm "+x.locked || c == "ps "+x.locked || c == "ps "+x.fresh || c == "ps "+x.gone {
			t.Errorf("call %q", c)
		}
	}
	want := fmt.Sprintf("stillsuit: removed mise volume %s of %s\n", x.stale, filepath.Join(x.project, "stale"))
	if !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", stderr.String(), want)
	}
	if n := strings.Count(stderr.String(), "\n"); n != 2 {
		t.Errorf("stderr has %d lines:\n%s", n, stderr.String())
	}
	logText := strings.Join(log, "\n")
	for _, w := range []string{"removed mise volume " + x.noStamp, x.used + " of", "in use, kept", x.locked + " of", "lock held, skipped", "stamp of mise volume " + x.orphan} {
		if !strings.Contains(logText, w) {
			t.Errorf("log lacks %q:\n%s", w, logText)
		}
	}
}

func TestPruneCommand(t *testing.T) {
	x := newPruneSetup(t)
	var stderr bytes.Buffer
	if err := x.s.Prune(context.Background(), PruneOptions{Command: true, Stderr: &stderr}); err != nil {
		t.Fatal(err)
	}
	if x.exists(x.gone) {
		t.Error("volume of a gone project dir kept")
	}
	if stamp, lockf := x.files(t, x.gone); stamp || lockf {
		t.Errorf("gone stamp %v lock %v", stamp, lockf)
	}
	if !x.exists(x.fresh) || !x.exists(x.used) || !x.exists(x.locked) {
		t.Error("removed a volume to keep")
	}
	want := fmt.Sprintf("stillsuit: mise volume %s of %s is in use, kept\n", x.used, filepath.Join(x.project, "used"))
	if !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", stderr.String(), want)
	}
	if n := strings.Count(stderr.String(), "\n"); n != 4 {
		t.Errorf("stderr has %d lines:\n%s", n, stderr.String())
	}
}

func TestPruneInUseAtRemove(t *testing.T) {
	x := newPruneSetup(t)
	// A container starts on the volume after the check. podman refuses.
	x.p.rmErr[x.stale] = ErrVolumeInUse
	if err := x.s.Prune(context.Background(), PruneOptions{}); err != nil {
		t.Fatal(err)
	}
	if !x.exists(x.stale) {
		t.Error("volume removed")
	}
	if stamp, lockf := x.files(t, x.stale); !stamp || !lockf {
		t.Errorf("stamp %v lock %v", stamp, lockf)
	}
}

// newImageAfterList adds an image after the first image list, as a start
// that builds it and writes its stamp while prune runs.
type newImageAfterList struct {
	*fakePodman
	lists int
}

func (f *newImageAfterList) ImageIDs(ctx context.Context, repo string) ([]string, error) {
	f.lists++
	if f.lists == 2 {
		f.images[repo] = append(f.images[repo], "new")
	}
	return f.fakePodman.ImageIDs(ctx, repo)
}

func TestPruneStampOfNewImage(t *testing.T) {
	x := newPruneSetup(t)
	if err := x.s.WriteStamp(x.stale, "new"); err != nil {
		t.Fatal(err)
	}
	f := &newImageAfterList{fakePodman: x.p}
	x.s.Podman = f
	if err := x.s.Prune(context.Background(), PruneOptions{}); err != nil {
		t.Fatal(err)
	}
	if !x.exists(x.stale) {
		t.Error("volume with the stamp of a new image removed")
	}
	if got, _ := x.s.ReadStamp(x.stale); got != "new" {
		t.Errorf("stamp = %q", got)
	}
	if x.exists(x.noStamp) {
		t.Error("noStamp kept")
	}
	if f.lists < 2 {
		t.Errorf("images listed %d times", f.lists)
	}
}

func TestPruneRemoveFails(t *testing.T) {
	x := newPruneSetup(t)
	x.p.rmErr[x.stale] = errors.New("storage broken")
	var stderr bytes.Buffer
	err := x.s.Prune(context.Background(), PruneOptions{Stderr: &stderr})
	if err == nil {
		t.Fatal("no error")
	}
	if !strings.Contains(stderr.String(), "warning: cannot remove mise volume "+x.stale) || !strings.Contains(stderr.String(), "storage broken") {
		t.Errorf("stderr %q", stderr.String())
	}
	if stamp, lockf := x.files(t, x.stale); !stamp || !lockf {
		t.Errorf("stamp %v lock %v", stamp, lockf)
	}
	// The others are still pruned.
	if x.exists(x.noStamp) {
		t.Error("noStamp kept")
	}
}

func TestPruneDeletesLockLast(t *testing.T) {
	x := newPruneSetup(t)
	var order []string
	removeFile = func(path string) error {
		if strings.HasSuffix(path, ".lock") {
			if !held(t, path) {
				t.Errorf("%s deleted while not held", path)
			}
			stamp := strings.TrimSuffix(path, ".lock") + ".stamp"
			if _, err := os.Stat(stamp); !os.IsNotExist(err) {
				t.Errorf("%s deleted before the stamp", path)
			}
		}
		order = append(order, filepath.Base(path))
		return os.Remove(path)
	}
	defer func() { removeFile = os.Remove }()
	if err := x.s.Prune(context.Background(), PruneOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{x.stale, x.noStamp, x.orphan} {
		i, j := indexOf(order, name+".stamp"), indexOf(order, name+".lock")
		if name == x.noStamp {
			i = -2
		}
		if j < 0 || i >= j {
			t.Errorf("%s: delete order %v", name, order)
		}
	}
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

func TestPruneOrphanWithVolume(t *testing.T) {
	s, p := testStore(t)
	// A volume without the label, made by hand. Its stamp stays.
	name := s.VolumeName("/x")
	p.volumes[name] = map[string]string{}
	if err := s.WriteStamp(name, "old"); err != nil {
		t.Fatal(err)
	}
	if err := s.Prune(context.Background(), PruneOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ReadStamp(name); got != "old" {
		t.Errorf("stamp = %q", got)
	}
}

func TestPruneSkipsOtherNames(t *testing.T) {
	s, p := testStore(t)
	// A volume with the label and a name that is not ours.
	p.volumes["stillsuit-test-mise-../x"] = map[string]string{s.LabelKey: "/gone"}
	if err := s.Prune(context.Background(), PruneOptions{Command: true}); err != nil {
		t.Fatal(err)
	}
	if len(p.volumes) != 1 {
		t.Error("removed a volume with a bad name")
	}
}

func TestProjectGone(t *testing.T) {
	dir := t.TempDir()
	for path, want := range map[string]bool{
		dir:                       false,
		filepath.Join(dir, "x"):   true,
		"":                        false,
		"relative/path/not/there": false,
	} {
		if got := projectGone(path); got != want {
			t.Errorf("projectGone(%q) = %v", path, got)
		}
	}
}
