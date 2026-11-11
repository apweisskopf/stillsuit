// Package session holds the types shared by all packages. It imports no
// other stillsuit package, so every package can import it without cycles.
//
// The start and stop order lives in internal/app, a package that imports all the
// others (internal/app). It is not in this package.
package session

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Env var names that form a contract between packages.
const (
	// EnvGitHubProxy holds the GitHub proxy URL, including the session
	// password. Set by ghproxy, read by the gh wrapper and git config in
	// the image.
	EnvGitHubProxy = "STILLSUIT_GITHUB_PROXY"
	// EnvSSHAgent holds the address of the SSH agent filter as the
	// container sees it, host:port. Set by sshagent, read by the SSH relay
	// in the image.
	EnvSSHAgent = "STILLSUIT_SSH_AGENT"
	// EnvSSHAgentPassword holds the filter password. The relay sends it
	// first on each connection.
	EnvSSHAgentPassword = "STILLSUIT_SSH_AGENT_PASSWORD"
	// EnvGitLabHost holds the configured GitLab host name in lowercase,
	// without scheme, port or context root. Set by gitlab for every
	// session with a gitlab section, also when nothing was minted. Read by
	// the glab wrapper in the image.
	EnvGitLabHost = "STILLSUIT_GITLAB_HOST"
	// EnvGitLabRoot holds the GitLab context root without leading or
	// trailing "/", case kept. Set together with EnvGitLabHost,
	// only when the host has a root.
	EnvGitLabRoot = "STILLSUIT_GITLAB_ROOT"
)

// Session is the state of one container run.
type Session struct {
	// Dir is the session directory on the host. Deleted by Close.
	Dir string
	// ProjectPath is the project dir with symlinks resolved.
	ProjectPath string
	// HomeDir is the host home path. The container uses the same path.
	HomeDir string
	// Log is the session log. One line per event, never secrets.
	Log io.Writer

	// lock is held for the whole session, see lockDir.
	lock *os.File
}

// SessionsDir returns the base dir for session dirs, under the home dir.
// It is not the system temp dir, because podman machine on macOS does not
// share that with its VM. internal/app uses it to remove dirs left by crashed runs.
func SessionsDir(homeDir string) string {
	return filepath.Join(StateDir(homeDir), "sessions")
}

// StateDir returns the stillsuit state dir under the home dir. It holds the
// sessions and the logs.
func StateDir(homeDir string) string {
	return filepath.Join(homeDir, ".local", "state", "stillsuit")
}

// New creates the session directory SessionsDir(homeDir)/<random>, mode 0700.
// projectDir is resolved to an absolute path without symlinks.
func New(projectDir, homeDir string, log io.Writer) (*Session, error) {
	abs, err := filepath.Abs(projectDir)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve project path: %w", err)
	}
	base := SessionsDir(homeDir)
	if err := EnsurePrivateDir(base); err != nil {
		return nil, err
	}
	if err := os.Chmod(StateDir(homeDir), 0o700); err != nil {
		return nil, err
	}
	if log == nil {
		log = io.Discard
	}
	// A concurrent sweep may remove the new dir before we lock it. Then
	// we try again with a new dir. lockDir also fails if the sweep
	// deleted .lock between our open and our lock.
	for range 5 {
		dir, err := os.MkdirTemp(base, "")
		if err != nil {
			return nil, err
		}
		lock, err := lockSessionDir(dir)
		if err != nil {
			removeDir(dir, nil)
			continue
		}
		return &Session{Dir: dir, ProjectPath: resolved, HomeDir: homeDir, Log: log, lock: lock}, nil
	}
	return nil, fmt.Errorf("lock session dir in %s: gave up after 5 tries", base)
}

// lockSessionDir is lockDir. Tests replace it.
var lockSessionDir = lockDir

// EnsurePrivateDir creates dir and its parents, then sets the mode of dir
// to 0700. MkdirAll alone keeps the mode of a dir that already exists.
func EnsurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// ClaudeSubdir is the subdir that becomes ~/.claude in the container. It is
// mode 0711, because the container runtime creates mount targets inside it
// as a subuid. On NFS the server checks go+x on it for that subuid.
const ClaudeSubdir = "claude"

// Subdir creates and returns a directory inside the session dir, mode 0700.
// ClaudeSubdir gets mode 0711. name must be one clean path element.
func (s *Session) Subdir(name string) (string, error) {
	if name == "" || name == "." || name == ".." || name != filepath.Base(name) || name != filepath.Clean(name) {
		return "", fmt.Errorf("session: bad subdir name %q", name)
	}
	p := filepath.Join(s.Dir, name)
	if err := os.MkdirAll(p, 0o700); err != nil {
		return "", err
	}
	if name == ClaudeSubdir {
		// Chmod, so the umask and an existing dir do not matter.
		if err := os.Chmod(p, 0o711); err != nil {
			return "", err
		}
	}
	return p, nil
}

// Logf writes one line to the session log.
func (s *Session) Logf(format string, args ...any) {
	fmt.Fprintf(s.Log, format+"\n", args...)
}

// Close deletes the session directory and releases its lock, see removeDir.
func (s *Session) Close() error {
	err := removeDir(s.Dir, s.lock)
	s.lock = nil
	return err
}

// removeDir deletes a session dir in this order:
//
//  1. everything except the lock file and the stopping file, while the
//     lock is held
//  2. the stopping file
//  3. release the lock by closing lock, which may be nil
//  4. the lock file and the dir
//
// On NFS, deleting a file that is still open leaves a hidden .nfs file,
// and then the dir cannot be removed. A file or dir that is already gone
// counts as deleted. It returns the first error. Step 4 runs even after
// an error, so a dir that stays behind has no lock file and a later sweep
// removes it.
// beforeUnlock runs in removeDir after the content is deleted and before
// the lock is released. Tests replace it to check the order.
var beforeUnlock = func(dir string) {}

// removeEntry deletes one entry of the dir in removeDir. Tests replace it
// to check the order.
var removeEntry = os.RemoveAll

func removeDir(dir string, lock *os.File) error {
	var firstErr error
	keep := func(err error) {
		if err != nil && !errors.Is(err, fs.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	entries, err := os.ReadDir(dir)
	keep(err)
	for _, e := range entries {
		if e.Name() == lockName || e.Name() == StoppingName {
			continue
		}
		keep(removeEntry(filepath.Join(dir, e.Name())))
	}
	keep(removeEntry(filepath.Join(dir, StoppingName)))
	beforeUnlock(dir)
	if lock != nil {
		lock.Close()
	}
	keep(os.Remove(filepath.Join(dir, lockName)))
	keep(os.Remove(dir))
	return firstErr
}
