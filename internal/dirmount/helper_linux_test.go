package dirmount

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// openDir opens dir as the root of a walk.
func openDir(t *testing.T, dir string) int {
	t.Helper()
	fd, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}

// walkOnThread runs walk as the helper does, on its own thread with
// umask 0.
func walkOnThread(root int, path string, create bool) (ino uint64, err error) {
	err = onThread(func() error {
		fd, err := walk(root, path, create)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			return err
		}
		ino = st.Ino
		return nil
	})
	return ino, err
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Ino
}

func TestWalkExisting(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a", "b c"), 0o700); err != nil {
		t.Fatal(err)
	}
	ino, err := walkOnThread(openDir(t, dir), "/a/b c", false)
	if err != nil {
		t.Fatal(err)
	}
	if want := inode(t, filepath.Join(dir, "a", "b c")); ino != want {
		t.Errorf("walk ended on inode %d, want %d", ino, want)
	}
}

func TestWalkCreatesDirs0755(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	ino, err := walkOnThread(openDir(t, dir), "/a/x/y", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a/x", "a/x/y"} {
		fi, err := os.Stat(filepath.Join(dir, p))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o755 {
			t.Errorf("%s mode %o, want 755", p, fi.Mode().Perm())
		}
	}
	// An existing dir keeps its mode.
	if fi, _ := os.Stat(filepath.Join(dir, "a")); fi.Mode().Perm() != 0o700 {
		t.Errorf("a mode %o, want 700", fi.Mode().Perm())
	}
	if want := inode(t, filepath.Join(dir, "a", "x", "y")); ino != want {
		t.Errorf("walk ended on inode %d, want %d", ino, want)
	}
}

func TestWalkNoCreate(t *testing.T) {
	dir := t.TempDir()
	_, err := walkOnThread(openDir(t, dir), "/a/b", false)
	if !errors.Is(err, unix.ENOENT) {
		t.Errorf("err = %v, want ENOENT", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "a")); !os.IsNotExist(err) {
		t.Errorf("a remove walk created a: %v", err)
	}
}

func TestWalkSymlink(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "in"), 0o755); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		// A link out of the root and a link inside it are both refused.
		"out": other,
		"in":  "in",
		"rel": "./in",
	}
	for name, target := range cases {
		if err := os.Symlink(target, filepath.Join(dir, "l-"+name)); err != nil {
			t.Fatal(err)
		}
		for _, create := range []bool{false, true} {
			for _, p := range []string{"/l-" + name, "/l-" + name + "/x/y"} {
				_, err := walkOnThread(openDir(t, dir), p, create)
				if err == nil || !strings.Contains(err.Error(), "symlink or a /proc magic link") {
					t.Errorf("%s create=%v: err = %v", p, create, err)
				}
			}
		}
	}
	for _, d := range []string{filepath.Join(other, "x"), filepath.Join(dir, "in", "x")} {
		if _, err := os.Lstat(d); !os.IsNotExist(err) {
			t.Errorf("walk created %s through a symlink", d)
		}
	}
}

func TestWalkMagicLink(t *testing.T) {
	// /proc/<pid>/root is a magic link to /. A plain symlink check would
	// not see it as a symlink to a path.
	p := "/proc/" + strconv.Itoa(os.Getpid()) + "/root/tmp"
	for _, create := range []bool{false, true} {
		_, err := walkOnThread(openDir(t, "/"), p, create)
		if err == nil || !strings.Contains(err.Error(), "symlink or a /proc magic link") {
			t.Errorf("create=%v: err = %v", create, err)
		}
	}
}

func TestWalkNotDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, create := range []bool{false, true} {
		_, err := walkOnThread(openDir(t, dir), "/f/x", create)
		if err == nil || !strings.Contains(err.Error(), "not a dir") {
			t.Errorf("create=%v: err = %v", create, err)
		}
	}
}

// needKernel skips when the kernel lacks the calls of Linux 6.8.
func needKernel(t *testing.T, err error) {
	t.Helper()
	var m *missingCallError
	if errors.As(err, &m) {
		t.Skip(err)
	}
}

func TestMountOf(t *testing.T) {
	root := openDir(t, "/")
	id, isRoot, err := mountOf(root)
	needKernel(t, err)
	if err != nil {
		t.Fatal(err)
	}
	if !isRoot || id == 0 {
		t.Errorf("/: id %d root %v", id, isRoot)
	}
	pid, isRoot, err := mountOf(openDir(t, "/proc"))
	if err != nil || !isRoot || pid == id {
		t.Errorf("/proc: id %d root %v err %v", pid, isRoot, err)
	}
	// A dir inside a mount is not its root.
	sub := t.TempDir()
	if _, isRoot, err := mountOf(openDir(t, sub)); err != nil || isRoot {
		t.Errorf("%s: root %v err %v", sub, isRoot, err)
	}
	if _, err := mountRootAt(root, sub); err == nil || !strings.Contains(err.Error(), "not the root of a mount") {
		t.Errorf("mountRootAt %s: %v", sub, err)
	}
	if got, err := mountRootAt(root, "/proc"); err != nil || got != pid {
		t.Errorf("mountRootAt /proc = %d, %v", got, err)
	}
}

func TestMountPoint(t *testing.T) {
	id, _, err := mountOf(openDir(t, "/"))
	needKernel(t, err)
	if err != nil {
		t.Fatal(err)
	}
	p, err := mountPoint(id)
	// A seccomp filter of a sandbox can hide statmount too.
	needKernel(t, err)
	if err != nil {
		t.Fatal(err)
	}
	if p != "/" {
		t.Errorf("mount point of / = %q", p)
	}
	pid, _, err := mountOf(openDir(t, "/proc"))
	if err != nil {
		t.Fatal(err)
	}
	if p, err := mountPoint(pid); err != nil || p != "/proc" {
		t.Errorf("mount point of /proc = %q, %v", p, err)
	}
	// Unique ids are 64 bit and never given out twice until a reboot.
	if _, err := mountPoint(1<<63 + 12345); !errors.Is(err, errMountGone) {
		t.Errorf("unknown id: %v, want errMountGone", err)
	}
	if err := probe(openDir(t, "/")); err != nil {
		t.Errorf("probe: %v", err)
	}
}

func statmountBuf(size, mask uint64, off uint32, s string) []byte {
	buf := make([]byte, 4096)
	copy(buf[statmountOffStrings+int(off):], s)
	binary.NativeEndian.PutUint32(buf[0:], uint32(size))
	binary.NativeEndian.PutUint64(buf[statmountOffMask:], mask)
	binary.NativeEndian.PutUint32(buf[statmountOffMntPt:], off)
	return buf
}

func TestParseStatmount(t *testing.T) {
	got, err := parseStatmount(statmountBuf(600, statmountMntPoint|2, 4, "/a b\x00"))
	if err != nil || got != "/a b" {
		t.Errorf("good: %q, %v", got, err)
	}
	bad := map[string][]byte{
		"short":           make([]byte, 100),
		"no mount point":  statmountBuf(600, 2, 0, "/a\x00"),
		"size too big":    statmountBuf(5000, statmountMntPoint, 0, "/a\x00"),
		"size too small":  statmountBuf(100, statmountMntPoint, 0, "/a\x00"),
		"offset past end": statmountBuf(520, statmountMntPoint, 10, "/a\x00"),
		"no terminator":   statmountBuf(514, statmountMntPoint, 0, "/abc"),
	}
	for name, b := range bad {
		if _, err := parseStatmount(b); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestServeNoProcess(t *testing.T) {
	// pid_max is at most 2^22, so this pid never exists.
	res := serve(Request{Op: OpRecord, Pid: 1 << 30})
	if res.Err == "" || !res.Failed() {
		t.Errorf("result %+v", res)
	}
}

func TestEnterOwnNamespaceNeedsRights(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("runs as root")
	}
	res := serve(Request{Op: OpRecord, Pid: os.Getpid(), Items: []Item{{Path: "/proc"}}})
	if !strings.Contains(res.Err, "cannot enter the mount namespace") {
		t.Errorf("err = %q", res.Err)
	}
	if res.Items[0].State != StateSkipped {
		t.Errorf("item = %+v", res.Items[0])
	}
}
