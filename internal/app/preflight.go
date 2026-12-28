package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/config"
	"stillsuit/internal/container"
	"stillsuit/internal/egress"
	"stillsuit/internal/gitlab"
	"stillsuit/internal/session"
	"stillsuit/internal/sshagent"
)

// claudeTokenFile is the token file name inside the config dir, see
// claudetoken.
const claudeTokenFile = "claude-token"

// env is what preflight and the container sweep need from the host.
type env struct {
	lookPath func(name string) (string, error)
	// run runs a command with a timeout and returns its stdout. On failure
	// stderr follows.
	run  func(ctx context.Context, name string, args ...string) (string, error)
	stat func(path string) (os.FileInfo, error)
	// getenv reads a host env var.
	getenv func(key string) string
	// checkAgent asks the host agent for its keys, see
	// sshagent.CheckHostAgent.
	checkAgent func(socket string) (int, error)
	// sshG runs ssh -G to find the known_hosts files, see
	// resolveKnownHostsFiles.
	sshG sshGFunc
	// loadHostKeys looks up the SSH hosts in their known_hosts files, see
	// sshagent.LoadKnownHosts.
	loadHostKeys func(entries []sshagent.HostFiles, known []ssh.PublicKey) ([]sshagent.HostKeys, []ssh.PublicKey, []error)
	// glabToken reads the GitLab host token from glab, see
	// gitlab.HostToken.
	glabToken func(ctx context.Context, g config.GitLab, home string) (string, error)
	// storageDirs returns the podman storage dirs, see storageDirsOn. Its
	// podman call is also the check that podman is usable. Nil skips the
	// storage dir check, for tests that do not need it.
	storageDirs func(ctx context.Context) ([]string, error)
	// mounts returns the host mount points, on Linux. machineMounts
	// returns the mount points of all mounts in the podman machine, on
	// macOS. Only one is set. See checkROSubmounts.
	mounts        func() ([]string, error)
	machineMounts func(ctx context.Context) ([]string, error)
}

func hostEnv() env {
	e := env{
		lookPath: exec.LookPath,
		run: func(ctx context.Context, name string, args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			// Only stdout is the result, so a warning on stderr of a
			// command that succeeds does not break the parsing. The
			// stderr of a failed command goes with the error.
			out, err := exec.CommandContext(ctx, name, args...).Output()
			if ee, ok := err.(*exec.ExitError); ok {
				return string(out) + string(ee.Stderr), err
			}
			return string(out), err
		},
		stat:         os.Stat,
		getenv:       os.Getenv,
		checkAgent:   sshagent.CheckHostAgent,
		sshG:         runSSHG,
		loadHostKeys: sshagent.LoadKnownHosts,
		glabToken:    gitlab.HostToken,
		storageDirs: storageDirsOn(runtime.GOOS, func(ctx context.Context) ([]string, error) {
			// The read is also the podman usable check, which has 15s.
			return podmanStorageDirsWithin(ctx, 15*time.Second)
		}),
	}
	switch runtime.GOOS {
	case "linux":
		e.mounts = func() ([]string, error) { return readMountinfo(mountinfoFile) }
	case "darwin":
		// The same read as the record step of add dir. Every machine
		// mount counts, also one whose source differs from its target.
		e.machineMounts = func(ctx context.Context) ([]string, error) {
			m, err := activeMachine(ctx)
			return m.targets, err
		}
	}
	return e
}

// sshSetup is what the preflight found for the SSH steps. Without SSH
// hosts it holds only the agent socket.
type sshSetup struct {
	// agentSocket is SSH_AUTH_SOCK on the host, read once, also without
	// SSH hosts. It can be empty without SSH hosts.
	agentSocket string
	// hostKeys are the allowed hosts with their keys, in config order.
	hostKeys []sshagent.HostKeys
	// revoked are the keys of the @revoked lines in known_hosts.
	revoked []ssh.PublicKey
	// warnings do not stop the start. Run prints them.
	warnings []string
}

func realPreflight(ctx context.Context, o Options, added []AddedDir, writable []string) (sshSetup, string, error) {
	return preflight(ctx, hostEnv(), o, added, writable)
}

// preflight checks the host before any side effect or slow step. It
// returns one line per problem. It returns the host agent socket, read
// once. With SSH hosts it checks the agent and returns the host keys
// for the SSH steps. With a gitlab section it also returns the GitLab
// host token, read from glab. This is the only glab call at start.
// added are the added dirs after the overlap planner. A ro dir with a
// mount below it is a problem. writable are the dirs the container can
// write, resolved. No known_hosts file may lie inside them.
func preflight(ctx context.Context, e env, o Options, added []AddedDir, writable []string) (sshSetup, string, error) {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if o.ProxyCAFile != "" {
		if _, err := e.stat(o.ProxyCAFile); err != nil {
			add("proxy_ca_file %s: %v", o.ProxyCAFile, err)
		}
	}
	if _, err := e.lookPath("podman"); err != nil {
		add("podman not found in PATH, install podman")
	} else {
		// The storage dir read asks podman, so it also checks that podman
		// is usable. Without dirs, as on macOS, checkPodman asks first.
		var storage []string
		var err error
		if e.storageDirs != nil {
			storage, err = e.storageDirs(ctx)
		}
		if err != nil {
			add("podman is not usable, is the podman machine or service running? %s", oneLine(err.Error()))
		} else if err := checkStorageDir(o.ProjectDir, o.AddDirs, o.Home, storage); err != nil {
			// A refused dir is a bad argument, as before the preflight. It
			// ends the start alone, with exit code 2.
			return sshSetup{}, "", err
		} else {
			errs = append(errs, checkPodman(ctx, e))
		}
	}
	if !o.EgressOpen && len(o.Egress) == 0 {
		// A missing --config file fails at load, so this is the default one.
		if _, err := e.stat(o.ConfigFile); errors.Is(err, fs.ErrNotExist) {
			add("there is no config file %s, run stillsuit init", o.ConfigFile)
		} else {
			add("the egress list is missing or empty, so Claude could not reach its API. Add \"egress\": [\"api.anthropic.com:443\"] to %s. With an upstream proxy, add its HOST:PORT instead", o.ConfigFile)
		}
	}
	errs = append(errs, checkROSubmounts(ctx, e, added)...)
	if _, err := e.lookPath("gh"); err != nil {
		add("gh not found in PATH, install the GitHub CLI")
	} else if out, err := e.run(ctx, "gh", "auth", "status", "--hostname", "github.com"); err != nil {
		add("gh is not logged in to github.com, run gh auth login: %s", lastLine(out, err))
	}
	if len(o.AWSProfiles) > 0 {
		if _, err := e.lookPath("aws"); err != nil {
			add("aws not found in PATH but AWS profiles are set, install the AWS CLI")
		}
	}
	if _, err := e.stat(filepath.Join(o.ConfigDir, claudeTokenFile)); err != nil {
		if _, err := e.lookPath("claude"); err != nil {
			add("claude not found in PATH, it is needed once to create the token")
		}
	}
	var gitlabToken string
	if o.GitLab != nil {
		tok, err := e.glabToken(ctx, *o.GitLab, o.Home)
		if err != nil {
			errs = append(errs, err)
		}
		gitlabToken = tok
	}
	ssh := sshSetup{agentSocket: e.getenv("SSH_AUTH_SOCK")}
	if len(o.SSHHosts) > 0 {
		if ssh.agentSocket == "" {
			add("SSH hosts are set but SSH_AUTH_SOCK is unset or empty, start an ssh-agent on the host")
		}
		c := sshChecks(ctx, e, o.Home, writable, ssh.agentSocket, o.SSHHosts, nil)
		errs = append(errs, c.errs...)
		ssh.hostKeys, ssh.revoked, ssh.warnings = c.hostKeys, c.revoked, c.warnings
	}
	if err := errors.Join(errs...); err != nil {
		return sshSetup{}, "", err
	}
	return ssh, gitlabToken, nil
}

// checkPodman checks that podman is usable, rootless and at least 4.9.
func checkPodman(ctx context.Context, e env) error {
	out, err := e.run(ctx, "podman", "info", "--format", "{{.Host.Security.Rootless}} {{.Version.Version}}")
	if err != nil {
		return fmt.Errorf("podman is not usable, is the podman machine or service running? %s", lastLine(out, err))
	}
	f := append(strings.Fields(out), "", "")
	var major, minor int
	fmt.Sscanf(f[1], "%d.%d", &major, &minor)
	if f[0] != "true" {
		return errors.New("stillsuit needs rootless podman, and podman runs rootful. Switch to rootless podman")
	}
	if major < 4 || major == 4 && minor < 9 {
		return fmt.Errorf("stillsuit needs podman 4.9 or later, found version %q. Upgrade podman", f[1])
	}
	return nil
}

// sshResult is what sshChecks found. reason names the first group of
// checks that failed, for the fail line of add ssh.
type sshResult struct {
	hostKeys []sshagent.HostKeys
	revoked  []ssh.PublicKey
	warnings []string
	errs     []error
	reason   string
}

// sshChecks runs the checks for SSH entries, at start and at add ssh: the
// host agent at socket when it is set, ssh -G, the known_hosts paths and
// files, and a usable key for each entry. An empty socket is left to the
// caller. known are revoked keys the session already has. Each problem
// gets its own error.
func sshChecks(ctx context.Context, e env, home string, writable []string, socket string, hosts []config.SSHHost, known []ssh.PublicKey) sshResult {
	var r sshResult
	fail := func(reason string, errs ...error) {
		r.errs = append(r.errs, errs...)
		if r.reason == "" && len(errs) > 0 {
			r.reason = reason
		}
	}
	if socket != "" {
		if n, err := e.checkAgent(socket); err != nil {
			fail("agent", err)
		} else if n == 0 {
			r.warnings = append(r.warnings, fmt.Sprintf("the ssh-agent at %s holds no keys, add one with ssh-add on the host", socket))
		}
	}
	paths, fileErrs := resolveKnownHostsFiles(ctx, e.sshG, e.lookPath, home, writable, hosts)
	fail("known-hosts", fileErrs...)
	// An entry whose files could not be found already has its error.
	var entries []sshagent.HostFiles
	for i, h := range hosts {
		if paths[i] != nil {
			entries = append(entries, sshagent.HostFiles{Host: h, Paths: paths[i]})
		}
	}
	if len(entries) > 0 {
		var keyErrs []error
		r.hostKeys, r.revoked, keyErrs = e.loadHostKeys(entries, known)
		var noKey *sshagent.NoUsableKeyError
		for _, err := range keyErrs {
			if errors.As(err, &noKey) {
				fail("no-usable-key", err)
			} else {
				fail("known-hosts", err)
			}
		}
	}
	return r
}

// sshAddCheck returns the checks of add ssh: the same as at start, with
// the agent socket of the start. An agent socket that was unset at start
// fails every add.
func sshAddCheck(e env, home, socket string, writable []string) sshagent.Checker {
	return func(ctx context.Context, hosts []config.SSHHost, known []ssh.PublicKey) (sshagent.Checked, error) {
		if socket == "" {
			return sshagent.Checked{}, &sshagent.CheckError{
				Reason: "no-agent",
				Err:    errors.New("SSH_AUTH_SOCK was unset or empty when the session started, start a new session with an ssh-agent on the host"),
			}
		}
		r := sshChecks(ctx, e, home, writable, socket, hosts, known)
		if ctx.Err() != nil {
			return sshagent.Checked{}, ctx.Err()
		}
		if len(r.errs) > 0 {
			return sshagent.Checked{}, &sshagent.CheckError{Reason: r.reason, Err: errors.Join(r.errs...)}
		}
		return sshagent.Checked{Hosts: r.hostKeys, Revoked: r.revoked, Warnings: r.warnings}, nil
	}
}

// lastLine returns the last non-empty line of out, or err if there is none.
func lastLine(out string, err error) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if l := strings.TrimSpace(lines[len(lines)-1]); l != "" {
		return l
	}
	return err.Error()
}

// sweepContainers removes containers left by crashed runs and returns their
// names. A container is a leftover if the session dir named by its label
// has no live lock.
func sweepContainers(home string) ([]string, error) {
	e := hostEnv()
	ctx := context.Background()
	out, err := e.run(ctx, "podman", "ps", "-a", "--filter", "label="+container.LabelSession,
		"--format", "json")
	if err != nil {
		return nil, fmt.Errorf("podman ps: %v: %s", err, strings.TrimSpace(out))
	}
	cs, err := parsePs(out)
	if err != nil {
		return nil, err
	}
	return removeOrphans(home, cs, removeContainer)
}

// labelled is a container with a session label.
type labelled struct{ name, session string }

// parsePs reads the JSON output of podman ps. Names is a list and Labels is
// a map or null. It skips containers without a name or a session label.
// Egress filter holders come last, podman refuses to remove one while a
// container joins it.
func parsePs(out string) ([]labelled, error) {
	var ps []struct {
		Names  []string
		Labels map[string]string
	}
	if err := json.Unmarshal([]byte(out), &ps); err != nil {
		return nil, fmt.Errorf("podman ps: %w", err)
	}
	var l, holders []labelled
	role, value, _ := strings.Cut(egress.RoleLabel, "=")
	for _, p := range ps {
		if s := p.Labels[container.LabelSession]; s != "" && len(p.Names) > 0 {
			if p.Labels[role] == value {
				holders = append(holders, labelled{p.Names[0], s})
			} else {
				l = append(l, labelled{p.Names[0], s})
			}
		}
	}
	return append(l, holders...), nil
}

// removeOrphans removes the containers whose session is dead. It continues
// after an error and returns the errors joined.
func removeOrphans(home string, cs []labelled, remove func(name string) error) ([]string, error) {
	var removed []string
	var errs []error
	for _, c := range cs {
		if !session.Orphaned(home, c.session) {
			continue
		}
		if err := remove(c.name); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, c.name)
	}
	return removed, errors.Join(errs...)
}
