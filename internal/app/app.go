// Package app wires the packages into one session. It owns the start
// and stop order.
//
// Start: project dir and added dir guard, log, pin check of the current
// repo, preflight with the GitLab host token, pin write and start lines
// with the placeholder sets, container sweep, dir sweep, session and
// session record, GitHub token, GitLab setup, cleanup, mint and token
// file, TFC mint, Claude token, CA, image, service listeners and egress
// filter, mise volume and install step, AWS credentials, Claude dir,
// GitHub proxy, SSH dir and SSH agent filter, control channel, NFS
// check, container, dir record and mise volume lock release. The cheap
// checks come first, so a missing login fails before the slow image
// build. Stop, also after a failed start: first mark the session as
// ending and close the control channel, then in reverse: container, SSH
// agent filter, proxy, then the mise install container, the mise volume
// lock and the egress filter, then GitLab revoke, TFC delete, session
// dir, log file.
package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/awscreds"
	"stillsuit/internal/ca"
	"stillsuit/internal/claudedir"
	"stillsuit/internal/claudetoken"
	"stillsuit/internal/config"
	"stillsuit/internal/container"
	"stillsuit/internal/control"
	"stillsuit/internal/currentrepo"
	"stillsuit/internal/egress"
	"stillsuit/internal/ghproxy"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/gitlab"
	"stillsuit/internal/image"
	"stillsuit/internal/logscrub"
	"stillsuit/internal/mcpproxy"
	"stillsuit/internal/mcptoken"
	"stillsuit/internal/miseglobal"
	"stillsuit/internal/misevol"
	"stillsuit/internal/nfs"
	"stillsuit/internal/session"
	"stillsuit/internal/sshagent"
	"stillsuit/internal/tfc"
)

// Options is the input to Run.
type Options struct {
	// ConfigDir holds the CA, the Claude token and the config file.
	ConfigDir string
	// Home is the host home path. Empty means os.UserHomeDir.
	Home string
	// ProjectDir is mounted read-write. Symlinks are resolved.
	ProjectDir string
	// AddDirs are the --add-dir values as given, with the mode suffix. Run
	// splits them once with ParseDirMode and resolves them, see
	// resolveAddDirs.
	AddDirs []string
	// AWSProfiles get credentials in the session.
	AWSProfiles []string
	// TFCTeams get a team token in the session. Parsed by the name rule.
	TFCTeams []config.TFCTeam
	// SSHHosts are the allowed SSH logins, without duplicates. Without
	// them the SSH dir, the agent filter and the relay still start, with
	// an empty allowlist, and a relay failure is not fatal.
	SSHHosts []config.SSHHost
	// ProxyCAFile is passed to the GitHub proxy as ExtraCAFile and to the
	// image build.
	ProxyCAFile string
	// GitHubRules are the access rules for the GitHub proxy, from
	// ghproxy.RulesFromConfig. The zero value denies all GitHub access
	// but clone and fetch of public repos.
	GitHubRules rules.Config
	// GitLab is the gitlab section of the config. Nil turns GitLab
	// support off: no glab call, no GitLab step, no mount.
	GitLab *config.GitLab
	// MCPServers are the remote MCP servers of the config. Each one with a
	// valid login is offered to the session.
	MCPServers []config.MCPServer
	// Egress is the egress list of the config. The preflight refuses an
	// empty list only without AutoEgress and EgressOpen.
	Egress []config.EgressEntry
	// EgressOpen runs no egress filter, so all network access is open.
	EgressOpen bool
	// AutoEgress opens the hosts of the configured services, see
	// autoEgress.
	AutoEgress bool
	// ConfigFile is the path of the config file, for messages.
	ConfigFile string
	// RebuildImage forces an image rebuild that keeps the layer cache.
	RebuildImage bool
	// RebuildAll forces an image rebuild of every layer.
	RebuildAll bool
	// RebuildMise wipes and refills the mise volume of the project dir.
	RebuildMise bool
	// ClaudeArgs go to claude unchanged.
	ClaudeArgs []string
	// Version is the stillsuit version. It goes into the session record
	// and the control channel.
	Version string
	// FormatList returns the text of stillsuit list. The session writes it
	// to the grants mirror. Required.
	FormatList func([]control.KindList) (string, error)
	// Release is called when the container has exited. The caller uses it
	// to stop its signal handling, so a second signal ends the process
	// while the cleanup runs.
	Release func()

	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	// command replaces claude, for tests.
	command []string
}

// proxy is the part of ghproxy.Proxy that app uses.
type proxy interface {
	Contribution() session.Contribution
	// Kind is the github kind of the control channel.
	Kind() control.Kind
	Close() error
}

// sshFilter is the part of sshagent.Filter that app uses.
type sshFilter interface {
	Contribution() session.Contribution
	Update(hosts []sshagent.HostKeys, revoked []ssh.PublicKey) error
	Close() error
}

// controlServer is the part of control.Server that app uses.
type controlServer interface {
	Close() error
}

// gitlabToken is the part of gitlab.Live that app uses. A gitlabToken
// that is also a control.Kind is the gitlab kind of the session.
type gitlabToken interface {
	// Value is the token of the start, empty when nothing was minted.
	Value() string
	// Close revokes every token of the session that has a record. It
	// returns one line per failure.
	Close(ctx context.Context) error
}

// tfcSession is the part of tfc.Session that app uses.
type tfcSession interface {
	Add(ctx context.Context, t tfc.Team) (time.Time, error)
	DeleteAll(ctx context.Context, stderr io.Writer)
	Kind() control.Kind
}

// steps are the actions of a session. Tests replace them.
type steps struct {
	geteuid func() int
	// getenv reads the host env. Nil counts as an empty env.
	getenv  func(string) string
	openLog func(home string) (io.WriteCloser, string, error)
	// repoCheck reads the remotes of the current dir and compares them with
	// the pins file. An error ends the start.
	repoCheck func(ctx context.Context, o Options) (repoResult, error)
	// preflight returns the SSH setup and the GitLab host token.
	preflight       func(ctx context.Context, o Options, added []AddedDir, writable []string) (sshSetup, string, error)
	sweepContainers func(home string) ([]string, error)
	sweep           func(home string) ([]string, error)
	newSession      func(project, home string, log io.Writer) (*session.Session, error)
	writeRecord     func(dir string, r control.Record) error
	claudeToken     func(ctx context.Context, configDir string) (session.Contribution, error)
	claudePlan      func(ctx context.Context, home string) (string, error)
	awsCreds        func(ctx context.Context, s *session.Session, profiles []string) (session.Contribution, *awscreds.Live, error)
	claudeDir       func(ctx context.Context, s *session.Session, claudeArgs []string, mcp claudedir.MCP) (session.Contribution, error)
	// startMCPProxy starts the MCP proxy for the offered servers.
	startMCPProxy func(c mcpproxy.Config) (mcpProxy, error)
	loadCA        func(dir string) (*ca.CA, error)
	ensureImage   func(ctx context.Context, o image.Options) (image.Result, error)
	// cleanImages removes the old images after a build, see image.Cleanup.
	// Integration tests turn it off.
	cleanImages func(ctx context.Context, o image.CleanupOptions)
	// miseStore returns the store of the mise volumes. Tests use
	// misevol.TestConfig.
	miseStore func(home string) *misevol.Store
	// pruneMise removes the mise volumes with a stale stamp after a
	// build, see misevol.Store.Prune. Tests turn it off.
	pruneMise func(ctx context.Context, s *misevol.Store, o misevol.PruneOptions) error
	// runInstall runs the mise install step, see container.RunInstall.
	runInstall func(ctx context.Context, spec container.InstallSpec) (int, error)
	// ghToken returns the GitHub token and how to read it again, see
	// ghproxy.TokenFromGH.
	ghToken func(ctx context.Context) (string, ghproxy.ReadToken, error)
	// gitlabStart returns the GitLab state of the session, see gitlab.Open.
	// A nil token comes with an error only.
	gitlabStart func(ctx context.Context, c gitlab.Config) (gitlabToken, error)
	// setupGitLab makes the gitlab/ dir and returns the mount, env and git
	// config, see gitlab.Setup.
	setupGitLab      func(s *session.Session, g config.GitLab) (session.Contribution, error)
	writeGitLabToken func(s *session.Session, token string) error
	// newTFC creates the tfc dir, see tfc.New.
	newTFC func(c tfc.Config) (tfcSession, error)
	// revokeContext is the context of the GitLab revoke and the TFC delete
	// at exit.
	revokeContext  func() (context.Context, context.CancelFunc)
	startProxy     func(ctx context.Context, c ghproxy.Config) (proxy, error)
	sshDir         func(s *session.Session, hosts []sshagent.HostKeys, revoked []ssh.PublicKey) (session.Contribution, error)
	startSSHFilter func(ctx context.Context, c sshagent.Config) (sshFilter, error)
	// sshCheck returns the checks of add ssh, see sshAddCheck.
	sshCheck func(home, socket string, writable []string) sshagent.Checker
	// startControl returns an error that wraps control.ErrPathTooLong
	// when the session dir is too deep for a unix socket.
	startControl func(c control.Config) (controlServer, error)
	// formatList is Options.FormatList. Tests set a stub.
	formatList   func([]control.KindList) (string, error)
	markStopping func(dir string) error
	// isNFS is nil where the NFS check does not apply, see checkNFS.
	isNFS           func(path string) (bool, error)
	newName         func() string
	runContainer    func(ctx context.Context, spec container.Spec) (int, error)
	removeContainer func(name string) error
	// containerRunning reports whether the container runs. A container
	// that does not exist does not run.
	containerRunning func(ctx context.Context, name string) (bool, error)
	// dirs is the platform side of the dir kind.
	dirs dirPlatform
	// egressNet returns the host address, the resolver and the network
	// args of the holder. startHolder starts it and waits until it is
	// ready. Both run unless egress is open.
	egressNet   func(ctx context.Context, imageID string) (egressNet, error)
	startHolder func(ctx context.Context, h egress.Holder, entries []egress.Entry) error
}

func realSteps() steps {
	return steps{
		geteuid:         os.Geteuid,
		getenv:          os.Getenv,
		openLog:         openLog,
		repoCheck:       realRepoCheck,
		preflight:       realPreflight,
		sweepContainers: sweepContainers,
		sweep:           session.Sweep,
		newSession:      session.New,
		writeRecord:     control.WriteRecord,
		claudeToken:     claudetoken.Get,
		claudePlan:      claudetoken.Plan,
		awsCreds:        awscreds.Write,
		claudeDir:       claudedir.Prepare,
		startMCPProxy: func(c mcpproxy.Config) (mcpProxy, error) {
			return mcpproxy.Start(c)
		},
		loadCA:      ca.LoadOrCreate,
		ensureImage: image.EnsureImage,
		cleanImages: image.Cleanup,
		miseStore: func(home string) *misevol.Store {
			return misevol.New(misevol.DefaultConfig(home), nil)
		},
		pruneMise: func(ctx context.Context, s *misevol.Store, o misevol.PruneOptions) error {
			return s.Prune(ctx, o)
		},
		runInstall: container.RunInstall,
		ghToken:    ghproxy.TokenFromGH,
		gitlabStart: func(ctx context.Context, c gitlab.Config) (gitlabToken, error) {
			t, err := gitlab.Open(ctx, c)
			// A nil *gitlab.Live must stay a nil interface.
			if t == nil {
				return nil, err
			}
			return t, err
		},
		setupGitLab:      gitlab.Setup,
		writeGitLabToken: gitlab.WriteToken,
		newTFC: func(c tfc.Config) (tfcSession, error) {
			// A nil *tfc.Session must stay a nil interface.
			t, err := tfc.New(c)
			if t == nil {
				return nil, err
			}
			return t, err
		},
		revokeContext: revokeContext,
		startProxy: func(ctx context.Context, c ghproxy.Config) (proxy, error) {
			return ghproxy.Start(ctx, c)
		},
		sshDir: sshagent.WriteDir,
		startSSHFilter: func(ctx context.Context, c sshagent.Config) (sshFilter, error) {
			return sshagent.Start(ctx, c)
		},
		sshCheck: func(home, socket string, writable []string) sshagent.Checker {
			return sshAddCheck(hostEnv(), home, socket, writable)
		},
		startControl: func(c control.Config) (controlServer, error) {
			s, err := control.Start(c)
			// A nil *control.Server must stay a nil interface.
			if s == nil {
				return nil, err
			}
			return s, err
		},
		markStopping:     control.MarkStopping,
		isNFS:            linuxOnly(nfs.Is),
		newName:          container.NewName,
		runContainer:     container.Run,
		removeContainer:  removeContainer,
		containerRunning: containerRunning,
		dirs:             realDirPlatform(),
		egressNet:        realEgressNet,
		startHolder:      startHolder,
	}
}

// linuxOnly returns f on Linux and nil elsewhere. On macOS podman machine
// reaches the home dir through the VM share, not as a subuid, so the NFS
// check does not apply.
func linuxOnly(f func(string) (bool, error)) func(string) (bool, error) {
	if runtime.GOOS != "linux" {
		return nil
	}
	return f
}

// Run runs one session and returns the exit code of claude. The returned
// error is set when the session could not run. Everything is cleaned up
// when Run returns, so the caller can call os.Exit.
//
// ctx should be cancelled by SIGTERM and SIGHUP, with NotifyContext so the
// exit code can follow the signal. Run handles SIGINT itself: before the
// container starts it aborts the start. After that, container.Run ignores it
// so Ctrl-C reaches claude.
func Run(ctx context.Context, o Options) (int, error) {
	startCtx, stop := NotifyContext(ctx, os.Interrupt)
	defer stop()
	release := o.Release
	o.Release = func() {
		stop()
		if release != nil {
			release()
		}
	}
	st := realSteps()
	st.formatList = o.FormatList
	return run(ctx, startCtx, st, o)
}

// SignalError is the cause of a context that NotifyContext cancelled.
type SignalError struct {
	Signal syscall.Signal
}

func (e *SignalError) Error() string { return "interrupted by signal " + e.Signal.String() }

// ExitCode is 128 plus the signal number, as shells do.
func (e *SignalError) ExitCode() int { return 128 + int(e.Signal) }

// NotifyContext is like signal.NotifyContext, but the cause of the
// cancellation is a *SignalError. The returned stop function restores the
// default signal behaviour.
func NotifyContext(parent context.Context, sigs ...os.Signal) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, sigs...)
	go func() {
		select {
		case sig := <-ch:
			if n, ok := sig.(syscall.Signal); ok {
				cancel(&SignalError{n})
			} else {
				cancel(context.Canceled)
			}
		case <-ctx.Done():
		}
	}()
	return ctx, func() {
		signal.Stop(ch)
		cancel(context.Canceled)
	}
}

// revokeContext returns the context of the GitLab revoke at exit. It runs
// after the signal handling of the session has stopped, so it catches the
// signals again. A signal aborts the revoke, and the token record stays
// for the next start.
func revokeContext() (context.Context, context.CancelFunc) {
	return NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
}

// errInterrupted is returned when a signal ends the start.
var errInterrupted = errors.New("interrupted")

// interrupted returns the exit code and error for a start that a signal
// ended. A signal gives 128 plus its number, anything else 130.
func interrupted(ctx context.Context) (int, error) {
	var se *SignalError
	if errors.As(context.Cause(ctx), &se) {
		return se.ExitCode(), errInterrupted
	}
	return 130, errInterrupted
}

// run is Run with replaceable steps. startCtx is used for every step before
// the container. ctx is used for the container.
func run(ctx, startCtx context.Context, st steps, o Options) (code int, err error) {
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	// Release runs once, on every return. After the container it runs
	// early, so a second signal ends the process while the cleanup runs.
	var releaseOnce sync.Once
	release := func() {
		if o.Release != nil {
			releaseOnce.Do(o.Release)
		}
	}
	var cl cleanup
	logPath := ""
	defer func() {
		release()
		if cerr := cl.run(); cerr != nil {
			fmt.Fprintf(o.Stderr, "stillsuit: cleanup: %v\n", cerr)
		}
		if err != nil && logPath != "" {
			fmt.Fprintf(o.Stderr, "stillsuit: log: %s\n", logPath)
		}
	}()
	fail := func(err error) (int, error) {
		if startCtx.Err() != nil {
			return interrupted(startCtx)
		}
		// A refused dir that only the preflight finds is a bad argument.
		var rd *refusedDirError
		if errors.As(err, &rd) {
			return rd.ExitCode(), err
		}
		return 1, err
	}

	home := o.Home
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return 1, err
		}
		home = h
	}
	o.Home = home

	// The container runs as the host user. For uid 0 that is the image
	// default (root), which the user mapping is built to avoid. This comes
	// before openLog, so a root run creates nothing.
	if st.geteuid() == 0 {
		return 1, errors.New("stillsuit must not run as root")
	}

	// Before any side effect.
	// The mode suffixes are parsed once, here. The guard and the preflight
	// get plain paths.
	parsedDirs, err := parseAddDirs(o.AddDirs)
	if err != nil {
		return 2, err
	}
	o.AddDirs = addDirPaths(parsedDirs)
	// The session, the workdir, the mounts and claude get the project path
	// in one spelling, the one on disk.
	project, err := resolveProject(o.ProjectDir)
	if err != nil {
		return 2, err
	}
	o.ProjectDir = project
	// The host mise dir and the symlink targets of the global files are
	// refused dirs. A symlink loop ends the start.
	miseFiles, err := miseglobal.Find(st.getenv, home)
	if err != nil {
		return 1, err
	}
	if err := checkProjectDir(o.ProjectDir, home, o.ConfigDir, miseFiles.Refused()); err != nil {
		return 2, err
	}
	added, err := resolveAddDirs(parsedDirs, o.ProjectDir, home, o.ConfigDir, miseFiles.Refused())
	if err != nil {
		return 2, err
	}
	for _, d := range added {
		if !d.ClaudeArg {
			fmt.Fprintf(o.Stderr, "stillsuit: %s is the project dir, always read-write\n", currentrepo.Tilde(d.Path, home))
		}
	}

	logFile, path, err := st.openLog(home)
	if err != nil {
		return 1, fmt.Errorf("open log: %w", err)
	}
	logPath = path
	// Every line of the session goes through log, which scrubs the
	// tokens it knows. It holds a partial line until Flush.
	log := logscrub.NewWriter(logFile)
	cl.add("close log", func() error { return errors.Join(log.Flush(), logFile.Close()) })

	// The container can write the project dir, the added dirs and the
	// Claude project dir. The known_hosts files must lie outside them.
	writable := []string{o.ProjectDir}
	for _, d := range added {
		writable = append(writable, d.Path)
	}
	writable = append(writable, claudedir.ProjectDir(home, o.ProjectDir))
	// The remotes of the current dir are read once, here. The start lines
	// and the placeholder sets come from this read. The check has no side
	// effect apart from a mode fix, so a changed remote ends the start
	// before any other step.
	repo, err := st.repoCheck(startCtx, o)
	if err != nil {
		return fail(err)
	}
	ssh, gitlabHostToken, err := st.preflight(startCtx, o, added, writable)
	if err != nil {
		return fail(err)
	}
	log.Add(gitlabHostToken)
	for _, w := range ssh.warnings {
		fmt.Fprintf(o.Stderr, "stillsuit: warning: %s\n", w)
		fmt.Fprintf(log, "warning: %s\n", w)
	}
	var proxyCA []byte
	if o.ProxyCAFile != "" {
		if proxyCA, err = image.LoadProxyCA(o.ProxyCAFile); err != nil {
			return fail(err)
		}
	}

	// The first start in the dir writes its pin. The second of two first
	// starts compares here and can fail.
	info := buildRepoInfo(repo.remotes, repo.sshCheckErr, o)
	if repo.gitErr != nil {
		w := fmt.Sprintf("current repo: %v, @origin and @remotes match no repo", repo.gitErr)
		fmt.Fprintf(o.Stderr, "stillsuit: warning: %s\n", w)
		fmt.Fprintf(log, "warning: %s\n", w)
	}
	if repo.write != nil {
		lines, err := repo.write()
		if err != nil {
			return fail(err)
		}
		for _, l := range lines {
			fmt.Fprintln(o.Stderr, l)
			fmt.Fprintln(log, strings.TrimPrefix(l, "stillsuit: "))
		}
	}
	for _, l := range info.ignored {
		fmt.Fprintln(log, l)
	}
	for _, l := range info.setLines {
		fmt.Fprintln(log, l)
	}
	for _, l := range info.lines {
		fmt.Fprintf(o.Stderr, "stillsuit: %s\n", l)
		fmt.Fprintln(log, l)
	}
	for _, w := range info.warnings {
		fmt.Fprintf(o.Stderr, "stillsuit: warning: %s\n", w)
		fmt.Fprintf(log, "warning: %s\n", w)
	}

	// Containers first, while the lock of the session dir is still there as
	// proof that the session is dead.
	if removed, err := st.sweepContainers(home); err != nil {
		fmt.Fprintf(log, "container sweep: %v\n", err)
	} else if len(removed) > 0 {
		fmt.Fprintf(log, "container sweep: removed %d leftover containers\n", len(removed))
	}
	if removed, err := st.sweep(home); err != nil {
		fmt.Fprintf(log, "sweep: %v\n", err)
	} else if len(removed) > 0 {
		fmt.Fprintf(log, "sweep: removed %d leftover session dirs\n", len(removed))
	}

	s, err := st.newSession(o.ProjectDir, home, log)
	if err != nil {
		return fail(fmt.Errorf("create session: %w", err))
	}
	cl.add("remove session dir", s.Close)
	// Stop step 1 runs before every other undo step, also after a failed
	// start: mark the session as ending, then close the control channel.
	// A change that still runs is finished or undone first.
	var ctl controlServer
	cl.addFirst("stop control channel", func() error {
		err := st.markStopping(s.Dir)
		if ctl != nil {
			err = errors.Join(err, ctl.Close())
		}
		return err
	})
	s.Logf("session start dir=%s project=%s", s.Dir, s.ProjectPath)
	paths := []string{s.ProjectPath, home}
	addedPaths := []string{}
	for _, d := range added {
		s.Logf("added dir %s mode=%s mount=%t claude=%t", d.Path, d.Mode, d.Mount, d.ClaudeArg)
		paths = append(paths, d.Path)
		addedPaths = append(addedPaths, d.Path)
	}
	if err := st.writeRecord(s.Dir, control.Record{
		ID:        filepath.Base(s.Dir),
		Project:   s.ProjectPath,
		AddedDirs: addedPaths,
		Started:   time.Now(),
		Version:   o.Version,
	}); err != nil {
		return fail(fmt.Errorf("session record: %w", err))
	}
	for _, p := range paths {
		if err := container.CheckPath(p); err != nil {
			return fail(err)
		}
	}

	ghTok, readGHTok, err := st.ghToken(startCtx)
	if err != nil {
		return fail(fmt.Errorf("github token: %w", err))
	}
	log.Add(ghTok)
	// Nothing GitLab-related without a gitlab section. With one, the
	// mount, env and git config are always set, also when no project
	// matched, because the env of a running container cannot change.
	var gitlabC session.Contribution
	var gitlabTok gitlabToken
	if o.GitLab != nil {
		if gitlabC, err = st.setupGitLab(s, *o.GitLab); err != nil {
			return fail(fmt.Errorf("gitlab setup: %w", err))
		}
		tok, err := st.gitlabStart(startCtx, gitlab.Config{
			GitLab:      o.GitLab,
			Sets:        info.sets[currentrepo.GitLab],
			Repos:       info.gitlab,
			HostToken:   gitlabHostToken,
			SessionID:   filepath.Base(s.Dir),
			Home:        home,
			ExtraCAFile: o.ProxyCAFile,
			Log:         log,
			Stderr:      o.Stderr,
			TokenFile:   gitlab.TokenFile(s.Dir),
		})
		gitlabTok = tok
		// Registered after the session dir, so the revoke runs before the
		// dir is deleted. A token that comes with an error has a pending
		// record, which the revoke handles too. Changes during the session
		// can add records, so the revoke is registered also when the start
		// minted nothing.
		if tok != nil {
			cl.add("revoke gitlab token", func() error {
				ctx, cancel := st.revokeContext()
				defer cancel()
				if err := tok.Close(ctx); err != nil {
					for _, line := range strings.Split(err.Error(), "\n") {
						fmt.Fprintf(o.Stderr, "stillsuit: warning: %s\n", line)
					}
				}
				return nil
			})
		}
		if err != nil {
			return fail(err)
		}
		if tok != nil && tok.Value() != "" {
			if err = st.writeGitLabToken(s, tok.Value()); err != nil {
				return fail(fmt.Errorf("gitlab token file: %w", err))
			}
		}
	}
	// Every session gets the tfc dir and its mount, also with no team, so a
	// later add tfc reaches the container. The delete is registered before
	// the mints, so a failed mint still deletes the tokens minted before.
	tfcS, err := st.newTFC(tfc.Config{
		Home:        home,
		Dir:         filepath.Join(s.Dir, "tfc"),
		SessionID:   filepath.Base(s.Dir),
		ExtraCAFile: o.ProxyCAFile,
		Log:         log,
		OnSecret:    log.Add,
		ParseTeam: func(v string) (tfc.Team, error) {
			t, err := config.ParseTFCTeam(v)
			if err != nil {
				return tfc.Team{}, fmt.Errorf("tfc team %q: %w", v, err)
			}
			return tfc.Team(t), nil
		},
	})
	if err != nil {
		return fail(err)
	}
	cl.add("delete tfc tokens", func() error {
		ctx, cancel := st.revokeContext()
		defer cancel()
		tfcS.DeleteAll(ctx, o.Stderr)
		return nil
	})
	tfcC := session.Contribution{Mounts: []session.Mount{{Host: filepath.Join(s.Dir, "tfc"), Container: tfc.ContainerDir, ReadOnly: true}}}
	for _, t := range o.TFCTeams {
		exp, err := tfcS.Add(startCtx, tfc.Team(t))
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(o.Stderr, "stillsuit: tfc team %s valid until %s\n", t, tfc.Clock(exp))
	}
	tokenC, err := st.claudeToken(startCtx, o.ConfigDir)
	if err != nil {
		return fail(fmt.Errorf("claude token: %w", err))
	}
	// The token does not tell Claude Code the plan, and the plan picks the
	// Default model.
	if plan, err := st.claudePlan(startCtx, home); err != nil {
		if startCtx.Err() != nil {
			return fail(err)
		}
		fmt.Fprintln(o.Stderr, "stillsuit: warning: could not read your Claude plan, Claude Code uses its default model for a token")
		s.Logf("claude plan: %v", err)
	} else {
		tokenC.Env["CLAUDE_CODE_SUBSCRIPTION_TYPE"] = plan
	}
	// The MCP logins are read at the end of this step. A server without a
	// valid login is skipped, it never ends the start.
	mcpServers, err := offerMCP(startCtx, o, log, log.Add)
	if err != nil {
		return fail(err)
	}

	authority, err := st.loadCA(filepath.Join(o.ConfigDir, "ca"))
	if err != nil {
		return fail(fmt.Errorf("CA: %w", err))
	}
	built, err := st.ensureImage(startCtx, image.Options{
		CACertPEM:  authority.CertPEM(),
		ProxyCAPEM: proxyCA,
		Rebuild:    o.RebuildImage,
		RebuildAll: o.RebuildAll,
		Out:        o.Stderr,
	})
	if err != nil {
		return fail(fmt.Errorf("image: %w", err))
	}
	tag := built.Tag
	miseStore := st.miseStore(home)
	if built.Built {
		st.cleanImages(startCtx, image.CleanupOptions{
			Tag:        tag,
			ReplacedID: built.ReplacedID,
			Stderr:     o.Stderr,
			Logf:       s.Logf,
		})
		// After the old images are gone, so their stamps are stale.
		pruneAfterBuild(startCtx, st, o, s, miseStore)
	}

	// The end of step 9. The listeners open in every session, so the
	// policy holds their ports. The services serve on them from steps 12
	// to 14.
	n := 2
	if len(mcpServers) > 0 {
		n = 3
	}
	lns, err := listen(n, &cl)
	if err != nil {
		return fail(err)
	}
	var network container.Network
	miseHint := ""
	ek := newEgressKind(egressKindConfig{Log: s.Log})
	if o.EgressOpen {
		network = container.OpenNetwork(container.HostPlatform(startCtx))
	} else {
		if network, ek, err = startEgress(startCtx, st, o, s, logPath, built.ID, lns, &cl); err != nil {
			return fail(err)
		}
		miseHint = ". The egress filter can be the cause, see the blocked targets in " + ek.cfg.DenyLog
	}

	mise, code, err := prepareMise(startCtx, st, o, s, miseStore, built.ID, miseFiles, network, &cl)
	if err != nil {
		if startCtx.Err() != nil {
			return interrupted(startCtx)
		}
		if code == container.ExitMise {
			err = fmt.Errorf("%w%s", err, miseHint)
		}
		return code, err
	}

	awsC, awsKind, err := st.awsCreds(startCtx, s, o.AWSProfiles)
	if err != nil {
		return fail(fmt.Errorf("aws credentials: %w", err))
	}
	// The MCP proxy comes first in this step, the Claude dir needs its
	// port and key. It outlives startCtx and stops through Close.
	var mcp claudedir.MCP
	if len(mcpServers) > 0 {
		mp, err := st.startMCPProxy(mcpproxy.Config{
			Servers:  mcpServers,
			HTTP:     mcptoken.HTTPConfig{ProxyCAFile: o.ProxyCAFile},
			Log:      s.Log,
			OnSecret: log.Add,
			Listener: lns[2],
		})
		if err != nil {
			return fail(fmt.Errorf("mcp proxy: %w", err))
		}
		cl.add("stop mcp proxy", mp.Close)
		mcp = claudedir.MCP{Key: mp.Key(), KeyHeader: mcpproxy.KeyHeader}
		for _, m := range mcpServers {
			mcp.Servers = append(mcp.Servers, claudedir.MCPServer{Name: m.Name, URL: mp.URL(m.Name)})
		}
	}
	dirC, err := st.claudeDir(startCtx, s, o.ClaudeArgs, mcp)
	if err != nil {
		return fail(fmt.Errorf("claude dir: %w", err))
	}

	// The proxy outlives startCtx. It stops through Close. The placeholder
	// sets join the rules here, see the live rules of ghproxy.
	proxyRules := o.GitHubRules
	proxyRules.Sets = info.sets[currentrepo.GitHub]
	px, err := st.startProxy(context.Background(), ghproxy.Config{
		CA:          authority,
		Token:       ghTok,
		ReadToken:   readGHTok,
		Log:         s.Log,
		Rules:       proxyRules,
		ExtraCAFile: o.ProxyCAFile,
		Listener:    lns[0],
	})
	if err != nil {
		return fail(fmt.Errorf("github proxy: %w", err))
	}
	cl.add("stop proxy", px.Close)

	// Every session gets the SSH dir, the filter and the relay, also with
	// no SSH host, so the allowlist can change later. An empty allowlist
	// denies every request. The relay is required only with SSH hosts at
	// start.
	sshMode := container.SSHOptional
	if len(o.SSHHosts) > 0 {
		sshMode = container.SSHRequired
	}
	sshDirC, err := st.sshDir(s, ssh.hostKeys, ssh.revoked)
	if err != nil {
		return fail(fmt.Errorf("ssh dir: %w", err))
	}
	// The filter outlives startCtx. It stops through Close.
	f, err := st.startSSHFilter(context.Background(), sshagent.Config{
		Hosts:       ssh.hostKeys,
		Revoked:     ssh.revoked,
		AgentSocket: ssh.agentSocket,
		Log:         s.Log,
		Listener:    lns[1],
	})
	if err != nil {
		return fail(fmt.Errorf("ssh agent filter: %w", err))
	}
	cl.add("stop ssh agent filter", f.Close)
	filterC := f.Contribution()

	// The kinds a command can change. add ssh runs the start checks with
	// the agent socket and the writable dirs of the start.
	var sshKind control.Kind = sshagent.NewKind(sshagent.KindConfig{
		Hosts:      ssh.hostKeys,
		Revoked:    ssh.revoked,
		Update:     f.Update,
		KnownHosts: sshagent.KnownHostsFile(s.Dir),
		Check:      st.sshCheck(home, ssh.agentSocket, writable),
		Log:        s.Log,
	})
	tfcKind := tfcS.Kind()
	if o.AutoEgress && !o.EgressOpen {
		sshKind, tfcKind = ek.follow(o.GitLab, sshKind, tfcKind)
	}
	kinds := control.NewRegistry()
	if awsKind != nil {
		if err := kinds.Register(control.KindAWS, awsKind); err != nil {
			return fail(fmt.Errorf("control channel: %w", err))
		}
	}
	if err := kinds.Register(control.KindTFC, tfcKind); err != nil {
		return fail(fmt.Errorf("control channel: %w", err))
	}
	if err := kinds.Register(control.KindGitHub, px.Kind()); err != nil {
		return fail(fmt.Errorf("control channel: %w", err))
	}
	// The GitLab state of the session is the kind. Without a gitlab
	// section the kind lists only.
	gitlabKind := gitlab.NewKind(o.GitLab, s.Log)
	if k, ok := gitlabTok.(control.Kind); ok {
		gitlabKind = k
	}
	if err := kinds.Register(control.KindGitLab, gitlabKind); err != nil {
		return fail(fmt.Errorf("control channel: %w", err))
	}
	if err := kinds.Register(control.KindSSH, sshKind); err != nil {
		return fail(fmt.Errorf("control channel: %w", err))
	}
	// exec and the dir kind get the container name only while the
	// container runs. podman creates it some time after the run starts, so
	// they ask podman.
	var execName atomic.Pointer[string]
	runningContainer := func(ctx context.Context) (string, error) {
		n := execName.Load()
		if n == nil {
			return "", errors.New("the container does not run")
		}
		running, err := st.containerRunning(ctx, *n)
		if err != nil {
			return "", fmt.Errorf("the container state is unknown: %w", err)
		}
		if !running {
			return "", errors.New("the container does not run")
		}
		return *n, nil
	}
	dirs := newDirKind(dirKindConfig{
		Project:   s.ProjectPath,
		Home:      home,
		ConfigDir: o.ConfigDir,
		Getenv:    st.getenv,
		Added:     added,
		Container: runningContainer,
		Platform:  st.dirs,
		Log:       s.Log,
	})
	if err := kinds.Register(control.KindDir, dirs); err != nil {
		return fail(fmt.Errorf("control channel: %w", err))
	}
	// The egress kind is there in every session. With open egress it only
	// lists and refuses changes.
	if err := kinds.Register(control.KindEgress, ek); err != nil {
		return fail(fmt.Errorf("control channel: %w", err))
	}

	// The grants mirror is written before the control channel, so a change
	// cannot come before it. Later rewrites run in the turn of the request,
	// so they never interleave.
	infoDir := filepath.Join(s.Dir, "info")
	listFile := filepath.Join(infoDir, "list.txt")
	writeList := func() error {
		lists, err := kinds.List()
		if err != nil {
			return err
		}
		text, err := st.formatList(lists)
		if err != nil {
			return err
		}
		return os.WriteFile(listFile, []byte("session "+filepath.Base(s.Dir)+"\n"+text), 0o600)
	}
	if err := os.Mkdir(infoDir, 0o700); err != nil {
		return fail(fmt.Errorf("grants mirror: %w", err))
	}
	if err := writeList(); err != nil {
		return fail(fmt.Errorf("grants mirror %s: %w", listFile, err))
	}
	infoC := session.Contribution{Mounts: []session.Mount{{Host: infoDir, Container: "/etc/stillsuit/info", ReadOnly: true}}}

	// Changes made before the container runs apply to it from the start.
	ctl, err = st.startControl(control.Config{
		Dir:     s.Dir,
		Version: o.Version,
		Kinds:   kinds,
		Exec: func(ctx context.Context, _ string) (string, error) {
			return runningContainer(ctx)
		},
		Log: s.Log,
		AfterChange: func() {
			if err := writeList(); err != nil {
				fmt.Fprintf(s.Log, "control: write list.txt failed: %v\n", err)
			}
		},
	})
	if errors.Is(err, control.ErrPathTooLong) {
		w := fmt.Sprintf("no control channel for this session: %v", err)
		fmt.Fprintf(o.Stderr, "stillsuit: warning: %s\n", w)
		fmt.Fprintf(log, "warning: %s\n", w)
	} else if err != nil {
		return fail(fmt.Errorf("control channel: %w", err))
	}

	merged, err := session.Merge(tokenC, gitlabC, tfcC, infoC, awsC, dirC, px.Contribution(), sshDirC, filterC)
	if err != nil {
		return fail(fmt.Errorf("merge: %w", err))
	}
	// After the --model flag of the claude dir and before the developer's
	// claude args.
	merged.ClaudeArgs = append(merged.ClaudeArgs, addDirClaudeArgs(added)...)

	// All mounts are known only now. The check runs before the container,
	// which would fail with "Permission denied".
	if st.isNFS != nil {
		mounts := container.Mounts(container.Spec{
			Workdir:      s.ProjectPath,
			DirMounts:    dirMounts(s.ProjectPath, added),
			Contribution: merged,
		})
		if err := checkNFS(mounts, st.isNFS); err != nil {
			return fail(err)
		}
	}

	if startCtx.Err() != nil {
		return interrupted(startCtx)
	}
	// The start script runs `mise install` with a mise config in the
	// project dir, or with global tools. Seen from the host at start, by
	// the same file list and the generated global config.
	miseConfig := mise.project || mise.globalDir != ""
	name := st.newName()
	// Registered before the run, so a container that podman left behind
	// after an error is removed too.
	cl.add("remove container", func() error { return st.removeContainer(name) })
	s.Logf("container start name=%s image=%s id=%s", name, tag, built.ID)
	execName.Store(&name)
	// Step 18 runs once the container runs. It ends with the container
	// and never ends the start.
	recordCtx, endRecord := context.WithCancel(ctx)
	defer endRecord()
	go dirs.record(recordCtx, name)
	// The mise volume lock goes once the container runs, or when podman
	// run returns first.
	runDone := make(chan struct{})
	lockDone := make(chan struct{})
	go func() {
		defer close(lockDone)
		if mise.release != nil {
			releaseWhenRunning(ctx, st.containerRunning, name, mise, runDone)
		}
	}()
	code, err = st.runContainer(ctx, container.Spec{
		Image:         built.ID,
		Workdir:       s.ProjectPath,
		DirMounts:     dirMounts(s.ProjectPath, added),
		HomeDir:       home,
		Name:          name,
		SessionID:     filepath.Base(s.Dir),
		ClaudeArgs:    o.ClaudeArgs,
		Command:       o.command,
		SSH:           sshMode,
		MiseVolume:    mise.name,
		MiseGlobalDir: mise.globalDir,
		Network:       network,
		Contribution:  merged,
		Stdin:         o.Stdin,
		Stdout:        o.Stdout,
		Stderr:        o.Stderr,
	})
	close(runDone)
	mise.releaseLock()
	<-lockDone
	execName.Store(nil)
	endRecord()
	<-dirs.recordDone
	release()
	s.Logf("container exit code=%d err=%v", code, err)
	if err != nil && code == 0 {
		code = 1
	}
	// A claude exit with the same code gets the same message. claude is
	// not known to use it. With an optional relay the script never exits
	// with it.
	if err == nil && sshMode == container.SSHRequired && code == container.ExitSSHRelay {
		err = fmt.Errorf("the SSH relay in the container did not start (exit %d), see its output above", code)
	}
	// The same holds for a claude exit with 123. Without a mise config
	// and without global tools the start script never exits with it.
	if err == nil && miseConfig && code == container.ExitMise {
		err = fmt.Errorf("mise install in the container failed (exit %d), see its output above%s", code, miseHint)
	}
	// A signal that ended the run gives its code, not what podman returned.
	var se *SignalError
	if ctx.Err() != nil && errors.As(context.Cause(ctx), &se) {
		code = se.ExitCode()
	}
	return code, err
}

// cleanup is a stack of undo functions, with one optional function that
// runs before all of them.
type cleanup struct {
	names []string
	fns   []func() error
	// firstName and first run before the stack.
	firstName string
	first     func() error
}

// addFirst sets the function that runs before the stack.
func (c *cleanup) addFirst(name string, fn func() error) {
	c.firstName, c.first = name, fn
}

func (c *cleanup) add(name string, fn func() error) {
	c.names = append(c.names, name)
	c.fns = append(c.fns, fn)
}

// run calls the first function, then the stack in reverse order. A
// failing function does not stop the others. It returns the errors joined.
func (c *cleanup) run() error {
	var errs []error
	if c.first != nil {
		if err := c.first(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.firstName, err))
		}
		c.first = nil
	}
	for i := len(c.fns) - 1; i >= 0; i-- {
		if err := c.fns[i](); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.names[i], err))
		}
	}
	c.names, c.fns = nil, nil
	return errors.Join(errs...)
}

// logDir returns the dir for session logs. It is outside the session dir,
// so logs survive the cleanup.
func logDir(home string) string {
	return filepath.Join(session.StateDir(home), "logs")
}

// openLog creates a new session log file, mode 0600, in a dir with mode
// 0700. It returns the file and its path.
func openLog(home string) (io.WriteCloser, string, error) {
	dir := logDir(home)
	if err := session.EnsurePrivateDir(dir); err != nil {
		return nil, "", err
	}
	if err := os.Chmod(session.StateDir(home), 0o700); err != nil {
		return nil, "", err
	}
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return nil, "", err
	}
	name := time.Now().Format("20060102T150405") + "-" + hex.EncodeToString(b) + ".log"
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, "", err
	}
	return f, path, nil
}

// containerRunning asks podman whether the container runs. A cancelled
// ctx ends the check with an error that wraps ctx.Err().
func containerRunning(ctx context.Context, name string) (bool, error) {
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(tctx, "podman", "container", "inspect", "--format", "{{.State.Running}}", name)
	cmd.Stderr = &stderr
	// A child that keeps the pipes open does not hold up the kill.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return false, fmt.Errorf("podman container inspect %s: %w", name, ctx.Err())
		}
		if strings.Contains(strings.ToLower(stderr.String()), "no such container") {
			return false, nil
		}
		return false, fmt.Errorf("podman container inspect %s: %v: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)) == "true", nil
}

// removeContainer runs `podman rm -f -v` and ignores a container that
// does not exist. -v removes the anonymous HOME volume with it.
func removeContainer(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "podman", "rm", "-f", "-v", "--ignore", name).CombinedOutput()
	if err != nil && !strings.Contains(strings.ToLower(string(out)), "no such container") {
		return fmt.Errorf("podman rm -f -v %s: %v: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}
