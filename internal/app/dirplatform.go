package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"stillsuit/internal/dirmount"
)

// dirPlatform is the platform side of the dir kind: podman, the dir mount
// helper and the machine shares. Tests replace it.
type dirPlatform struct {
	// rootless asks podman whether it runs rootless.
	rootless func(ctx context.Context) (bool, error)
	// pid returns the pid of the container init. It is 0 while the
	// container does not run.
	pid func(ctx context.Context, name string) (int, error)
	// runner runs the dir mount helper. It is nil where no helper is built
	// in. Then add dir and remove dir fail, and the start record does not
	// run.
	runner dirmount.Runner
	// shares returns the dirs the podman machine shares at the same path.
	// It is nil where there is no podman machine, on Linux. The record
	// step calls it once per session.
	shares func(ctx context.Context) ([]string, error)
	// poll is the wait between two looks at the container in the record
	// step.
	poll time.Duration
}

// realDirPlatform returns the dir platform of this host. On macOS the
// runner is still missing, see newDirRunner.
func realDirPlatform() dirPlatform {
	p := dirPlatform{
		rootless: podmanRootless,
		pid:      containerPid,
		runner:   newDirRunner(),
		poll:     200 * time.Millisecond,
	}
	if runtime.GOOS == "darwin" {
		p.shares = machineShares
	}
	return p
}

// podmanTimeout is the time of one podman call of the dir kind.
const podmanTimeout = 10 * time.Second

// podmanOutput runs podman and returns its stdout. stderr goes into the
// error.
func podmanOutput(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, podmanTimeout)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "podman", args...)
	cmd.Stderr = &stderr
	// A child that keeps the pipes open does not hold up the kill.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("podman %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// podmanRootless asks `podman info` for the rootless mode.
func podmanRootless(ctx context.Context) (bool, error) {
	out, err := podmanOutput(ctx, "info", "--format", "{{.Host.Security.Rootless}}")
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(out) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("podman info: unexpected rootless value %q", strings.TrimSpace(out))
}

// containerPid asks podman for the pid of the container init. A container
// that does not exist yet or does not run has pid 0.
func containerPid(ctx context.Context, name string) (int, error) {
	out, err := podmanOutput(ctx, "container", "inspect", "--format", "{{.State.Running}} {{.State.Pid}}", name)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such container") {
			return 0, nil
		}
		return 0, err
	}
	f := strings.Fields(out)
	if len(f) != 2 {
		return 0, fmt.Errorf("podman container inspect %s: unexpected output %q", name, strings.TrimSpace(out))
	}
	if f[0] != "true" {
		return 0, nil
	}
	pid, err := strconv.Atoi(f[1])
	if err != nil || pid < 0 {
		return 0, fmt.Errorf("podman container inspect %s: bad pid %q", name, f[1])
	}
	return pid, nil
}

// machineShares reads the shares of the podman machine of the active
// connection from its config file. podman machine inspect does not show
// them. The machine has the name of the connection. CONTAINER_CONNECTION
// picks the connection as it does for podman.
func machineShares(ctx context.Context) ([]string, error) {
	name := os.Getenv("CONTAINER_CONNECTION")
	if name == "" {
		out, err := podmanOutput(ctx, "system", "connection", "list", "--format", "{{.Name}} {{.Default}}")
		if err != nil {
			return nil, fmt.Errorf("stillsuit cannot find the active podman connection: %w", err)
		}
		name = defaultConnection(out)
		if name == "" {
			return nil, fmt.Errorf("stillsuit cannot find the active podman connection, podman lists no default")
		}
	}
	out, err := podmanOutput(ctx, "machine", "inspect", "--format", "{{.ConfigDir.Path}}", name)
	if err != nil {
		return nil, fmt.Errorf("stillsuit cannot find the podman machine of the connection %s: %w", name, err)
	}
	dir := strings.TrimSpace(out)
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("stillsuit cannot find the podman machine of the connection %s: config dir %q", name, dir)
	}
	return readShares(filepath.Join(dir, name+".json"))
}

// defaultConnection returns the name of the default connection from the
// connection list format above.
func defaultConnection(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "true" {
			return f[0]
		}
	}
	return ""
}

// machineConfig is the part of the podman machine config file that
// stillsuit reads. The file is internal to podman, so every field is
// checked.
type machineConfig struct {
	Mounts *[]struct {
		Source *string
		Target *string
	}
}

// readShares returns the sources of the mounts whose source equals their
// target. It fails closed on anything it does not expect, and names the
// file.
func readShares(file string) ([]string, error) {
	fail := func(why string) error {
		return fmt.Errorf("stillsuit cannot read the shares of the podman machine from %s: %s", file, why)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fail(err.Error())
	}
	var c machineConfig
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fail("not valid JSON")
	}
	if c.Mounts == nil {
		return nil, fail("no Mounts list")
	}
	var out []string
	for i, m := range *c.Mounts {
		if m.Source == nil || m.Target == nil || *m.Source == "" || *m.Target == "" {
			return nil, fail(fmt.Sprintf("mount %d has no Source or Target", i+1))
		}
		if *m.Source == *m.Target && filepath.IsAbs(*m.Source) {
			out = append(out, filepath.Clean(*m.Source))
		}
	}
	return out, nil
}

// shared reports whether dir is a share or inside one, compared as
// strings. dir is resolved, as the share must be at the same path.
func shared(dir string, shares []string) bool {
	for _, s := range shares {
		if dir == s || isInside(dir, s) {
			return true
		}
	}
	return false
}
