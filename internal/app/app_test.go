package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/ca"
	"stillsuit/internal/container"
	"stillsuit/internal/ghproxy"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/image"
	"stillsuit/internal/session"
	"stillsuit/internal/sshagent"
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
	// ssh is returned by preflight.
	ssh sshSetup
	// writable are the dirs preflight got.
	writable []string
	// sshDirHosts and filterConfig are what the SSH steps got.
	sshDirHosts   []sshagent.HostKeys
	sshDirRevoked []ssh.PublicKey
	filterConfig  sshagent.Config
}

type fakeLog struct {
	io.Writer
	r *recorder
}

func (l fakeLog) Close() error { l.r.events = append(l.r.events, "close log"); return nil }

type fakeProxy struct{ r *recorder }

func (p fakeProxy) Contribution() session.Contribution {
	return session.Contribution{Env: map[string]string{session.EnvGitHubProxy: "http://x"}}
}
func (p fakeProxy) Close() error { p.r.events = append(p.r.events, "close proxy"); return nil }

type fakeFilter struct{ r *recorder }

func (f fakeFilter) Contribution() session.Contribution {
	return session.Contribution{Env: map[string]string{
		session.EnvSSHAgent:         "host.containers.internal:4000",
		session.EnvSSHAgentPassword: "pw",
	}}
}
func (f fakeFilter) Close() error { f.r.events = append(f.r.events, "close ssh filter"); return nil }

// step records the event and fails if it is the chosen one.
func (r *recorder) step(name string) error {
	r.events = append(r.events, name)
	if r.failAt == name {
		return errors.New(name + " failed")
	}
	return nil
}

func (r *recorder) steps(t *testing.T, authority *ca.CA) steps {
	return steps{
		geteuid: func() int { return 1000 },
		openLog: func(string) (io.WriteCloser, string, error) {
			if err := r.step("open log"); err != nil {
				return nil, "", err
			}
			return fakeLog{io.Discard, r}, "/fake/log", nil
		},
		preflight: func(_ context.Context, _ Options, writable []string) (sshSetup, error) {
			r.writable = writable
			return r.ssh, r.step("preflight")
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
		claudeToken: func(context.Context, string) (session.Contribution, error) {
			return session.Contribution{Env: map[string]string{"TOKEN": "t"}}, r.step("token")
		},
		awsCreds: func(context.Context, *session.Session, []string) (session.Contribution, error) {
			return session.Contribution{}, r.step("aws")
		},
		claudeDir: func(_ context.Context, _ *session.Session, claudeArgs []string) (session.Contribution, error) {
			r.claudeDirArgs = claudeArgs
			return session.Contribution{}, r.step("claudedir")
		},
		loadCA: func(string) (*ca.CA, error) { return authority, r.step("ca") },
		ensureImage: func(context.Context, image.Options) (string, error) {
			return "stillsuit:test", r.step("image")
		},
		ghToken: func(context.Context) (string, error) { return "tok", r.step("ghtoken") },
		startProxy: func(context.Context, ghproxy.Config) (proxy, error) {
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
		newName: func() string { return "stillsuit-test" },
		runContainer: func(_ context.Context, spec container.Spec) (int, error) {
			r.spec = spec
			if err := r.step("run"); err != nil {
				return 0, err
			}
			return r.code, r.runErr
		},
		removeContainer: func(name string) error {
			r.events = append(r.events, "rm "+name)
			return nil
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
	code, err := run(ctx, ctx, r.steps(t, newCA(t)), Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: t.TempDir(),
		ClaudeArgs: []string{"-p", "hi"},
		Stderr:     &stderr,
	})
	return code, err, stderr.String()
}

func TestRunOrderAndCleanup(t *testing.T) {
	r := &recorder{code: 7}
	code, err, _ := doRun(t, r, t.Context())
	if err != nil || code != 7 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	want := []string{
		"open log", "preflight", "container sweep", "sweep", "session",
		"ghtoken", "token", "ca", "image", "aws", "claudedir", "proxy", "run", "rm stillsuit-test", "close proxy", "close log",
	}
	if !reflect.DeepEqual(r.events, want) {
		t.Errorf("events:\n got %v\nwant %v", r.events, want)
	}
	if _, err := os.Stat(r.session.Dir); !os.IsNotExist(err) {
		t.Error("session dir still exists")
	}
	if r.spec.Name != "stillsuit-test" || r.spec.Image != "stillsuit:test" ||
		r.spec.Workdir != r.session.ProjectPath || r.spec.HomeDir != r.home ||
		r.spec.SessionID != filepath.Base(r.session.Dir) || r.spec.SessionID == "" ||
		!reflect.DeepEqual(r.spec.ClaudeArgs, []string{"-p", "hi"}) {
		t.Errorf("spec: %+v", r.spec)
	}
	if !reflect.DeepEqual(r.claudeDirArgs, []string{"-p", "hi"}) {
		t.Errorf("claude dir args: %q", r.claudeDirArgs)
	}
	env := r.spec.Contribution.Env
	if env["TOKEN"] != "t" || env[session.EnvGitHubProxy] != "http://x" {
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
		{"preflight", []string{"close log"}},
		{"container sweep", nil}, // sweep errors are not fatal, see below
		{"sweep", nil},
		{"session", []string{"close log"}},
		{"ghtoken", []string{"close log"}},
		{"token", []string{"close log"}},
		{"ca", []string{"close log"}},
		{"image", []string{"close log"}},
		{"aws", []string{"close log"}},
		{"claudedir", []string{"close log"}},
		{"proxy", []string{"close log"}},
		{"run", []string{"rm stillsuit-test", "close proxy", "close log"}},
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
			if tc.failAt != "open log" && !strings.Contains(stderr, "log: /fake/log") {
				t.Errorf("stderr lacks the log path: %q", stderr)
			}
		})
	}
}

func TestContainerFailureStillRemovesContainer(t *testing.T) {
	r := &recorder{code: 125, runErr: errors.New("podman failed")}
	code, err, _ := doRun(t, r, t.Context())
	if err == nil || code != 125 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if !contains(r.events, "rm stillsuit-test") || !contains(r.events, "close proxy") {
		t.Errorf("events: %v", r.events)
	}
}

func TestInterruptBeforeContainerStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	// Ctrl-C arrives while the image is built.
	st.ensureImage = func(context.Context, image.Options) (string, error) {
		cancel()
		return "", context.Canceled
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
	st.ensureImage = func(_ context.Context, o image.Options) (string, error) {
		got = o
		return "stillsuit:test", nil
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

func TestRebuildFlagsReachImageBuild(t *testing.T) {
	// One flag per case, so swapped fields fail.
	for _, want := range []image.Options{{Rebuild: true}, {RebuildAll: true}} {
		r := &recorder{}
		st := r.steps(t, newCA(t))
		var got image.Options
		st.ensureImage = func(_ context.Context, o image.Options) (string, error) {
			got = o
			return "stillsuit:test", nil
		}
		r.home = t.TempDir()
		_, err := run(t.Context(), t.Context(), st, Options{
			ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(),
			Rebuild: want.Rebuild, RebuildAll: want.RebuildAll, Stderr: io.Discard,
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
			if !reflect.DeepEqual(got.Rules, rc) {
				t.Errorf("rules = %+v, want %+v", got.Rules, rc)
			}
			// The token is read for every config, also without a section.
			if got.Token != "tok" || !contains(r.events, "ghtoken") {
				t.Errorf("token = %q, events %v", got.Token, r.events)
			}
		})
	}
}
