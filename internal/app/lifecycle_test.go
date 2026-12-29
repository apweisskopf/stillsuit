package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/config"
	"stillsuit/internal/container"
	"stillsuit/internal/ghproxy"
	"stillsuit/internal/gitlab"
	"stillsuit/internal/session"
	"stillsuit/internal/sshagent"
)

func TestCheckProjectDir(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	cfg := filepath.Join(home, ".config", "stillsuit")
	dirs := []string{
		cfg,
		filepath.Join(cfg, "ca"),
		filepath.Join(home, ".config", "gh"),
		filepath.Join(home, ".config", "glab-cli"),
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws", "sso"),
		filepath.Join(home, ".terraform.d"),
		filepath.Join(home, ".claude", "projects"),
		filepath.Join(home, ".gnupg"),
		filepath.Join(home, ".kube"),
		filepath.Join(home, ".docker", "contexts"),
		filepath.Join(home, "Library", "Keychains"),
		filepath.Join(home, ".local", "state", "stillsuit", "sessions"),
		filepath.Join(home, "work", "proj"),
		filepath.Join(home, ".config", "other"),
		filepath.Join(root, "elsewhere"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "homelink")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	// Resolved, because t.TempDir may sit behind a symlink.
	real, _ := filepath.EvalSymlinks(root)
	home = filepath.Join(real, "home")

	tests := []struct {
		name    string
		project string
		ok      bool
	}{
		{"root", "/", false},
		{"home", home, false},
		{"home by symlink", link, false},
		{"parent of home", real, false},
		{"dot config", filepath.Join(home, ".config"), false},
		{"stillsuit config", cfg, false},
		{"inside stillsuit config", filepath.Join(cfg, "ca"), false},
		{"state dir", filepath.Join(home, ".local", "state", "stillsuit"), false},
		{"inside state dir", filepath.Join(home, ".local", "state", "stillsuit", "sessions"), false},
		{"parent of state dir", filepath.Join(home, ".local"), false},
		{"ssh", filepath.Join(home, ".ssh"), false},
		{"inside aws", filepath.Join(home, ".aws", "sso"), false},
		{"terraform.d", filepath.Join(home, ".terraform.d"), false},
		{"gh config", filepath.Join(home, ".config", "gh"), false},
		{"glab config", filepath.Join(home, ".config", "glab-cli"), false},
		{"inside claude", filepath.Join(home, ".claude", "projects"), false},
		{"gnupg", filepath.Join(home, ".gnupg"), false},
		{"kube", filepath.Join(home, ".kube"), false},
		{"inside docker", filepath.Join(home, ".docker", "contexts"), false},
		{"inside library", filepath.Join(home, "Library", "Keychains"), false},
		{"project in home", filepath.Join(home, "work", "proj"), true},
		{"other dot config dir", filepath.Join(home, ".config", "other"), true},
		{"outside home", filepath.Join(real, "elsewhere"), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkProjectDir(tc.project, home, cfg, nil)
			if (err == nil) != tc.ok {
				t.Errorf("checkProjectDir(%s) = %v, want ok=%v", tc.project, err, tc.ok)
			}
		})
	}
}

func TestRunRefusesBadProjectBeforeAnyStep(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	code, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: r.home,
	})
	if err == nil || code != 2 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if len(r.events) != 0 {
		t.Errorf("events: %v", r.events)
	}
}

func TestRunRefusesBadPathForPodman(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	proj := filepath.Join(t.TempDir(), "a:b")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	code, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: proj,
	})
	if err == nil || code == 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if contains(r.events, "ghtoken") || contains(r.events, "run") {
		t.Errorf("events: %v", r.events)
	}
}

func TestSignalExitCodeBeforeContainer(t *testing.T) {
	tests := []struct {
		name  string
		cause error
		want  int
	}{
		{"SIGTERM", &SignalError{syscall.SIGTERM}, 143},
		{"SIGHUP", &SignalError{syscall.SIGHUP}, 129},
		{"SIGINT", &SignalError{syscall.SIGINT}, 130},
		{"plain cancel", context.Canceled, 130},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// SIGTERM comes through ctx, the parent of startCtx.
			ctx, cancel := context.WithCancelCause(t.Context())
			startCtx, stop := context.WithCancel(ctx)
			defer stop()
			r := &recorder{}
			r.home = t.TempDir()
			st := r.steps(t, newCA(t))
			st.ghToken = func(context.Context) (string, ghproxy.ReadToken, error) {
				cancel(tc.cause)
				return "", nil, context.Cause(ctx)
			}
			code, err := run(ctx, startCtx, st, Options{ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir()})
			if code != tc.want || !errors.Is(err, errInterrupted) {
				t.Fatalf("code=%d err=%v", code, err)
			}
			if contains(r.events, "run") {
				t.Errorf("container started: %v", r.events)
			}
		})
	}
}

func TestSignalBetweenProxyAndContainer(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	st.startProxy = func(context.Context, ghproxy.Config) (proxy, error) {
		cancel(&SignalError{syscall.SIGTERM})
		return fakeProxy{r}, nil
	}
	code, err := run(ctx, ctx, st, Options{ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir()})
	if code != 143 || !errors.Is(err, errInterrupted) {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if contains(r.events, "run") || !contains(r.events, "close proxy") {
		t.Errorf("events: %v", r.events)
	}
}

func TestNotifyContextCause(t *testing.T) {
	ctx, stop := NotifyContext(t.Context(), syscall.SIGUSR1)
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("not cancelled")
	}
	var se *SignalError
	if !errors.As(context.Cause(ctx), &se) || se.ExitCode() != 128+int(syscall.SIGUSR1) {
		t.Errorf("cause = %v", context.Cause(ctx))
	}
}

func TestReleaseCalledAfterContainer(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	released := false
	_, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(),
		Release: func() { released = contains(r.events, "run") && !contains(r.events, "close proxy") },
	})
	if err != nil || !released {
		t.Errorf("err=%v released=%v events=%v", err, released, r.events)
	}
}

func TestPanicInStepStillCleansUp(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	st.runContainer = func(context.Context, container.Spec) (int, error) { panic("boom") }
	func() {
		defer func() { recover() }()
		run(t.Context(), t.Context(), st, Options{ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir()})
	}()
	for _, want := range []string{"rm stillsuit-test-2", "close proxy", "close log"} {
		if !contains(r.events, want) {
			t.Errorf("missing %q in %v", want, r.events)
		}
	}
	if _, err := os.Stat(r.session.Dir); !os.IsNotExist(err) {
		t.Error("session dir still exists")
	}
}

func TestPreflight(t *testing.T) {
	ok := env{
		lookPath: func(string) (string, error) { return "/bin/x", nil },
		run:      func(context.Context, string, ...string) (string, error) { return "true 5.7.0", nil },
		stat:     func(string) (os.FileInfo, error) { return nil, nil },
		// SSH_AUTH_SOCK is read in every session. Without SSH hosts
		// nothing else of SSH may be used.
		getenv: func(k string) string {
			if k != "SSH_AUTH_SOCK" {
				panic("getenv " + k)
			}
			return ""
		},
		checkAgent: func(string) (int, error) { panic("checkAgent without SSH hosts") },
		sshG: func(context.Context, string, ...string) (string, string, error) {
			panic("ssh -G without SSH hosts")
		},
		loadHostKeys: func([]sshagent.HostFiles, []ssh.PublicKey) ([]sshagent.HostKeys, []ssh.PublicKey, []error) {
			panic("loadHostKeys without SSH hosts")
		},
		// Without a gitlab section glab is never called.
		glabToken: func(context.Context, config.GitLab, string) (string, error) {
			panic("glab without a gitlab section")
		},
	}
	missing := func(names ...string) func(string) (string, error) {
		return func(n string) (string, error) {
			for _, m := range names {
				if m == n {
					return "", exec.ErrNotFound
				}
			}
			return "/bin/" + n, nil
		}
	}
	failing := func(cmd string) func(context.Context, string, ...string) (string, error) {
		return func(_ context.Context, name string, _ ...string) (string, error) {
			if name == cmd {
				return "some\nlast line\n", errors.New("exit 1")
			}
			return "true 5.7.0", nil
		}
	}
	podman := func(info string) func(e *env) {
		return func(e *env) {
			e.run = func(context.Context, string, ...string) (string, error) { return info, nil }
		}
	}
	tests := []struct {
		name string
		mod  func(e *env)
		o    Options
		want []string
	}{
		{"all fine", func(*env) {}, Options{}, nil},
		{"no podman", func(e *env) { e.lookPath = missing("podman") }, Options{}, []string{"podman not found"}},
		{"podman down", func(e *env) { e.run = failing("podman") }, Options{}, []string{"podman is not usable", "last line"}},
		{"no gh", func(e *env) { e.lookPath = missing("gh") }, Options{}, []string{"gh not found"}},
		{"gh logged out", func(e *env) { e.run = failing("gh") }, Options{}, []string{"gh auth login"}},
		{"no aws, no profiles", func(e *env) { e.lookPath = missing("aws") }, Options{}, nil},
		{"no ssh, no SSH hosts", func(e *env) { e.lookPath = missing("ssh") }, Options{}, nil},
		{"no glab, no gitlab section", func(e *env) { e.lookPath = missing("glab") }, Options{}, nil},
		{"no aws", func(e *env) { e.lookPath = missing("aws") }, Options{AWSProfiles: []string{"p"}}, []string{"aws not found"}},
		{"no claude, token exists", func(e *env) { e.lookPath = missing("claude") }, Options{}, nil},
		{"no claude, no token", func(e *env) {
			e.lookPath = missing("claude")
			e.stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
		}, Options{}, []string{"claude not found"}},
		{"bad CA file", func(e *env) {
			e.stat = func(p string) (os.FileInfo, error) {
				if strings.HasSuffix(p, "ca.pem") {
					return nil, os.ErrNotExist
				}
				return nil, nil
			}
		}, Options{ProxyCAFile: "/x/ca.pem"}, []string{"proxy_ca_file /x/ca.pem"}},
		{"podman 4.9", podman("true 4.9.3\n"), Options{}, nil},
		{"podman too old, open egress", podman("true 4.8.0\n"), Options{EgressOpen: true}, []string{`podman 4.9 or later, found version "4.8.0". Upgrade podman`}},
		{"podman rootful, open egress", podman("false 5.7.0\n"), Options{EgressOpen: true}, []string{"Switch to rootless podman"}},
		{"open egress", func(*env) {}, Options{EgressOpen: true}, nil},
		{"two problems, two lines", func(e *env) { e.lookPath = missing("podman", "gh") }, Options{}, []string{"podman not found", "\n", "gh not found"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := ok
			tc.mod(&e)
			if !tc.o.EgressOpen {
				tc.o.Egress = testEgress
			}
			_, _, err := preflight(t.Context(), e, tc.o, nil, nil)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}
}

// Without an egress entry the start ends. The error names the config file
// and the entry to add.
func TestPreflightNoEgressList(t *testing.T) {
	_, _, err := preflight(t.Context(), storageEnv(nil, nil, new(int)), Options{ConfigFile: "/cfg/config.json"}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), `Add "egress": ["api.anthropic.com:443"] to /cfg/config.json. With an upstream proxy, add its HOST:PORT instead`) {
		t.Errorf("err = %v", err)
	}
	// Without a config file the error points to init.
	e := storageEnv(nil, nil, new(int))
	e.stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	_, _, err = preflight(t.Context(), e, Options{ConfigFile: "/cfg/config.json"}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "there is no config file /cfg/config.json, run stillsuit init") {
		t.Errorf("err = %v", err)
	}
}

func TestParsePs(t *testing.T) {
	// The holder comes last, after the containers that join it.
	got, err := parsePs(`[
{"Names":["h1"],"Labels":{"stillsuit.session":"abc","stillsuit.role":"egress-filter"}},
{"Names":["c1"],"Labels":{"stillsuit.session":"abc","other":"x"}},
{"Names":["c2"],"Labels":null},
{"Names":["c3"],"Labels":{"other":"x"}},
{"Names":[],"Labels":{"stillsuit.session":"def"}},
{"Names":["c4"],"Labels":{"stillsuit.session":"ghi"}}]`)
	want := []labelled{{"c1", "abc"}, {"c4", "ghi"}, {"h1", "abc"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, err %v", got, err)
	}
	if got, err := parsePs("[]"); err != nil || len(got) != 0 {
		t.Errorf("empty: got %v, err %v", got, err)
	}
	if _, err := parsePs("junk"); err == nil {
		t.Error("no error for bad JSON")
	}
}

func TestRemoveOrphans(t *testing.T) {
	home := t.TempDir()
	live, err := session.New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	dead := filepath.Join(session.SessionsDir(home), "dead")
	if err := os.MkdirAll(dead, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dead, ".lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cs := []labelled{
		{"live-c", filepath.Base(live.Dir)},
		{"dead-c", "dead"},
		{"gone-c", "gone"},
		{"bad-c", "x"},
	}
	var rm []string
	removed, err := removeOrphans(home, cs, func(n string) error {
		rm = append(rm, n)
		if n == "bad-c" {
			return errors.New("rm failed")
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "rm failed") {
		t.Errorf("err = %v", err)
	}
	if want := []string{"dead-c", "gone-c"}; !reflect.DeepEqual(removed, want) {
		t.Errorf("removed %v, want %v", removed, want)
	}
	if contains(rm, "live-c") {
		t.Error("container of a live session was removed")
	}
}

func TestRootRefusedBeforeOpenLog(t *testing.T) {
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	st.geteuid = func() int { return 0 }
	code, err := run(t.Context(), t.Context(), st, Options{ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "must not run as root") || code == 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if len(r.events) != 0 {
		t.Errorf("steps ran: %v", r.events)
	}
}

func TestReleaseCalledOnceAfterFailedStart(t *testing.T) {
	r := &recorder{failAt: "ghtoken"}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	n := 0
	_, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(),
		Release: func() { n++ },
	})
	if err == nil || n != 1 {
		t.Errorf("err=%v released %d times", err, n)
	}
}

func TestSignalExitCodeAfterContainerStarted(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	r := &recorder{}
	r.home = t.TempDir()
	st := r.steps(t, newCA(t))
	st.runContainer = func(context.Context, container.Spec) (int, error) {
		cancel(&SignalError{syscall.SIGTERM})
		return 0, nil
	}
	code, _ := run(ctx, t.Context(), st, Options{ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir()})
	if code != 143 {
		t.Errorf("code = %d, want 143", code)
	}
}

func TestPreflightGitLab(t *testing.T) {
	base := env{
		lookPath: func(string) (string, error) { return "/bin/x", nil },
		run:      func(context.Context, string, ...string) (string, error) { return "true 5.7.0", nil },
		stat:     func(string) (os.FileInfo, error) { return nil, nil },
		getenv:   func(string) string { return "" },
	}
	home := t.TempDir()
	o := Options{Home: home, Egress: testEgress, GitLab: &config.GitLab{Host: "gitlab.example.test"}}

	t.Run("token", func(t *testing.T) {
		e := base
		var calls []string
		e.glabToken = func(_ context.Context, g config.GitLab, dir string) (string, error) {
			calls = append(calls, g.Loaded()+" "+dir)
			return fakeHostToken, nil
		}
		_, tok, err := preflight(t.Context(), e, o, nil, nil)
		if err != nil || tok != fakeHostToken {
			t.Fatalf("tok=%q err=%v", tok, err)
		}
		if want := []string{"gitlab.example.test " + home}; !reflect.DeepEqual(calls, want) {
			t.Errorf("glab calls %q, want %q", calls, want)
		}
	})

	// The real glab call with a fake glab in PATH.
	fakeGlab := func(t *testing.T, script string) env {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "glab"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir)
		e := base
		e.glabToken = gitlab.HostToken
		return e
	}
	tests := []struct {
		name string
		e    func(t *testing.T) env
		want []string
	}{
		{"glab missing", func(t *testing.T) env {
			t.Setenv("PATH", t.TempDir())
			e := base
			e.glabToken = gitlab.HostToken
			return e
		}, []string{"glab not found"}},
		{"empty answer", func(t *testing.T) env { return fakeGlab(t, "exit 0\n") },
			[]string{"glab has no token for gitlab.example.test", "glab auth login --hostname gitlab.example.test"}},
		{"keyring error", func(t *testing.T) env { return fakeGlab(t, "echo 'keyring locked' >&2; exit 1\n") },
			[]string{"keyring locked"}},
		{"glab error is passed on", func(t *testing.T) env {
			e := base
			e.glabToken = func(ctx context.Context, _ config.GitLab, _ string) (string, error) {
				return "", errors.New("gitlab: glab config get token timed out after 10s, a locked keyring can cause this")
			}
			return e
		}, []string{"timed out"}},
		{"with other problems", func(t *testing.T) env {
			e := fakeGlab(t, "exit 0\n")
			e.lookPath = func(n string) (string, error) {
				if n == "podman" {
					return "", exec.ErrNotFound
				}
				return "/bin/" + n, nil
			}
			return e
		}, []string{"podman not found", "\n", "glab has no token"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, tok, err := preflight(t.Context(), tc.e(t), o, nil, nil)
			if err == nil || tok != "" {
				t.Fatalf("tok=%q err=%v", tok, err)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}

	// With a context root glab is asked for the host name, and the login
	// hint names host/root.
	t.Run("context root", func(t *testing.T) {
		e := fakeGlab(t, `echo "$*" > "`+home+`/args"`+"\n")
		ro := o
		ro.GitLab = &config.GitLab{Host: "gitlab.example.test", Root: "git"}
		_, _, err := preflight(t.Context(), e, ro, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "glab has no token for gitlab.example.test, run glab auth login --hostname gitlab.example.test/git") {
			t.Errorf("got %v", err)
		}
		if b, _ := os.ReadFile(filepath.Join(home, "args")); strings.TrimSpace(string(b)) != "config get token --host gitlab.example.test" {
			t.Errorf("glab args %q", b)
		}
	})
}

func TestRevokeContextSignal(t *testing.T) {
	ctx, cancel := revokeContext()
	defer cancel()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a signal did not cancel the revoke context")
	}
}
