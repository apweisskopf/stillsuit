// Package session holds the types shared by all packages. It imports no
// other stillsuit package, so every package can import it without cycles.
//
// The start and stop order lives in internal/app, a package that imports all the
// others (internal/app). It is not in this package.
package session

import (
	"fmt"
	"io"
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
	// we try again with a new dir.
	for range 5 {
		dir, err := os.MkdirTemp(base, "")
		if err != nil {
			return nil, err
		}
		lock, err := lockSessionDir(dir)
		if err != nil {
			os.RemoveAll(dir)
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

// Subdir creates and returns a directory inside the session dir, mode 0700.
// name must be one clean path element.
func (s *Session) Subdir(name string) (string, error) {
	if name == "" || name == "." || name == ".." || name != filepath.Base(name) || name != filepath.Clean(name) {
		return "", fmt.Errorf("session: bad subdir name %q", name)
	}
	p := filepath.Join(s.Dir, name)
	if err := os.MkdirAll(p, 0o700); err != nil {
		return "", err
	}
	return p, nil
}

// Logf writes one line to the session log.
func (s *Session) Logf(format string, args ...any) {
	fmt.Fprintf(s.Log, format+"\n", args...)
}

// Close deletes the session directory and releases its lock.
func (s *Session) Close() error {
	err := os.RemoveAll(s.Dir)
	if s.lock != nil {
		s.lock.Close()
		s.lock = nil
	}
	return err
}
