// Package container runs the container with podman.
package container

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"stillsuit/internal/session"
)

// Spec describes one container run.
type Spec struct {
	// Image is the full image ID from image.EnsureImage, not the tag. The
	// mise install step runs the same ID, see InstallSpec.
	Image string
	// Workdir is the working dir inside the container. It is the resolved
	// project path. It is mounted read-write at the same path, unless an
	// added dir contains it.
	Workdir string
	// AddDirs are more host dirs, mounted read-write at the same path. Each
	// must be absolute with symlinks resolved. They are mounted after
	// Workdir in the given order. A dir that contains Workdir replaces the
	// mount of Workdir. internal/app leaves out dirs that are visible
	// through another mount.
	AddDirs []string
	// HomeDir is the host home path. It becomes HOME in the container.
	HomeDir string
	// UID and GID run the container process. Run fills them from the host
	// user if both are 0. Without them the image default user (root) wins
	// over --userns=keep-id.
	UID, GID int
	// Platform sets the Linux specific args. Run fills it from the host if
	// it is the zero value.
	Platform Platform
	// Name is the container name. If empty, Run picks one with NewName.
	// internal/app sets it to make sure the container is gone after the session.
	Name string
	// ClaudeArgs are passed to claude unchanged, after
	// Contribution.ClaudeArgs.
	ClaudeArgs []string
	// Command replaces "claude" as the program to run. ClaudeArgs follow it.
	// Contribution.ClaudeArgs are left out.
	// It is for tests. Leave it empty in normal use.
	Command []string
	// SSH runs the command through SSHStartScript with SSH as its first
	// argument and sets SSH_AUTH_SOCK to SSHAuthSock. internal/app sets it
	// in every session: SSHRequired with SSH hosts at start, SSHOptional
	// without. The contribution must then carry the env of the SSH agent
	// filter. The zero value runs no relay.
	SSH SSHMode
	// MiseVolume is the mise volume of the project dir. It is mounted at
	// MiseDir with the overlay option :O, so writes go to a layer that ends
	// with the container. Empty mounts nothing there.
	MiseVolume string
	// MiseGlobalDir is the host dir with the generated global mise config,
	// session mise/. It is mounted read-only at MiseConfigDir, and
	// MISE_CONFIG_DIR points to it. Empty without global tools, then
	// neither is set.
	MiseGlobalDir string
	// SessionID goes into the LabelSession label. The orphan sweep uses it
	// to find containers left behind by a dead session. Empty means no label.
	SessionID string
	// GitName and GitEmail become the git author and committer identity.
	// Run fills both from the host git config if both are empty.
	GitName, GitEmail string
	// Contribution is the merged result of all packages. It must not set
	// the vars that BuildArgs owns: HOME, SSH_AUTH_SOCK,
	// MISE_TRUSTED_CONFIG_PATHS, the proxy vars and the git identity vars.
	Contribution session.Contribution
	Stdin        io.Reader
	Stdout       io.Writer
	Stderr       io.Writer
}

// NewName returns a random container name.
func NewName() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "stillsuit-" + hex.EncodeToString(b)
}

// Run starts the container, waits for it to exit, removes it and returns
// the exit code of claude. If podman itself fails (exit 125, 126 or 127)
// the error is set and the code is returned too.
func Run(ctx context.Context, spec Spec) (int, error) {
	if spec.Name == "" {
		spec.Name = NewName()
	}
	if spec.UID == 0 && spec.GID == 0 {
		spec.UID, spec.GID = os.Getuid(), os.Getgid()
	}
	if spec.Platform == (Platform{}) {
		spec.Platform = HostPlatform(ctx)
	}
	if spec.GitName == "" && spec.GitEmail == "" {
		spec.GitName, spec.GitEmail = hostGitIdentity(spec.Workdir)
	}
	// -t only if both ends are terminals. With a piped stdout the output
	// would get CRLF and terminal escapes.
	in, _ := spec.Stdin.(*os.File)
	out, _ := spec.Stdout.(*os.File)
	built, err := BuildArgs(spec, os.Environ(), isTerminal(in) && isTerminal(out))
	if err != nil {
		return 0, err
	}
	cmd := exec.Command("podman", built.Args...)
	// The values reach podman through its environment, so they do not
	// show in the process list.
	cmd.Env = os.Environ()
	for k, v := range built.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = spec.Stdin, spec.Stdout, spec.Stderr
	return runPodman(ctx, cmd, spec.Name)
}

// runPodman starts cmd, waits for it to exit and returns the exit code as
// exitCode does. name is the container name for the error messages.
func runPodman(ctx context.Context, cmd *exec.Cmd, name string) (int, error) {
	// Ignore SIGINT in stillsuit. With a TTY, podman puts the terminal in
	// raw mode and Ctrl-C reaches claude as a byte. Without a TTY, podman
	// gets the SIGINT from the terminal itself and forwards it.
	// SIGHUP is passed on to podman, which forwards it. SIGTERM is not
	// handled here. The caller turns it into a cancel of ctx, so there is
	// one path: ctx cancel sends SIGTERM to podman, and after killGrace
	// podman is killed.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sigs)

	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("container: start podman: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	ctxDone := ctx.Done()
	var killTimer <-chan time.Time
	for {
		select {
		case sig := <-sigs:
			if sig != syscall.SIGINT {
				cmd.Process.Signal(sig)
			}
		case <-ctxDone:
			ctxDone = nil
			cmd.Process.Signal(syscall.SIGTERM)
			killTimer = time.After(killGrace)
		case <-killTimer:
			killTimer = nil
			cmd.Process.Kill()
		case err := <-done:
			return exitCode(err, name)
		}
	}
}

// killGrace is how long podman gets to stop after ctx is cancelled.
var killGrace = 10 * time.Second

// hostGitIdentity returns user.name and user.email from the host git
// config, as seen from dir. A value that is not set is empty.
func hostGitIdentity(dir string) (name, email string) {
	get := func(key string) string {
		out, err := exec.Command("git", "-C", dir, "config", "--get", key).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	return get("user.name"), get("user.email")
}

func exitCode(err error, name string) (int, error) {
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return 0, fmt.Errorf("container: wait for podman: %w", err)
	}
	code := ee.ExitCode()
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		code = 128 + int(ws.Signal())
	}
	switch code {
	case 125:
		return code, fmt.Errorf("container: podman failed to run the container %s (exit 125), see its output above", name)
	case 126:
		return code, fmt.Errorf("container: podman could not execute the command in %s (exit 126)", name)
	case 127:
		return code, fmt.Errorf("container: command not found in %s (exit 127)", name)
	}
	return code, nil
}

// isTerminal reports whether f is a terminal. It uses the character device
// bit and excludes /dev/null, which is a character device too.
func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	st, err := f.Stat()
	if err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(st, null)
}
