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
	proj := filepath.Join(base, "proj")
	mkdirs(t, proj)
	c := startHelperContainer(t, proj)
	ctx := t.Context()
	// The default runner starts the test binary, passed as fd 3, and
	// TestMain switches it into helper mode.
	var run Unshare

	attach := func(ns uint64, paths ...string) Result {
		t.Helper()
		req := Request{Op: OpAttach, Pid: c.pid, MntNS: ns}
		for _, p := range paths {
			req.Items = append(req.Items, Item{Path: p})
		}
		res, err := run.Run(ctx, req)
		if err != nil {
			t.Fatalf("attach %v: %v", paths, err)
		}
		return res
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
