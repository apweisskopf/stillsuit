//go:build integration && linux

package dirmount

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"stillsuit/internal/image"
)

// helperContainer is a running test container for the helper.
type helperContainer struct {
	name string
	pid  int
}

func (c *helperContainer) sh(script string) (string, error) {
	return c.shAs("", script)
}

// shAs runs script as user, or as the container user when user is empty.
func (c *helperContainer) shAs(user, script string) (string, error) {
	args := []string{"exec"}
	if user != "" {
		args = append(args, "--user", user)
	}
	args = append(args, c.name, "sh", "-c", script)
	out, err := exec.Command("podman", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// mustSh runs script as the container user and fails t on an error. t is
// the test or subtest that runs it, so a failure does not stop the others.
func (c *helperContainer) mustSh(t *testing.T, script string) string {
	t.Helper()
	return c.mustShAs(t, "", script)
}

func (c *helperContainer) mustShAs(t *testing.T, user, script string) string {
	t.Helper()
	out, err := c.shAs(user, script)
	if err != nil {
		t.Fatalf("in container: %s: %v\n%s", script, err, out)
	}
	return out
}

// mounts counts the mounts at path in the container. Test paths hold no
// space, so mountinfo needs no unescaping.
func (c *helperContainer) mounts(t *testing.T, path string) int {
	t.Helper()
	out := c.mustSh(t, `awk -v p='`+path+`' '$5 == p' /proc/self/mountinfo | wc -l`)
	n, err := strconv.Atoi(out)
	if err != nil {
		t.Fatalf("mount count %q: %v", out, err)
	}
	return n
}

// skipWithoutRootlessPodman skips unless podman runs rootless and the
// kernel has the calls of Linux 6.8.
func skipWithoutRootlessPodman(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("no podman")
	}
	out, err := exec.Command("podman", "info", "--format", "{{.Host.Security.Rootless}}").Output()
	if err != nil {
		t.Skipf("podman info: %v", err)
	}
	if strings.TrimSpace(string(out)) != "true" {
		t.Skip("podman is not rootless")
	}
	err = onThread(func() error {
		root, err := openRoot()
		if err != nil {
			return err
		}
		defer unix.Close(root)
		return probe(root)
	})
	var m *missingCallError
	if errors.As(err, &m) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func startHelperContainer(t *testing.T, proj string) *helperContainer {
	t.Helper()
	tag, _, err := image.TestImage(t.Context())
	if err != nil {
		t.Fatalf("image: %v", err)
	}
	name := "stillsuit-test-dirmount-" + strconv.Itoa(os.Getpid())
	exec.Command("podman", "rm", "-f", "-t0", name).Run()
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t0", name).Run() })
	user := strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
	args := []string{"run", "-d", "--rm", "--init", "--name", name,
		"--userns=keep-id", "--user", user,
		"--cap-drop=ALL", "--security-opt=no-new-privileges",
		"-v", proj + ":" + proj,
		tag, "sleep", "infinity"}
	if out, err := exec.Command("podman", args...).CombinedOutput(); err != nil {
		t.Fatalf("podman run: %v\n%s", err, out)
	}
	out, err := exec.Command("podman", "inspect", "--format", "{{.State.Pid}}", name).Output()
	if err != nil {
		t.Fatalf("podman inspect: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 0 {
		t.Fatalf("pid %q: %v", out, err)
	}
	return &helperContainer{name: name, pid: pid}
}

func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHelperLinuxRootless(t *testing.T) {
	skipWithoutRootlessPodman(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The project dir is one level down, so a dir can contain it.
	top := filepath.Join(base, "top")
	proj := filepath.Join(top, "proj")
	mkdirs(t, proj)
	c := startHelperContainer(t, proj)
	ctx := t.Context()
	// The default runner starts the test binary, passed as fd 3, and
	// TestMain switches it into helper mode.
	var run Unshare

	attachItems := func(ns uint64, items ...Item) Result {
		t.Helper()
		res, err := run.Run(ctx, Request{Op: OpAttach, Pid: c.pid, MntNS: ns, Items: items})
		if err != nil {
			t.Fatalf("attach %+v: %v", items, err)
		}
		return res
	}
	attach := func(ns uint64, paths ...string) Result {
		t.Helper()
		var items []Item
		for _, p := range paths {
			items = append(items, Item{Path: p})
		}
		return attachItems(ns, items...)
	}
	detach := func(ns uint64, items ...Item) Result {
		t.Helper()
		res, err := run.Run(ctx, Request{Op: OpDetach, Pid: c.pid, MntNS: ns, Items: items})
		if err != nil {
			t.Fatalf("detach %v: %v", items, err)
		}
		return res
	}
	mustMount := func(res Result) []uint64 {
		t.Helper()
		if res.Failed() {
			t.Fatalf("result %+v", res)
		}
		var ids []uint64
		for _, it := range res.Items {
			if it.State != StateMounted || it.MountID == 0 {
				t.Fatalf("item %+v", it)
			}
			ids = append(ids, it.MountID)
		}
		return ids
	}

	// Record: the project mount has an id. /usr is no mount root. A
	// magic link on the path is refused. Neither gets an id.
	res, err := run.Run(ctx, Request{Op: OpRecord, Pid: c.pid, Items: []Item{
		{Path: proj}, {Path: "/usr"}, {Path: "/proc/1/root/usr"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Err != "" || res.MntNS == 0 {
		t.Fatalf("record %+v", res)
	}
	ns := res.MntNS
	if it := res.Items[0]; it.State != StateRecorded || it.MountID == 0 {
		t.Errorf("record proj %+v", it)
	}
	if it := res.Items[1]; it.State != StateFailed || it.MountID != 0 || !strings.Contains(it.Err, "not the root of a mount") {
		t.Errorf("record /usr %+v", it)
	}
	if it := res.Items[2]; it.State != StateFailed || it.MountID != 0 || !strings.Contains(it.Err, "magic link") {
		t.Errorf("record magic link %+v", it)
	}
	projID := res.Items[0].MountID

	t.Run("namespace mismatch", func(t *testing.T) {
		d := filepath.Join(base, "nsmismatch", "d")
		mkdirs(t, d)
		res := attach(ns+1, d)
		if !strings.Contains(res.Err, "as recorded at start") || res.Items[0].State != StateSkipped {
			t.Errorf("attach %+v", res)
		}
		if out, err := c.sh("test -e " + filepath.Dir(d)); err == nil {
			t.Errorf("parent created after a mismatch: %s", out)
		}
		res = detach(ns+1, Item{Path: proj, MountID: projID})
		if !strings.Contains(res.Err, "as recorded at start") || c.mounts(t, proj) != 1 {
			t.Errorf("detach %+v", res)
		}
	})

	t.Run("attach and detach", func(t *testing.T) {
		d := filepath.Join(base, "new", "d1")
		mkdirs(t, d)
		if err := os.WriteFile(filepath.Join(d, "f"), []byte("from-host"), 0o644); err != nil {
			t.Fatal(err)
		}
		id := mustMount(attach(ns, d))[0]
		if got := c.mustSh(t, "cat "+d+"/f"); got != "from-host" {
			t.Errorf("read %q", got)
		}
		uid := strconv.Itoa(os.Getuid())
		if got := c.mustSh(t, "stat -c '%a %u' "+filepath.Join(base, "new")); got != "755 "+uid {
			t.Errorf("created parent: %q, want 755 %s", got, uid)
		}
		c.mustSh(t, "echo from-ctr >"+d+"/w")
		fi, err := os.Stat(filepath.Join(d, "w"))
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Sys().(*syscall.Stat_t).Uid; int(got) != os.Getuid() {
			t.Errorf("file written in the container has uid %d on the host", got)
		}

		res := detach(ns, Item{Path: d, MountID: id})
		if res.Failed() || res.Items[0].State != StateRemoved {
			t.Fatalf("detach %+v", res)
		}
		if c.mounts(t, d) != 0 {
			t.Error("still mounted after detach")
		}
		if out, err := c.sh("ls -A " + d); err != nil || out != "" {
			t.Errorf("mount point after detach: %q %v", out, err)
		}
		// The kernel no longer knows the id.
		res = detach(ns, Item{Path: d, MountID: id})
		if res.Failed() || res.Items[0].State != StateGone {
			t.Errorf("second detach %+v", res)
		}
	})

	t.Run("symlink on the path", func(t *testing.T) {
		d := filepath.Join(base, "sym", "d2")
		mkdirs(t, d)
		// The base dir in the container is created by podman and owned by
		// root, so the container user cannot write there.
		c.mustShAs(t, "0", "mkdir -p "+base+" && ln -s /tmp "+filepath.Join(base, "sym"))
		res := attach(ns, d)
		if !res.Failed() || res.Items[0].State != StateFailed || !strings.Contains(res.Items[0].Err, "symlink") {
			t.Errorf("attach %+v", res)
		}
		if out, err := c.sh("test -e /tmp/d2"); err == nil {
			t.Errorf("created through the symlink: %s", out)
		}
		// All or nothing: the first dir is mounted, then undone.
		ok := filepath.Join(base, "undo", "d3")
		mkdirs(t, ok)
		res = attach(ns, ok, d)
		if res.Items[0].State != StateUndone || res.Items[0].Err != "" || res.Items[1].State != StateFailed {
			t.Errorf("attach %+v", res)
		}
		if c.mounts(t, ok) != 0 {
			t.Error("undone dir still mounted")
		}
	})

	t.Run("walk not on the mount", func(t *testing.T) {
		outer := filepath.Join(base, "outer")
		inner := filepath.Join(outer, "inner")
		mkdirs(t, inner)
		idI := mustMount(attach(ns, inner))[0]
		idO := mustMount(attach(ns, outer))[0]
		// The walk to inner ends on a plain dir in the outer mount.
		res := detach(ns, Item{Path: inner, MountID: idI})
		if res.Items[0].State != StateFailed || !strings.Contains(res.Items[0].Err, "not the root of mount") {
			t.Errorf("detach covered %+v", res)
		}
		if c.mounts(t, inner) != 1 || c.mounts(t, outer) != 1 {
			t.Error("a refused detach changed the mounts")
		}
		// The same path twice: the walk ends on the root of the newer
		// mount, which has another id.
		idO2 := mustMount(attach(ns, outer))[0]
		res = detach(ns, Item{Path: outer, MountID: idO})
		if res.Items[0].State != StateFailed || c.mounts(t, outer) != 2 {
			t.Errorf("detach hidden %+v", res)
		}
		res = detach(ns, Item{Path: outer, MountID: idO2}, Item{Path: outer, MountID: idO}, Item{Path: inner, MountID: idI})
		for _, it := range res.Items {
			if it.State != StateRemoved {
				t.Errorf("detach %+v", it)
			}
		}
		if c.mounts(t, outer) != 0 || c.mounts(t, inner) != 0 {
			t.Error("still mounted")
		}
	})

	t.Run("renamed parent", func(t *testing.T) {
		m := filepath.Join(base, "ren", "a", "m")
		mkdirs(t, m)
		id := mustMount(attach(ns, m))[0]
		c.mustSh(t, "mv "+filepath.Join(base, "ren", "a")+" "+filepath.Join(base, "ren", "b"))
		moved := filepath.Join(base, "ren", "b", "m")
		if c.mounts(t, moved) != 1 {
			t.Fatal("mount did not move with its parent")
		}
		res := detach(ns, Item{Path: m, MountID: id})
		if res.Failed() || res.Items[0].State != StateRemoved || c.mounts(t, moved) != 0 {
			t.Errorf("detach %+v", res)
		}
	})

	// writable reports whether the container user can create a file in
	// dir. A failure must be a read-only file system.
	writable := func(t *testing.T, dir string) bool {
		t.Helper()
		out, err := c.sh("touch " + dir + "/w && rm " + dir + "/w")
		if err != nil && !strings.Contains(out, "Read-only file system") {
			t.Fatalf("write in %s: %v\n%s", dir, err, out)
		}
		return err == nil
	}
	// mountIDAt reads the mount id at path, as the start record does.
	mountIDAt := func(t *testing.T, path string) uint64 {
		t.Helper()
		res, err := run.Run(ctx, Request{Op: OpRecord, Pid: c.pid, Items: []Item{{Path: path}}})
		if err != nil || res.Failed() {
			t.Fatalf("record %s: %+v %v", path, res, err)
		}
		return res.Items[0].MountID
	}

	t.Run("read-only", func(t *testing.T) {
		ro := filepath.Join(base, "ro", "d")
		sub := filepath.Join(ro, "sub")
		inner := filepath.Join(ro, "inner")
		mkdirs(t, sub, inner)
		if err := os.WriteFile(filepath.Join(ro, "f"), []byte("from-host"), 0o644); err != nil {
			t.Fatal(err)
		}
		// A mount below the dir in podman's namespace, where the helper
		// clones. The clone must make it read-only too.
		if out, err := exec.Command("podman", "unshare", "mount", "-t", "tmpfs", "tmpfs", sub).CombinedOutput(); err != nil {
			t.Fatalf("mount below: %v\n%s", err, out)
		}
		t.Cleanup(func() { exec.Command("podman", "unshare", "umount", "-l", sub).Run() })

		res := attachItems(ns, Item{Path: ro, ReadOnly: true})
		id := mustMount(res)[0]
		if res.Items[0].ProjectMountID != 0 {
			t.Errorf("project id without project %+v", res.Items[0])
		}
		if got := c.mustSh(t, "cat "+ro+"/f"); got != "from-host" {
			t.Errorf("read %q", got)
		}
		if writable(t, ro) {
			t.Error("ro dir is writable")
		}
		if c.mounts(t, sub) != 1 {
			t.Fatal("mount below not in the clone")
		}
		if writable(t, sub) {
			t.Error("mount below the ro dir is writable")
		}
		// The host side stays writable.
		if err := os.WriteFile(filepath.Join(ro, "h"), nil, 0o644); err != nil {
			t.Errorf("host write: %v", err)
		}

		// A rw dir on top of the ro dir is writable.
		idI := mustMount(attachItems(ns, Item{Path: inner}))[0]
		if !writable(t, inner) {
			t.Error("rw dir on top of the ro dir is not writable")
		}
		if writable(t, ro) {
			t.Error("ro dir writable after the rw attach")
		}
		res = detach(ns, Item{Path: inner, MountID: idI}, Item{Path: ro, MountID: id})
		if res.Failed() || c.mounts(t, ro) != 0 || c.mounts(t, inner) != 0 {
			t.Errorf("detach %+v", res)
		}
	})

	t.Run("read-only over the project dir", func(t *testing.T) {
		// A ro mount inside the project dir. The clone keeps it and its
		// mode.
		in := filepath.Join(proj, "in")
		mkdirs(t, in)
		idIn := mustMount(attachItems(ns, Item{Path: in, ReadOnly: true}))[0]
		if err := os.WriteFile(filepath.Join(top, "f"), []byte("top"), 0o644); err != nil {
			t.Fatal(err)
		}

		// A project mount id the kernel does not know: nothing attached.
		res := attachItems(ns, Item{Path: top, ReadOnly: true, Project: &Project{Path: proj, MountID: idIn + 1000}})
		if res.Items[0].State != StateFailed || c.mounts(t, top) != 0 {
			t.Errorf("attach with unknown project id %+v", res)
		}
		// A project path that is not in the ro dir: the walk cannot
		// create it, and the ro dir is detached again.
		res = attachItems(ns, Item{Path: top, ReadOnly: true, Project: &Project{Path: filepath.Join(top, "nope"), MountID: projID}})
		if res.Items[0].State != StateFailed || res.Items[0].Err == "" || c.mounts(t, top) != 0 {
			t.Errorf("attach with a missing project path %+v", res)
		}
		// A failed second dir undoes the ro dir and the project clone
		// with it.
		sym := filepath.Join(base, "projsym")
		mkdirs(t, filepath.Join(sym, "d"))
		c.mustShAs(t, "0", "mkdir -p "+base+" && ln -s /tmp "+sym)
		res = attachItems(ns,
			Item{Path: top, ReadOnly: true, Project: &Project{Path: proj, MountID: projID}},
			Item{Path: filepath.Join(sym, "d")})
		if it := res.Items[0]; it.State != StateUndone || it.Err != "" || it.ProjectMountID != 0 || res.Items[1].State != StateFailed || !strings.Contains(res.Items[1].Err, "symlink") {
			t.Errorf("attach with a failing second dir %+v", res)
		}
		if c.mounts(t, top) != 0 || c.mounts(t, proj) != 1 || c.mounts(t, in) != 1 {
			t.Error("mounts after the undo")
		}
		if got := mountIDAt(t, proj); got != projID {
			t.Errorf("project mount id %d after the undo, want the original %d", got, projID)
		}

		res = attachItems(ns, Item{Path: top, ReadOnly: true, Project: &Project{Path: proj, MountID: projID}})
		id := mustMount(res)[0]
		cloneID := res.Items[0].ProjectMountID
		if cloneID == 0 || cloneID == projID {
			t.Fatalf("project clone id %+v", res.Items[0])
		}
		if got := c.mustSh(t, "cat "+top+"/f"); got != "top" {
			t.Errorf("read %q", got)
		}
		if writable(t, top) {
			t.Error("outer ro dir is writable")
		}
		if !writable(t, proj) {
			t.Error("project dir is not writable under the ro dir")
		}
		if writable(t, in) {
			t.Error("ro mount inside the project clone is writable")
		}
		if c.mounts(t, proj) != 2 || c.mounts(t, in) != 2 {
			t.Error("project clone or the mount inside it missing")
		}
		if got := mountIDAt(t, proj); got != cloneID {
			t.Errorf("project mount id %d, want the clone %d", got, cloneID)
		}

		// The detach of the outer dir takes the clone along.
		res = detach(ns, Item{Path: top, MountID: id})
		if res.Failed() || res.Items[0].State != StateRemoved {
			t.Fatalf("detach %+v", res)
		}
		if c.mounts(t, top) != 0 || c.mounts(t, proj) != 1 || c.mounts(t, in) != 1 {
			t.Error("mounts after the detach")
		}
		if got := mountIDAt(t, proj); got != projID {
			t.Errorf("project mount id %d, want the original %d", got, projID)
		}
		if res := detach(ns, Item{Path: proj, MountID: cloneID}); res.Items[0].State != StateGone {
			t.Errorf("clone after the detach %+v", res)
		}
		if !writable(t, proj) {
			t.Error("project dir not writable after the detach")
		}
		if writable(t, in) {
			t.Error("ro mount inside the project dir writable after the detach")
		}
		if res := detach(ns, Item{Path: in, MountID: idIn}); res.Failed() {
			t.Errorf("detach inner %+v", res)
		}
	})

	t.Run("STILLSUIT_DIR_HELPER switch", func(t *testing.T) {
		bin := filepath.Join(t.TempDir(), "stillsuit")
		if out, err := exec.Command("go", "build", "-o", bin, "stillsuit/cmd/stillsuit").CombinedOutput(); err != nil {
			t.Fatalf("go build: %v\n%s", err, out)
		}
		res, err := Unshare{Exe: bin}.Run(ctx, Request{Op: OpRecord, Pid: c.pid, Items: []Item{{Path: proj}}})
		if err != nil {
			t.Fatal(err)
		}
		if res.Failed() || res.MntNS != ns || res.Items[0].MountID != projID {
			t.Errorf("record %+v", res)
		}
	})
}
