package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/awscreds"
	"stillsuit/internal/ca"
	"stillsuit/internal/claudedir"
	"stillsuit/internal/config"
	"stillsuit/internal/container"
	"stillsuit/internal/control"
	"stillsuit/internal/dirmount"
	"stillsuit/internal/egress"
	"stillsuit/internal/ghproxy"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/gitlab"
	"stillsuit/internal/image"
	"stillsuit/internal/mcpproxy"
	"stillsuit/internal/misevol"
	"stillsuit/internal/session"
	"stillsuit/internal/sshagent"
	"stillsuit/internal/tfc"
)

type recorder struct {
	events []string
	// failAt is the step name that returns an error.
	failAt string
	// code is returned by runContainer.
	code    int
	runErr  error
	spec    container.Spec
	session *session.Session
	home    string
	// claudeDirArgs are the claude args the claudeDir step got.
	claudeDirArgs []string
	// planErr is returned by the plan step.
	planErr error
	// claudeMCP is the MCP part the claudeDir step got.
	claudeMCP claudedir.MCP
	// mcpConfig is the config the MCP proxy step got.
	mcpConfig mcpproxy.Config
	// proxyConfig is the config the GitHub proxy step got.
	proxyConfig ghproxy.Config
	// repo and repoErr are returned by the repo check.
	repo    repoResult
	repoErr error
	// imageBuilt and replacedID are returned by the image step. cleanups
	// are the calls of the image cleanup step.
	imageBuilt bool
	replacedID string
	cleanups   []image.CleanupOptions
	// ssh is returned by preflight.
	ssh sshSetup
	// writable are the dirs preflight got. preflightDirs are the --add-dir
	// values it got.
	writable      []string
	preflightDirs []string
	// sshDirHosts and filterConfig are what the SSH steps got.
	sshDirHosts   []sshagent.HostKeys
	sshDirRevoked []ssh.PublicKey
	filterConfig  sshagent.Config
	// sshCheckSocket and sshCheckWritable are what the add ssh check got.
	sshCheckSocket   string
	sshCheckWritable []string
	// log is the session log.
	log bytes.Buffer
	// gitlabConfig is what the GitLab start got. gitlabNoMint makes it
	// return no token, as when no project matched.
	gitlabConfig gitlab.Config
	gitlabNoMint bool
	// revokeErr is returned by the revoke. revokeCtxErr and
	// dirAtRevoke are the state when the revoke ran.
	revokeErr    error
	revokeCtxErr error
	dirAtRevoke  bool
	// listNote ends the text of the stub list render, listErr is its
	// error.
	listNote string
	listErr  error
	// record and controlConfig are what the control steps got.
	// controlErr is returned by the control start. stoppingAtClose is
	// whether the stopping file existed when the control channel closed.
	record          control.Record
	controlConfig   control.Config
	controlErr      error
	stoppingAtClose bool
	// containerStopped and containerErr are what the container state
	// check returns.
	containerStopped bool
	containerErr     error
	// dirRecord answers the record, nil records every dir with an id.
	// dirRequests are the helper runs.
	dirRecord   func(dirmount.Request) (dirmount.Result, error)
	dirRequests []dirmount.Request
	// started is closed when the fake container runs.
	started chan struct{}
	// onRun, if set, runs in the fake container run before it returns.
	onRun func()
	// onRunEnter, if set, runs when the fake container run is entered,
	// before started is closed.
	onRunEnter func()
	// runningAfterStart makes the container state check report running
	// only once started is closed.
	runningAfterStart bool
	// names counts the container names handed out.
	names int
	// mise is the mise volume store with the fake podman misePodman.
	// prunes are the calls of the prune after a build, pruneErr is
	// returned by it.
	mise       *misevol.Store
	misePodman *fakeMisePodman
	prunes     []misevol.PruneOptions
	pruneErr   error
	// installSpec is what the install step got. installCode and
	// installErr are returned by it. onInstall, if set, runs first.
	installSpec container.InstallSpec
	installCode int
	installErr  error
	onInstall   func()
	// tfcTeams are the Options teams. tfcMinted are the teams the fake
	// minted. dirAtTFCDelete is the state of the session dir at the
	// delete.
	tfcTeams       []config.TFCTeam
	tfcMinted      []tfc.Team
	dirAtTFCDelete bool
	// tfcCfg is the config that app passed to newTFC.
	tfcCfg tfc.Config
	// gitlab turns on the GitLab section of the Options.
	gitlab bool
	// logPath is the session log path, in a temp dir if empty. holder and
	// holderEntries are what the holder step got.
	logPath       string
	holder        egress.Holder
	holderEntries []egress.Entry
}

type fakeTFC struct{ r *recorder }

func (f fakeTFC) Add(_ context.Context, t tfc.Team) (time.Time, error) {
	if err := f.r.step("tfc mint " + t.String()); err != nil {
		return time.Time{}, err
	}
	f.r.tfcMinted = append(f.r.tfcMinted, t)
	return time.Now().Add(12 * time.Hour), nil
}

func (fakeTFC) Kind() control.Kind { return fakeKind{} }

func (f fakeTFC) DeleteAll(context.Context, io.Writer) {
	if len(f.r.tfcMinted) == 0 {
		return
	}
	f.r.events = append(f.r.events, "tfc delete")
	_, err := os.Stat(f.r.session.Dir)
	f.r.dirAtTFCDelete = err == nil
}

// runnerFunc is a dirmount.Runner.
type runnerFunc func(ctx context.Context, req dirmount.Request) (dirmount.Result, error)

func (f runnerFunc) Run(ctx context.Context, req dirmount.Request) (dirmount.Result, error) {
	return f(ctx, req)
}

// recordAll answers a record with a mount id for each dir.
func recordAll(req dirmount.Request) (dirmount.Result, error) {
	res := dirmount.Result{MntNS: 4026531840}
	for i, it := range req.Items {
		res.Items = append(res.Items, dirmount.ItemResult{Path: it.Path, State: dirmount.StateRecorded, MountID: uint64(100 + i)})
	}
	return res, nil
}

// waitRecord waits until the dir record step of the session ended, so the
// events of the step come right after "run".
func (r *recorder) waitRecord() {
	if r.containerStopped || r.controlConfig.Kinds == nil {
		return
	}
	k, ok := r.controlConfig.Kinds.Get(control.KindDir)
	if !ok {
		return
	}
	select {
	case <-k.(*dirKind).recordDone:
	case <-time.After(10 * time.Second):
	}
}

// Fake tokens. None is real.
const (
	fakeGitHubToken  = "gho_fake-github-token-for-the-app-test"
	fakeHostToken    = "glpat-fake-host-token-for-the-app-test"
	fakeSessionToken = "glpat-fake-session-token-for-the-app-test"
)

type fakeGitLabToken struct{ r *recorder }

func (t fakeGitLabToken) Value() string { return fakeSessionToken }

func (t fakeGitLabToken) Close(ctx context.Context) error {
	t.r.events = append(t.r.events, "revoke gitlab")
	t.r.revokeCtxErr = ctx.Err()
	_, err := os.Stat(t.r.session.Dir)
	t.r.dirAtRevoke = err == nil
	return t.r.revokeErr
}

type fakeLog struct {
	io.Writer
	r *recorder
}

func (l fakeLog) Close() error { l.r.events = append(l.r.events, "close log"); return nil }

const fakeMCPKey = "mcp-session-key-0123456789abcdef"

type fakeMCPProxy struct{ r *recorder }

func (fakeMCPProxy) Key() string { return fakeMCPKey }
func (fakeMCPProxy) URL(name string) string {
	return "http://host.containers.internal:41234/mcp/" + name
}
func (p fakeMCPProxy) Close() error { p.r.events = append(p.r.events, "close mcp proxy"); return nil }

type fakeProxy struct{ r *recorder }

func (p fakeProxy) Contribution() session.Contribution {
	return session.Contribution{Env: map[string]string{session.EnvGitHubProxy: "http://x"}}
}
func (p fakeProxy) Close() error       { p.r.events = append(p.r.events, "close proxy"); return nil }
func (p fakeProxy) Kind() control.Kind { return fakeKind{} }

// fakeKind is a control kind that has nothing.
type fakeKind struct{}

func (fakeKind) Add(context.Context, json.RawMessage) (json.RawMessage, error)    { return nil, nil }
func (fakeKind) Remove(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, nil }
func (fakeKind) List() (json.RawMessage, error)                                   { return json.RawMessage("[]"), nil }
func (fakeKind) Count() (int, bool)                                               { return 0, false }

type fakeControl struct{ r *recorder }

func (c fakeControl) Close() error {
	c.r.events = append(c.r.events, "close control")
	_, err := os.Stat(filepath.Join(c.r.session.Dir, control.StoppingName))
	c.r.stoppingAtClose = err == nil
	return nil
}

type fakeFilter struct{ r *recorder }

func (f fakeFilter) Contribution() session.Contribution {
	return session.Contribution{Env: map[string]string{
		session.EnvSSHAgent:         "host.containers.internal:4000",
		session.EnvSSHAgentPassword: "pw",
	}}
}
func (f fakeFilter) Close() error { f.r.events = append(f.r.events, "close ssh filter"); return nil }
func (f fakeFilter) Update([]sshagent.HostKeys, []ssh.PublicKey) error {
	f.r.events = append(f.r.events, "update ssh filter")
	return nil
}

// step records the event and fails if it is the chosen one.
func (r *recorder) step(name string) error {
	r.events = append(r.events, name)
	if r.failAt == name {
		return errors.New(name + " failed")
	}
	return nil
}

func (r *recorder) steps(t *testing.T, authority *ca.CA) steps {
	r.started = make(chan struct{})
	if r.mise == nil {
		r.misePodman = newFakeMisePodman()
		r.mise = misevol.New(misevol.TestConfig(t.TempDir()), r.misePodman)
	}
	return steps{
		geteuid: func() int { return 1000 },
		openLog: func(string) (io.WriteCloser, string, error) {
			if err := r.step("open log"); err != nil {
				return nil, "", err
			}
			if r.logPath == "" {
				r.logPath = filepath.Join(t.TempDir(), "log")
			}
			return fakeLog{&r.log, r}, r.logPath, nil
		},
		repoCheck: func(context.Context, Options) (repoResult, error) {
			if err := r.step("repo check"); err != nil {
				return repoResult{}, err
			}
			return r.repo, r.repoErr
		},
		preflight: func(_ context.Context, o Options, _ []AddedDir, writable []string) (sshSetup, string, error) {
			r.writable = writable
			r.preflightDirs = o.AddDirs
			tok := ""
			if o.GitLab != nil {
				tok = fakeHostToken
			}
			return r.ssh, tok, r.step("preflight")
		},
		sweepContainers: func(string) ([]string, error) {
			return nil, r.step("container sweep")
		},
		sweep: func(string) ([]string, error) { return nil, r.step("sweep") },
		newSession: func(p, h string, l io.Writer) (*session.Session, error) {
			if err := r.step("session"); err != nil {
				return nil, err
			}
			s, err := session.New(p, h, l)
			r.session = s
			return s, err
		},
		writeRecord: func(dir string, rec control.Record) error {
			r.record = rec
			if err := r.step("record"); err != nil {
				return err
			}
			return control.WriteRecord(dir, rec)
		},
		formatList: func(lists []control.KindList) (string, error) {
			var b strings.Builder
			for _, l := range lists {
				fmt.Fprintf(&b, "%s %s\n", l.Kind, l.Items)
			}
			return b.String() + r.listNote, r.listErr
		},
		markStopping: func(dir string) error {
			r.events = append(r.events, "stopping")
			return control.MarkStopping(dir)
		},
		startControl: func(c control.Config) (controlServer, error) {
			r.controlConfig = c
			if err := r.step("control"); err != nil {
				return nil, err
			}
			if r.controlErr != nil {
				return nil, r.controlErr
			}
			return fakeControl{r}, nil
		},
		claudeToken: func(context.Context, string) (session.Contribution, error) {
			return session.Contribution{Env: map[string]string{"TOKEN": "t"}}, r.step("token")
		},
		claudePlan: func(context.Context, string) (string, error) { return "pro", r.planErr },
		awsCreds: func(context.Context, *session.Session, []string) (session.Contribution, *awscreds.Live, error) {
			return session.Contribution{}, nil, r.step("aws")
		},
		startMCPProxy: func(c mcpproxy.Config) (mcpProxy, error) {
			r.mcpConfig = c
			if err := r.step("mcp proxy"); err != nil {
				return nil, err
			}
			c.OnSecret(fakeMCPKey)
			return fakeMCPProxy{r}, nil
		},
		claudeDir: func(_ context.Context, _ *session.Session, claudeArgs []string, mcp claudedir.MCP) (session.Contribution, error) {
			r.claudeDirArgs = claudeArgs
			r.claudeMCP = mcp
			return session.Contribution{}, r.step("claudedir")
		},
		loadCA: func(string) (*ca.CA, error) { return authority, r.step("ca") },
		ensureImage: func(context.Context, image.Options) (image.Result, error) {
			return image.Result{Tag: "stillsuit:test", ID: fakeImageID, Built: r.imageBuilt, ReplacedID: r.replacedID}, r.step("image")
		},
		cleanImages: func(_ context.Context, o image.CleanupOptions) {
			r.cleanups = append(r.cleanups, o)
			r.step("cleanimages")
			if o.Logf != nil {
				o.Logf("removed old image stillsuit:old")
			}
		},
		miseStore: func(string) *misevol.Store { return r.mise },
		pruneMise: func(_ context.Context, _ *misevol.Store, o misevol.PruneOptions) error {
			r.prunes = append(r.prunes, o)
			r.step("prunemise")
			return r.pruneErr
		},
		runInstall: func(_ context.Context, spec container.InstallSpec) (int, error) {
			r.installSpec = spec
			r.events = append(r.events, "install")
			if r.onInstall != nil {
				r.onInstall()
			}
			return r.installCode, r.installErr
		},
		ghToken: func(context.Context) (string, ghproxy.ReadToken, error) {
			return fakeGitHubToken, nil, r.step("ghtoken")
		},
		gitlabStart: func(_ context.Context, c gitlab.Config) (gitlabToken, error) {
			r.gitlabConfig = c
			// gitlab.Start adds the session token to the log. The host
			// token must be there already.
			c.Log.Add(fakeSessionToken)
			// The GitHub token must be in the log scrubber already.
			fmt.Fprintf(c.Log, "gitlab: github=%s\n", fakeGitHubToken)
			fmt.Fprintf(c.Log, "gitlab: host=%s session=%s\n", fakeHostToken, fakeSessionToken)
			if err := r.step("gitlab"); err != nil {
				return nil, err
			}
			if r.gitlabNoMint {
				return nil, nil
			}
			return fakeGitLabToken{r}, r.step("gitlab mint")
		},
		setupGitLab: gitlab.Setup,
		writeGitLabToken: func(s *session.Session, token string) error {
			if err := r.step("gitlab write"); err != nil {
				return err
			}
			return gitlab.WriteToken(s, token)
		},
		newTFC: func(c tfc.Config) (tfcSession, error) {
			r.tfcCfg = c
			return fakeTFC{r}, nil
		},
		revokeContext: revokeContext,
		startProxy: func(_ context.Context, c ghproxy.Config) (proxy, error) {
			r.proxyConfig = c
			if err := r.step("proxy"); err != nil {
				return nil, err
			}
			return fakeProxy{r}, nil
		},
		sshDir: func(s *session.Session, hosts []sshagent.HostKeys, revoked []ssh.PublicKey) (session.Contribution, error) {
			r.sshDirHosts, r.sshDirRevoked = hosts, revoked
			if err := r.step("sshdir"); err != nil {
				return session.Contribution{}, err
			}
			return session.Contribution{Mounts: []session.Mount{{
				Host: filepath.Join(s.Dir, "ssh"), Container: sshagent.ContainerDir, ReadOnly: true,
			}}}, nil
		},
		startSSHFilter: func(_ context.Context, c sshagent.Config) (sshFilter, error) {
			r.filterConfig = c
			if err := r.step("ssh filter"); err != nil {
				return nil, err
			}
			return fakeFilter{r}, nil
		},
		sshCheck: func(home, socket string, writable []string) sshagent.Checker {
			r.sshCheckSocket, r.sshCheckWritable = socket, writable
			return func(context.Context, []config.SSHHost, []ssh.PublicKey) (sshagent.Checked, error) {
				return sshagent.Checked{}, errors.New("no check in this test")
			}
		},
		// The first name is "stillsuit-test", later ones get a number.
		newName: func() string {
			r.names++
			if r.names == 1 {
				return "stillsuit-test"
			}
			return fmt.Sprintf("stillsuit-test-%d", r.names)
		},
		runContainer: func(_ context.Context, spec container.Spec) (int, error) {
			r.spec = spec
			if err := r.step("run"); err != nil {
				return 0, err
			}
			if r.onRunEnter != nil {
				r.onRunEnter()
			}
			close(r.started)
			r.waitRecord()
			if r.onRun != nil {
				r.onRun()
			}
			return r.code, r.runErr
		},
		removeContainer: func(name string) error {
			if name == r.holder.Name {
				name = "holder"
			}
			r.events = append(r.events, "rm "+name)
			return nil
		},
		containerRunning: func(_ context.Context, name string) (bool, error) {
			if r.runningAfterStart {
				select {
				case <-r.started:
				default:
					return false, r.containerErr
				}
			}
			return !r.containerStopped && r.containerErr == nil, r.containerErr
		},
		dirs: dirPlatform{
			pid: func(context.Context, string) (int, error) {
				if r.containerStopped {
					return 0, nil
				}
				select {
				case <-r.started:
					return 4242, nil
				default:
					return 0, nil
				}
			},
			runner: runnerFunc(func(_ context.Context, req dirmount.Request) (dirmount.Result, error) {
				r.dirRequests = append(r.dirRequests, req)
				if err := r.step("dir " + string(req.Op)); err != nil {
					return dirmount.Result{}, err
				}
				if r.dirRecord != nil {
					return r.dirRecord(req)
				}
				return recordAll(req)
			}),
			poll: time.Millisecond,
		},
		egressNet: func(context.Context, string) (egressNet, error) {
			return egressNet{host: netip.MustParseAddr("192.0.2.2")}, r.step("egress net")
		},
		startHolder: func(_ context.Context, h egress.Holder, entries []egress.Entry) error {
			r.holder, r.holderEntries = h, entries
			return r.step("holder")
		},
	}
}

func newCA(t *testing.T) *ca.CA {
	c, err := ca.LoadOrCreate(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func doRun(t *testing.T, r *recorder, ctx context.Context) (int, error, string) {
	t.Helper()
	r.home = t.TempDir()
	var stderr bytes.Buffer
	o := Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: t.TempDir(),
		ClaudeArgs: []string{"-p", "hi"},
		TFCTeams:   r.tfcTeams,
		Stderr:     &stderr,
	}
	if r.gitlab {
		o.GitLab = &config.GitLab{Host: "gitlab.example.test"}
	}
	code, err := run(ctx, ctx, r.steps(t, newCA(t)), o)
	return code, err, stderr.String()
}

func TestRunOrderAndCleanup(t *testing.T) {
	r := &recorder{code: 7}
	code, err, _ := doRun(t, r, t.Context())
	if err != nil || code != 7 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	want := []string{
		"open log", "repo check", "preflight", "container sweep", "sweep", "session", "record",
		"ghtoken", "token", "ca", "image", "egress net", "holder", "aws", "claudedir", "proxy", "sshdir", "ssh filter", "control", "run", "dir record",
		"stopping", "close control", "rm stillsuit-test-2", "close ssh filter", "close proxy", "rm holder", "close log",
	}
	if !reflect.DeepEqual(r.events, want) {
		t.Errorf("events:\n got %v\nwant %v", r.events, want)
	}
	if _, err := os.Stat(r.session.Dir); !os.IsNotExist(err) {
		t.Error("session dir still exists")
	}
	if r.spec.Name != "stillsuit-test-2" || r.spec.Image != fakeImageID || r.spec.MiseVolume != "" ||
		r.spec.Workdir != r.session.ProjectPath || r.spec.HomeDir != r.home ||
		r.spec.SessionID != filepath.Base(r.session.Dir) || r.spec.SessionID == "" ||
		!reflect.DeepEqual(r.spec.ClaudeArgs, []string{"-p", "hi"}) {
		t.Errorf("spec: %+v", r.spec)
	}
	if !reflect.DeepEqual(r.claudeDirArgs, []string{"-p", "hi"}) {
		t.Errorf("claude dir args: %q", r.claudeDirArgs)
	}
	env := r.spec.Contribution.Env
	if env["TOKEN"] != "t" || env[session.EnvGitHubProxy] != "http://x" || env["CLAUDE_CODE_SUBSCRIPTION_TYPE"] != "pro" {
		t.Errorf("merged env: %v", env)
	}
}

func TestFailingStepCleansUpWhatWasSetUp(t *testing.T) {
	// For each failing step, the cleanup events that must follow it.
	tests := []struct {
		failAt  string
		cleanup []string
	}{
		{"open log", nil},
		{"repo check", []string{"close log"}},
		{"preflight", []string{"close log"}},
		{"container sweep", nil}, // sweep errors are not fatal, see below
		{"sweep", nil},
		{"session", []string{"close log"}},
		{"record", []string{"stopping", "close log"}},
		{"ghtoken", []string{"stopping", "close log"}},
		{"token", []string{"stopping", "close log"}},
		{"ca", []string{"stopping", "close log"}},
		{"image", []string{"stopping", "close log"}},
		{"egress net", []string{"stopping", "close log"}},
		{"holder", []string{"stopping", "rm holder", "close log"}},
		{"aws", []string{"stopping", "rm holder", "close log"}},
		{"claudedir", []string{"stopping", "rm holder", "close log"}},
		{"proxy", []string{"stopping", "rm holder", "close log"}},
		{"sshdir", []string{"stopping", "close proxy", "rm holder", "close log"}},
		{"ssh filter", []string{"stopping", "close proxy", "rm holder", "close log"}},
		{"control", []string{"stopping", "close ssh filter", "close proxy", "rm holder", "close log"}},
		{"run", []string{"stopping", "close control", "rm stillsuit-test-2", "close ssh filter", "close proxy", "rm holder", "close log"}},
	}
	for _, tc := range tests {
		t.Run(tc.failAt, func(t *testing.T) {
			r := &recorder{failAt: tc.failAt}
			code, err, stderr := doRun(t, r, t.Context())
			if tc.failAt == "sweep" || tc.failAt == "container sweep" {
				if err != nil || code != 0 {
					t.Fatalf("sweep error must not stop the start: %d %v", code, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.failAt) && tc.failAt != "ca" {
				t.Fatalf("err = %v", err)
			}
			if code == 0 {
				t.Error("exit code 0 on failure")
			}
			// The events after the failing step are the cleanup.
			i := indexOf(r.events, tc.failAt)
			if got := r.events[i+1:]; !reflect.DeepEqual(got, tc.cleanup) && !(len(got) == 0 && len(tc.cleanup) == 0) {
				t.Errorf("cleanup:\n got %v\nwant %v", got, tc.cleanup)
			}
			if r.session != nil {
				if _, err := os.Stat(r.session.Dir); !os.IsNotExist(err) {
					t.Error("session dir still exists")
				}
			}
			if tc.failAt != "open log" && !strings.Contains(stderr, "log: "+r.logPath) {
				t.Errorf("stderr lacks the log path: %q", stderr)
			}
		})
	}
}

// A project dir that the real preflight refuses for the podman storage dir
// ends the start with exit code 2, like the other refused dirs.
func TestRunStorageDirRefusedExit2(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	reads := 0
	st.preflight = func(ctx context.Context, o Options, added []AddedDir, writable []string) (sshSetup, string, error) {
		r.events = append(r.events, "preflight")
		return preflight(ctx, storageEnv([]string{o.ProjectDir}, nil, &reads), o, added, writable)
	}
	var stderr bytes.Buffer
	code, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: t.TempDir(),
		Stderr:     &stderr,
	})
	if code != 2 || err == nil || !strings.Contains(err.Error(), "it overlaps the podman storage dir") {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if want := []string{"open log", "repo check", "preflight", "close log"}; !reflect.DeepEqual(r.events, want) {
		t.Errorf("events:\n got %v\nwant %v", r.events, want)
	}
}

func TestContainerFailureStillRemovesContainer(t *testing.T) {
	r := &recorder{code: 125, runErr: errors.New("podman failed")}
	code, err, _ := doRun(t, r, t.Context())
	if err == nil || code != 125 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if !contains(r.events, "rm stillsuit-test-2") || !contains(r.events, "close proxy") {
		t.Errorf("events: %v", r.events)
	}
}

func TestInterruptBeforeContainerStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	// Ctrl-C arrives while the image is built.
	st.ensureImage = func(context.Context, image.Options) (image.Result, error) {
		cancel()
		return image.Result{}, context.Canceled
	}
	code, err := run(t.Context(), ctx, st, Options{ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir()})
	if code != 130 || err == nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if contains(r.events, "run") || contains(r.events, "proxy") {
		t.Errorf("events: %v", r.events)
	}
	if _, err := os.Stat(r.session.Dir); !os.IsNotExist(err) {
		t.Error("session dir still exists")
	}
}

func TestOpenLogMode(t *testing.T) {
	home := t.TempDir()
	f, path, err := openLog(home)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if filepath.Dir(path) != logDir(home) {
		t.Errorf("path %s", path)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("log mode: %v %v", st, err)
	}
	dst, err := os.Stat(logDir(home))
	if err != nil || dst.Mode().Perm() != 0o700 {
		t.Errorf("log dir mode: %v %v", dst, err)
	}
	if strings.HasPrefix(path, session.SessionsDir(home)) {
		t.Error("log is inside the sessions dir")
	}
}

func TestCleanupOrderAndErrors(t *testing.T) {
	var c cleanup
	var got []string
	c.add("a", func() error { got = append(got, "a"); return nil })
	c.add("b", func() error { got = append(got, "b"); return errors.New("boom") })
	c.add("c", func() error { got = append(got, "c"); return nil })
	err := c.run()
	if !reflect.DeepEqual(got, []string{"c", "b", "a"}) {
		t.Errorf("order %v", got)
	}
	if err == nil || !strings.Contains(err.Error(), "b: boom") {
		t.Errorf("err = %v", err)
	}
}

func indexOf(l []string, s string) int {
	for i, v := range l {
		if v == s {
			return i
		}
	}
	return -1
}

func contains(l []string, s string) bool { return indexOf(l, s) >= 0 }

func TestProxyCAReachesImageBuild(t *testing.T) {
	proxyCA := newCA(t).CertPEM()
	f := filepath.Join(t.TempDir(), "proxy.pem")
	if err := os.WriteFile(f, proxyCA, 0o600); err != nil {
		t.Fatal(err)
	}
	r := &recorder{}
	st := r.steps(t, newCA(t))
	var got image.Options
	st.ensureImage = func(_ context.Context, o image.Options) (image.Result, error) {
		got = o
		return image.Result{Tag: "stillsuit:test"}, nil
	}
	r.home = t.TempDir()
	_, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(),
		ProxyCAFile: f, Stderr: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.ProxyCAPEM, proxyCA) {
		t.Errorf("ProxyCAPEM = %q", got.ProxyCAPEM)
	}
}

func TestImageCleanupRunsAfterBuild(t *testing.T) {
	r := &recorder{imageBuilt: true, replacedID: "abc123"}
	st := r.steps(t, newCA(t))
	r.home = t.TempDir()
	var stderr bytes.Buffer
	if _, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(), Stderr: &stderr,
	}); err != nil {
		t.Fatal(err)
	}
	if len(r.cleanups) != 1 {
		t.Fatalf("cleanups = %d", len(r.cleanups))
	}
	if c := r.cleanups[0]; c.Tag != "stillsuit:test" || c.ReplacedID != "abc123" || c.Stderr != &stderr {
		t.Errorf("cleanup options: %+v", c)
	}
	// The cleanup is a step between the image check and the AWS files.
	// The mise volume prune follows the image removal.
	img, clean, prune, aws := -1, -1, -1, -1
	for i, e := range r.events {
		switch e {
		case "image":
			img = i
		case "cleanimages":
			clean = i
		case "prunemise":
			prune = i
		case "aws":
			aws = i
		}
	}
	if !(img >= 0 && clean == img+1 && prune == clean+1 && aws > prune) {
		t.Errorf("events: %v", r.events)
	}
	// Its log lines go to the session log.
	if !strings.Contains(r.log.String(), "removed old image stillsuit:old") {
		t.Errorf("log: %s", r.log.String())
	}
}

func TestImageCleanupSkippedWithoutBuild(t *testing.T) {
	r := &recorder{}
	st := r.steps(t, newCA(t))
	r.home = t.TempDir()
	if _, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(), Stderr: io.Discard,
	}); err != nil {
		t.Fatal(err)
	}
	if len(r.cleanups) != 0 || contains(r.events, "cleanimages") || len(r.prunes) != 0 {
		t.Errorf("cleanup ran: %v", r.events)
	}
}

func TestUnreadablePlan(t *testing.T) {
	r := &recorder{planErr: errors.New("boom")}
	r.home = t.TempDir()
	var stderr bytes.Buffer
	if _, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(), Stderr: &stderr,
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.spec.Contribution.Env["CLAUDE_CODE_SUBSCRIPTION_TYPE"]; ok {
		t.Error("plan env set")
	}
	if !strings.Contains(stderr.String(), "could not read your Claude plan") || !strings.Contains(r.log.String(), "claude plan: boom") {
		t.Errorf("stderr %q, log %q", stderr.String(), r.log.String())
	}
}

func TestCancelDuringPlanRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	st.claudePlan = func(context.Context, string) (string, error) {
		cancel()
		return "", ctx.Err()
	}
	var stderr bytes.Buffer
	code, _ := run(t.Context(), ctx, st, Options{ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(), Stderr: &stderr})
	if code != 130 || strings.Contains(stderr.String(), "plan") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
}

func TestImageCleanupInjectedOffRemovesNothing(t *testing.T) {
	// A fake podman lists an old image and logs its calls. The integration
	// tests turn the cleanup off like this, so no rmi may reach podman.
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + dir + "/calls'\n" +
		"if [ \"$1\" = images ]; then printf 'localhost/stillsuit\\told\\tid-old\\n'; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	r := &recorder{imageBuilt: true, replacedID: "abc123"}
	st := r.steps(t, newCA(t))
	st.cleanImages = func(context.Context, image.CleanupOptions) {}
	r.home = t.TempDir()
	if _, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(), Stderr: io.Discard,
	}); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
	if strings.Contains(string(calls), "rmi") {
		t.Errorf("podman calls:\n%s", calls)
	}
	if len(r.cleanups) != 0 || contains(r.events, "cleanimages") {
		t.Errorf("cleanup ran: %v", r.events)
	}
}

func TestImageCleanupSkippedAfterFailedBuild(t *testing.T) {
	r := &recorder{imageBuilt: true, failAt: "image"}
	st := r.steps(t, newCA(t))
	r.home = t.TempDir()
	run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(), Stderr: io.Discard,
	})
	if len(r.cleanups) != 0 {
		t.Errorf("cleanup ran after a failed image step")
	}
}

func TestRebuildFlagsReachImageBuild(t *testing.T) {
	// One flag per case, so swapped fields fail.
	for _, want := range []image.Options{{Rebuild: true}, {RebuildAll: true}} {
		r := &recorder{}
		st := r.steps(t, newCA(t))
		var got image.Options
		st.ensureImage = func(_ context.Context, o image.Options) (image.Result, error) {
			got = o
			return image.Result{Tag: "stillsuit:test"}, nil
		}
		r.home = t.TempDir()
		_, err := run(t.Context(), t.Context(), st, Options{
			ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(),
			RebuildImage: want.Rebuild, RebuildAll: want.RebuildAll, Stderr: io.Discard,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.Rebuild != want.Rebuild || got.RebuildAll != want.RebuildAll {
			t.Errorf("Rebuild = %v, RebuildAll = %v, want %v, %v",
				got.Rebuild, got.RebuildAll, want.Rebuild, want.RebuildAll)
		}
	}
}

func TestProxyCAWithoutCertificateStopsBeforeBuild(t *testing.T) {
	f := filepath.Join(t.TempDir(), "proxy.pem")
	if err := os.WriteFile(f, []byte("not a certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &recorder{}
	st := r.steps(t, newCA(t))
	r.home = t.TempDir()
	_, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(),
		ProxyCAFile: f, Stderr: io.Discard,
	})
	if err == nil || !strings.Contains(err.Error(), "no certificate in proxy_ca_file") {
		t.Fatalf("err = %v", err)
	}
	for _, e := range r.events {
		if e == "image" || e == "session" {
			t.Errorf("step %q ran", e)
		}
	}
}

func TestRulesAndTokenReachProxy(t *testing.T) {
	want := rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "o/*", Permission: rules.PermWrite}}}
	for name, rc := range map[string]rules.Config{"with section": want, "no section": {}} {
		t.Run(name, func(t *testing.T) {
			r := &recorder{}
			r.home = t.TempDir()
			st := r.steps(t, newCA(t))
			var got ghproxy.Config
			st.startProxy = func(_ context.Context, c ghproxy.Config) (proxy, error) {
				got = c
				return fakeProxy{r}, nil
			}
			_, err := run(t.Context(), t.Context(), st, Options{
				ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(), GitHubRules: rc,
			})
			if err != nil {
				t.Fatal(err)
			}
			// No repo, so every placeholder is unresolved.
			rc.Sets = map[string][]string{"@origin": nil, "@remotes": nil}
			if !reflect.DeepEqual(got.Rules, rc) {
				t.Errorf("rules = %+v, want %+v", got.Rules, rc)
			}
			// The token is read for every config, also without a section.
			if got.Token != fakeGitHubToken || !contains(r.events, "ghtoken") {
				t.Errorf("token = %q, events %v", got.Token, r.events)
			}
		})
	}
}

// gitlabOptions are the run options with a gitlab section.
func gitlabOptions(r *recorder, t *testing.T, stderr io.Writer) Options {
	return Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: t.TempDir(),
		GitLab: &config.GitLab{Host: "gitlab.example.test", Rules: []config.GitLabRule{
			{Match: "group/*", Permissions: config.PermWrite},
		}},
		Stderr: stderr,
	}
}

func TestRunGitLabOrderAndCleanup(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	o := gitlabOptions(r, t, io.Discard)
	code, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), o)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	want := []string{
		"open log", "repo check", "preflight", "container sweep", "sweep", "session", "record",
		"ghtoken", "gitlab", "gitlab mint", "gitlab write", "token", "ca", "image", "egress net", "holder", "aws", "claudedir", "proxy", "sshdir", "ssh filter", "control", "run", "dir record",
		"stopping", "close control", "rm stillsuit-test-2", "close ssh filter", "close proxy", "rm holder", "revoke gitlab", "close log",
	}
	if !reflect.DeepEqual(r.events, want) {
		t.Errorf("events:\n got %v\nwant %v", r.events, want)
	}
	if !r.dirAtRevoke || r.revokeCtxErr != nil {
		t.Errorf("revoke: session dir there=%v ctx err=%v", r.dirAtRevoke, r.revokeCtxErr)
	}
	if _, err := os.Stat(r.session.Dir); !os.IsNotExist(err) {
		t.Error("session dir still exists")
	}
	c := r.gitlabConfig
	if c.GitLab != o.GitLab || c.HostToken != fakeHostToken || c.SessionID != filepath.Base(r.session.Dir) ||
		c.Home != r.home || c.Log == nil || c.Stderr == nil {
		t.Errorf("gitlab config: %+v", c)
	}
	mounts := r.spec.Contribution.Mounts
	if !slices.ContainsFunc(mounts, func(m session.Mount) bool {
		return m.Container == gitlab.ContainerDir && m.ReadOnly && m.Host == filepath.Join(r.session.Dir, "gitlab")
	}) {
		t.Errorf("no gitlab mount in %+v", mounts)
	}
	if !slices.ContainsFunc(r.spec.Contribution.GitConfig, func(e session.GitConfigEntry) bool {
		return strings.HasPrefix(e.Key, "credential.https://gitlab.example.test.")
	}) {
		t.Errorf("no gitlab git config in %+v", r.spec.Contribution.GitConfig)
	}
	if got := r.spec.Contribution.Env[session.EnvGitLabHost]; got != "gitlab.example.test" {
		t.Errorf("%s = %q", session.EnvGitLabHost, got)
	}
	if got, ok := r.spec.Contribution.Env[session.EnvGitLabRoot]; ok {
		t.Errorf("%s = %q without a context root", session.EnvGitLabRoot, got)
	}
}

// With a context root the container gets the root in its env and in the
// git config keys. The host env var stays the host name.
func TestRunGitLabContextRoot(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	o := gitlabOptions(r, t, io.Discard)
	o.GitLab.Root = "git"
	if _, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), o); err != nil {
		t.Fatal(err)
	}
	env := r.spec.Contribution.Env
	if env[session.EnvGitLabHost] != "gitlab.example.test" || env[session.EnvGitLabRoot] != "git" {
		t.Errorf("env %s=%q %s=%q", session.EnvGitLabHost, env[session.EnvGitLabHost], session.EnvGitLabRoot, env[session.EnvGitLabRoot])
	}
	var keys []string
	for _, e := range r.spec.Contribution.GitConfig {
		if strings.Contains(e.Key, "gitlab.example.test") {
			keys = append(keys, e.Key)
		}
	}
	want := []string{
		"credential.https://gitlab.example.test/git.helper",
		"credential.https://gitlab.example.test/git.helper",
		"http.https://gitlab.example.test/git/.followRedirects",
		"url.https://gitlab.example.test/git/.insteadOf",
		"url.https://gitlab.example.test/git/.insteadOf",
	}
	if !reflect.DeepEqual(keys, want) {
		t.Errorf("git config keys:\n got %q\nwant %q", keys, want)
	}
}

func TestRunGitLabGetsProxyCAFile(t *testing.T) {
	f := filepath.Join(t.TempDir(), "proxy.pem")
	if err := os.WriteFile(f, newCA(t).CertPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &recorder{}
	r.home = t.TempDir()
	o := gitlabOptions(r, t, io.Discard)
	o.ProxyCAFile = f
	if _, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), o); err != nil {
		t.Fatal(err)
	}
	if r.gitlabConfig.ExtraCAFile != f {
		t.Errorf("ExtraCAFile = %q", r.gitlabConfig.ExtraCAFile)
	}
}

func TestRunWithoutGitLab(t *testing.T) {
	r := &recorder{}
	if _, err, _ := doRun(t, r, t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, e := range r.events {
		if strings.Contains(e, "gitlab") {
			t.Errorf("GitLab step %q ran without a gitlab section", e)
		}
	}
	for _, m := range r.spec.Contribution.Mounts {
		if m.Container == gitlab.ContainerDir {
			t.Errorf("gitlab mount without a gitlab section: %+v", m)
		}
	}
	if _, err := os.Stat(filepath.Join(r.session.Dir, "gitlab")); !os.IsNotExist(err) {
		t.Error("gitlab dir in the session dir")
	}
	if gc := r.spec.Contribution.GitConfig; len(gc) != 0 {
		t.Errorf("gitlab git config without a gitlab section: %+v", gc)
	}
	if _, ok := r.spec.Contribution.Env[session.EnvGitLabHost]; ok {
		t.Errorf("%s without a gitlab section", session.EnvGitLabHost)
	}
	if _, ok := r.spec.Contribution.Env[session.EnvGitLabRoot]; ok {
		t.Errorf("%s without a gitlab section", session.EnvGitLabRoot)
	}
}

// A gitlab section with no matching project still sets up GitLab in the
// container: the mount, the env and the git config. Only the token file
// and the revoke are missing.
func TestRunGitLabNoMint(t *testing.T) {
	r := &recorder{gitlabNoMint: true}
	r.home = t.TempDir()
	o := gitlabOptions(r, t, io.Discard)
	o.GitLab.Root = "git"
	if _, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), o); err != nil {
		t.Fatal(err)
	}
	if contains(r.events, "gitlab write") || contains(r.events, "revoke gitlab") {
		t.Errorf("events: %v", r.events)
	}
	want := filepath.Join(r.session.Dir, "gitlab")
	if !slices.ContainsFunc(r.spec.Contribution.Mounts, func(m session.Mount) bool {
		return m.Container == gitlab.ContainerDir && m.ReadOnly && m.Host == want
	}) {
		t.Errorf("no gitlab mount in %+v", r.spec.Contribution.Mounts)
	}
	wantC, err := gitlab.Setup(r.session, *o.GitLab)
	if err != nil {
		t.Fatal(err)
	}
	var wantKeys, gotKeys []string
	for _, e := range wantC.GitConfig {
		wantKeys = append(wantKeys, e.Key)
	}
	for _, e := range r.spec.Contribution.GitConfig {
		gotKeys = append(gotKeys, e.Key)
	}
	if !slices.Equal(gotKeys, wantKeys) || len(wantKeys) != 5 {
		t.Errorf("git config keys %v, want the 5 GitLab entries %v", gotKeys, wantKeys)
	}
	env := r.spec.Contribution.Env
	if env[session.EnvGitLabHost] != "gitlab.example.test" || env[session.EnvGitLabRoot] != "git" {
		t.Errorf("env %s=%q %s=%q", session.EnvGitLabHost, env[session.EnvGitLabHost], session.EnvGitLabRoot, env[session.EnvGitLabRoot])
	}
}

// liveGitLab is a GitLab state that minted nothing at start and is the
// gitlab kind of the session.
type liveGitLab struct {
	fakeGitLabToken
	control.Kind
}

func (liveGitLab) Value() string { return "" }

// A GitLab state with no token at start: no token file, but the revoke
// step runs, since a change can mint later, and the state is the gitlab
// kind. The token file path is the one the setup makes.
func TestRunGitLabLiveWithoutMint(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	live := liveGitLab{fakeGitLabToken{r}, gitlab.NewKind(nil, nil)}
	st.gitlabStart = func(_ context.Context, c gitlab.Config) (gitlabToken, error) {
		r.gitlabConfig = c
		r.events = append(r.events, "gitlab")
		return live, nil
	}
	if _, err := run(t.Context(), t.Context(), st, gitlabOptions(r, t, io.Discard)); err != nil {
		t.Fatal(err)
	}
	if contains(r.events, "gitlab write") || !contains(r.events, "revoke gitlab") {
		t.Errorf("events: %v", r.events)
	}
	if k, ok := r.controlConfig.Kinds.Get(control.KindGitLab); !ok || k != control.Kind(live) {
		t.Errorf("gitlab kind %T", k)
	}
	if want := filepath.Join(r.session.Dir, "gitlab", "token"); r.gitlabConfig.TokenFile != want {
		t.Errorf("token file %q, want %q", r.gitlabConfig.TokenFile, want)
	}
}

// Each failed revoke at exit gets its own warning line.
func TestRunGitLabRevokeFailuresOneLineEach(t *testing.T) {
	r := &recorder{revokeErr: errors.New("gitlab: revoke name=stillsuit-x id=7 failed\ngitlab: revoke name=stillsuit-x-2 id=8 failed")}
	r.home = t.TempDir()
	var stderr bytes.Buffer
	if _, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), gitlabOptions(r, t, &stderr)); err != nil {
		t.Fatal(err)
	}
	want := "stillsuit: warning: gitlab: revoke name=stillsuit-x id=7 failed\n" +
		"stillsuit: warning: gitlab: revoke name=stillsuit-x-2 id=8 failed\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q", stderr.String())
	}
}

func TestRunGitLabFailingStep(t *testing.T) {
	// For each failing step, the cleanup events that must follow it.
	tests := []struct {
		failAt  string
		cleanup []string
	}{
		// Nothing minted, no record: nothing to revoke.
		{"gitlab", []string{"stopping", "close log"}},
		// A pending record or a minted token: revoked before the
		// session dir is deleted.
		{"gitlab mint", []string{"stopping", "revoke gitlab", "close log"}},
		{"gitlab write", []string{"stopping", "revoke gitlab", "close log"}},
		{"token", []string{"stopping", "revoke gitlab", "close log"}},
		{"image", []string{"stopping", "revoke gitlab", "close log"}},
		{"proxy", []string{"stopping", "rm holder", "revoke gitlab", "close log"}},
		{"run", []string{"stopping", "close control", "rm stillsuit-test-2", "close ssh filter", "close proxy", "rm holder", "revoke gitlab", "close log"}},
	}
	for _, tc := range tests {
		t.Run(tc.failAt, func(t *testing.T) {
			r := &recorder{failAt: tc.failAt}
			r.home = t.TempDir()
			var stderr bytes.Buffer
			code, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), gitlabOptions(r, t, &stderr))
			if err == nil || code != 1 || !strings.Contains(err.Error(), tc.failAt) {
				t.Fatalf("code=%d err=%v", code, err)
			}
			i := indexOf(r.events, tc.failAt)
			if got := r.events[i+1:]; !reflect.DeepEqual(got, tc.cleanup) {
				t.Errorf("cleanup:\n got %v\nwant %v", got, tc.cleanup)
			}
			if contains(r.events, "revoke gitlab") && (!r.dirAtRevoke || r.revokeCtxErr != nil) {
				t.Errorf("revoke: session dir there=%v ctx err=%v", r.dirAtRevoke, r.revokeCtxErr)
			}
			if _, err := os.Stat(r.session.Dir); !os.IsNotExist(err) {
				t.Error("session dir still exists")
			}
			if !strings.Contains(stderr.String(), "log: "+r.logPath) {
				t.Errorf("stderr lacks the log path: %q", stderr.String())
			}
		})
	}
}

func TestRunGitLabInterruptDuringMint(t *testing.T) {
	tests := []struct {
		name  string
		cause error
		code  int
	}{
		{"Ctrl-C", nil, 130},
		{"SIGTERM", &SignalError{syscall.SIGTERM}, 143},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			r := &recorder{}
			r.home = t.TempDir()
			st := r.steps(t, newCA(t))
			// A signal arrives during the mint. The pending record comes
			// back with the error.
			st.gitlabStart = func(ctx context.Context, c gitlab.Config) (gitlabToken, error) {
				r.events = append(r.events, "gitlab")
				cancel(tc.cause)
				return fakeGitLabToken{r}, ctx.Err()
			}
			code, err := run(t.Context(), ctx, st, gitlabOptions(r, t, io.Discard))
			if code != tc.code || !errors.Is(err, errInterrupted) {
				t.Fatalf("code=%d err=%v", code, err)
			}
			if want := []string{"gitlab", "stopping", "revoke gitlab", "close log"}; !reflect.DeepEqual(r.events[indexOf(r.events, "gitlab"):], want) {
				t.Errorf("events: %v", r.events)
			}
			// The revoke gets its own context, not the cancelled start context.
			if !r.dirAtRevoke || r.revokeCtxErr != nil {
				t.Errorf("revoke: session dir there=%v ctx err=%v", r.dirAtRevoke, r.revokeCtxErr)
			}
			if _, err := os.Stat(r.session.Dir); !os.IsNotExist(err) {
				t.Error("session dir still exists")
			}
		})
	}
}

func TestRunGitLabRevokeFailureIsAWarning(t *testing.T) {
	r := &recorder{revokeErr: errors.New("gitlab: revoke name=stillsuit-x id=7 failed, the record stays for the next start: boom")}
	r.home = t.TempDir()
	r.code = 3
	var stderr bytes.Buffer
	code, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), gitlabOptions(r, t, &stderr))
	if err != nil || code != 3 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	want := "stillsuit: warning: " + r.revokeErr.Error() + "\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	if i := indexOf(r.events, "revoke gitlab"); i < 0 || i > indexOf(r.events, "close log") {
		t.Errorf("events: %v", r.events)
	}
	if !r.dirAtRevoke {
		t.Error("session dir was gone at the revoke")
	}
}

func TestRunGitLabLogHasNoToken(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	r.ssh.warnings = []string{"warning with " + fakeHostToken}
	if _, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), gitlabOptions(r, t, io.Discard)); err != nil {
		t.Fatal(err)
	}
	log := r.log.String()
	for _, secret := range []string{fakeHostToken, fakeSessionToken, fakeGitHubToken} {
		if strings.Contains(log, secret) {
			t.Errorf("log holds a token:\n%s", log)
		}
	}
	if strings.Count(log, "[redacted]") < 3 {
		t.Errorf("log:\n%s", log)
	}
}

func TestRunLogFlushesPartialLine(t *testing.T) {
	// On success and after a failed start. The partial line is the last
	// write before the log is closed.
	for _, failAt := range []string{"", "aws"} {
		t.Run("fail at "+failAt, func(t *testing.T) {
			r := &recorder{failAt: failAt}
			r.home = t.TempDir()
			st := r.steps(t, newCA(t))
			// The holder is the last container to go, in both cases.
			st.removeContainer = func(name string) error {
				if name == r.holder.Name {
					fmt.Fprint(r.session.Log, "partial "+fakeSessionToken)
				}
				return nil
			}
			run(t.Context(), t.Context(), st, gitlabOptions(r, t, io.Discard))
			if log := r.log.String(); !strings.HasSuffix(log, "\npartial [redacted]") {
				t.Errorf("log does not end with the scrubbed partial line:\n%s", log)
			}
		})
	}
}

// doMiseRun runs a session in a project dir with the given files and
// added dirs. Paths are relative to a temp dir that holds the project dir
// "parent/proj".
func doMiseRun(t *testing.T, r *recorder, files []string, addDirs []string) (int, error) {
	t.Helper()
	r.home = t.TempDir()
	base := t.TempDir()
	proj := filepath.Join(base, "parent", "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		p := filepath.Join(base, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var dirs []string
	for _, d := range addDirs {
		p := filepath.Join(base, d)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, p)
	}
	return run(t.Context(), t.Context(), r.steps(t, newCA(t)), Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: proj,
		AddDirs:    dirs,
		Stderr:     io.Discard,
	})
}

// Exit 123 is a mise failure only when the host saw a mise config in the
// project dir.
func TestMiseExitMessage(t *testing.T) {
	const msg = "mise install in the container failed (exit 123)"
	for _, tc := range []struct {
		name    string
		files   []string
		addDirs []string
		code    int
		runErr  error
		wantErr string
	}{
		{"project config", []string{"parent/proj/mise.toml"}, nil, container.ExitMise, nil, msg},
		{"nested config file", []string{"parent/proj/.config/mise/config.toml"}, nil, container.ExitMise, nil, msg},
		{"no config", nil, nil, container.ExitMise, nil, ""},
		{"config in the parent dir", []string{"parent/mise.toml"}, nil, container.ExitMise, nil, ""},
		{"config only in an added dir", []string{"added/mise.toml"}, []string{"added"}, container.ExitMise, nil, ""},
		{"config in an added dir that holds the project", []string{"parent/mise.toml"}, []string{"parent"}, container.ExitMise, nil, ""},
		{"other code", []string{"parent/proj/mise.toml"}, nil, 1, nil, ""},
		{"signal code", []string{"parent/proj/mise.toml"}, nil, 130, nil, ""},
		{"podman error", []string{"parent/proj/mise.toml"}, nil, container.ExitMise, errors.New("podman failed"), "podman failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &recorder{code: tc.code, runErr: tc.runErr}
			code, err := doMiseRun(t, r, tc.files, tc.addDirs)
			if code != tc.code {
				t.Errorf("code = %d, want %d", code, tc.code)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("err = %v", err)
				}
			} else if err == nil || !strings.HasPrefix(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want %q", err, tc.wantErr)
			}
			if !contains(r.events, "rm stillsuit-test-2") {
				t.Errorf("events: %v", r.events)
			}
		})
	}
}

// stubPodman puts a podman on PATH that writes its args, one per line and
// a blank line after each call, to the returned file. A `ps` call prints
// psOut.
func stubPodman(t *testing.T, psOut string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + log + "'\necho >> '" + log + "'\n" +
		"if [ \"$1\" = ps ]; then printf '%s\\n' '" + psOut + "'; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// The stop step and the sweep remove the container with its HOME volume.
func TestRemoveContainerWithVolume(t *testing.T) {
	log := stubPodman(t, "")
	if err := realSteps().removeContainer("stillsuit-x"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if string(b) != "rm\n-f\n-v\n--ignore\nstillsuit-x\n\n" {
		t.Errorf("stop step args %q", b)
	}

	home := t.TempDir()
	log = stubPodman(t, `[{"Names":["dead-c"],"Labels":{"stillsuit.session":"dead"}}]`)
	removed, err := sweepContainers(home)
	if err != nil || !reflect.DeepEqual(removed, []string{"dead-c"}) {
		t.Fatalf("removed %v, err %v", removed, err)
	}
	b, _ = os.ReadFile(log)
	calls := strings.Split(strings.TrimSuffix(string(b), "\n\n"), "\n\n")
	if len(calls) != 2 || !strings.HasPrefix(calls[0], "ps\n") || calls[1] != "rm\n-f\n-v\n--ignore\ndead-c" {
		t.Errorf("sweep calls %q", calls)
	}
}

// The sweep reads podman 5 ps JSON, where Names is a list and Labels a map,
// and removes only the containers of dead sessions.
func TestSweepContainersPodman5JSON(t *testing.T) {
	home := t.TempDir()
	live, err := session.New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	ps := `[
{"Id":"1","Names":["stillsuit-live"],"Labels":{"stillsuit.session":"` + filepath.Base(live.Dir) + `","org.opencontainers.image.title":"x"}},
{"Id":"2","Names":["stillsuit-dead"],"Labels":{"stillsuit.session":"dead"}},
{"Id":"3","Names":["unlabelled"],"Labels":null}]`
	log := stubPodman(t, ps)
	removed, err := sweepContainers(home)
	if err != nil || !reflect.DeepEqual(removed, []string{"stillsuit-dead"}) {
		t.Fatalf("removed %v, err %v", removed, err)
	}
	b, _ := os.ReadFile(log)
	calls := strings.Split(strings.TrimSuffix(string(b), "\n\n"), "\n\n")
	if len(calls) != 2 || !strings.Contains(calls[0], "--format\njson") || calls[1] != "rm\n-f\n-v\n--ignore\nstillsuit-dead" {
		t.Errorf("sweep calls %q", calls)
	}

	log = stubPodman(t, "[]")
	removed, err = sweepContainers(home)
	if err != nil || len(removed) != 0 {
		t.Fatalf("empty: removed %v, err %v", removed, err)
	}
	b, _ = os.ReadFile(log)
	if strings.Contains(string(b), "rm\n") {
		t.Errorf("rm called on empty output: %q", b)
	}
}

func tfcMount(r *recorder) bool {
	want := session.Mount{Host: filepath.Join(r.session.Dir, "tfc"), Container: "/etc/stillsuit/tfc", ReadOnly: true}
	return slices.Contains(r.spec.Contribution.Mounts, want)
}

// A session without teams gets the tfc mount and has no tfc events. A
// session with teams mints in order and deletes before the session dir goes.
func TestTFCStartAndStopOrder(t *testing.T) {
	none := &recorder{}
	if code, err, _ := doRun(t, none, t.Context()); err != nil || code != 0 {
		t.Fatalf("no teams: code=%d err=%v", code, err)
	}
	if !tfcMount(none) {
		t.Errorf("no teams: no tfc mount in %+v", none.spec.Contribution.Mounts)
	}
	for _, e := range none.events {
		if strings.HasPrefix(e, "tfc") {
			t.Errorf("event %q in a session without teams", e)
		}
	}
	r := &recorder{gitlab: true, tfcTeams: []config.TFCTeam{{Org: "o", Name: "a"}, {Org: "o", Name: "b"}}}
	code, err, stderr := doRun(t, r, t.Context())
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if !tfcMount(r) {
		t.Error("no tfc mount")
	}
	at := func(e string) int { return slices.Index(r.events, e) }
	if !(at("gitlab mint") < at("tfc mint o/a") && at("tfc mint o/a") < at("tfc mint o/b") && at("tfc mint o/b") < at("image")) {
		t.Errorf("mint order: %v", r.events)
	}
	if !(at("rm stillsuit-test-2") < at("tfc delete") && at("tfc delete") < at("revoke gitlab")) || !r.dirAtTFCDelete {
		t.Errorf("delete order, session dir present %t: %v", r.dirAtTFCDelete, r.events)
	}
	if n := strings.Count(stderr, "stillsuit: tfc team o/"); n != 2 || !strings.Contains(stderr, "tfc team o/a valid until ") {
		t.Errorf("stderr: %q", stderr)
	}
}

// The tfc kind gets the name rule of the config package, because
// internal/tfc may not import it.
func TestTFCParseTeamIsConfigRule(t *testing.T) {
	r := &recorder{}
	if code, err, _ := doRun(t, r, t.Context()); err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if got, err := r.tfcCfg.ParseTeam("o/a"); err != nil || got.String() != "o/a" {
		t.Errorf("o/a: %v, %v", got, err)
	}
	for _, v := range []string{"-a/b"} {
		if _, err := r.tfcCfg.ParseTeam(v); err == nil {
			t.Errorf("%q: no error", v)
		}
	}
}

// A failed first mint, as with a missing login, ends the start with exit 1
// and deletes nothing, because nothing was minted.
func TestTFCFirstMintFailsDeletesNothing(t *testing.T) {
	r := &recorder{failAt: "tfc mint o/a", tfcTeams: []config.TFCTeam{{Org: "o", Name: "a"}}}
	code, err, _ := doRun(t, r, t.Context())
	if code != 1 || err == nil || !strings.Contains(err.Error(), "tfc mint o/a failed") {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if slices.Contains(r.events, "image") || slices.Contains(r.events, "tfc delete") {
		t.Errorf("start went on or deleted: %v", r.events)
	}
}

// A failed mint ends the start with exit 1 and deletes the tokens minted
// before it.
func TestTFCFailedMintDeletes(t *testing.T) {
	r := &recorder{failAt: "tfc mint o/b", tfcTeams: []config.TFCTeam{{Org: "o", Name: "a"}, {Org: "o", Name: "b"}}}
	code, err, _ := doRun(t, r, t.Context())
	if code != 1 || err == nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if slices.Contains(r.events, "image") || slices.Contains(r.events, "run") {
		t.Errorf("start went on: %v", r.events)
	}
	if !(slices.Index(r.events, "tfc mint o/b") < slices.Index(r.events, "tfc delete")) || !r.dirAtTFCDelete {
		t.Errorf("no delete after the failed mint: %v", r.events)
	}
}
