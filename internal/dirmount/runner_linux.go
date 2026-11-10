package dirmount

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// Unshare runs the helper on Linux: the executable of the session under
// `podman unshare`, in podman's rootless user and mount namespace.
type Unshare struct {
	// Podman is the podman command. Empty means "podman" from PATH.
	Podman string
	// Exe is the helper binary. Empty means the executable of this
	// process: the runner opens /proc/self/exe, passes it as fd 3 and
	// runs /proc/self/fd/3, so the helper is always the binary the session
	// was started from, also after the file was renamed or deleted.
	Exe string
	// Env is the env of podman and the helper, without EnvHelper. Nil
	// means the env of this process.
	Env []string
	// Timeout of one run. Zero means DefaultTimeout.
	Timeout time.Duration
}

// Run implements Runner.
func (u Unshare) Run(ctx context.Context, req Request) (Result, error) {
	podman := u.Podman
	if podman == "" {
		podman = "podman"
	}
	exe := u.Exe
	var extra []*os.File
	if exe == "" {
		// podman unshare runs the helper in a child user namespace. There
		// the kernel refuses to follow /proc/<pid>/exe of the session,
		// which lives in the parent namespace. An inherited fd works.
		f, err := os.Open("/proc/self/exe")
		if err != nil {
			return Result{}, fmt.Errorf("open the stillsuit executable: %w", err)
		}
		defer f.Close()
		extra = []*os.File{f}
		exe = "/proc/self/fd/3"
	}
	env := u.Env
	if env == nil {
		env = os.Environ()
	}
	cmd := exec.Command(podman, "unshare", exe)
	cmd.Env = append(env[:len(env):len(env)], EnvHelper+"=1")
	cmd.ExtraFiles = extra
	return runHelper(ctx, cmd, req, u.Timeout)
}
