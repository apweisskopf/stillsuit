package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/claudedir"
	"stillsuit/internal/config"
	"stillsuit/internal/container"
	"stillsuit/internal/control"
	"stillsuit/internal/session"
	"stillsuit/internal/sshagent"
)

var testSSHHosts = []config.SSHHost{{User: "deploy", Host: "build.example.com"}}

func newHostKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// sshRecorder is a recorder whose preflight returns host keys and a host
// agent socket for testSSHHosts.
func sshRecorder(t *testing.T) *recorder {
	return &recorder{ssh: sshSetup{
		agentSocket: "/host/agent.sock",
		hostKeys:    []sshagent.HostKeys{{Host: testSSHHosts[0], Keys: []ssh.PublicKey{newHostKey(t)}}},
		revoked:     []ssh.PublicKey{newHostKey(t)},
	}}
}

func doSSHRun(t *testing.T, r *recorder, hosts []config.SSHHost) (int, error, string) {
	t.Helper()
	r.home = t.TempDir()
	var stderr bytes.Buffer
	code, err := run(t.Context(), t.Context(), r.steps(t, newCA(t)), Options{
		ConfigDir:  t.TempDir(),
		Home:       r.home,
		ProjectDir: t.TempDir(),
		SSHHosts:   hosts,
		Stderr:     &stderr,
	})
	return code, err, stderr.String()
}

func TestSSHStepsOrderAndCleanup(t *testing.T) {
	r := sshRecorder(t)
	code, err, _ := doSSHRun(t, r, testSSHHosts)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	want := []string{
		"open log", "repo check", "preflight", "container sweep", "sweep", "session", "record",
		"ghtoken", "token", "ca", "image", "egress net", "holder", "aws", "claudedir", "proxy", "sshdir", "ssh filter", "control",
		"run", "dir record", "stopping", "close control", "rm stillsuit-test-2", "close ssh filter", "close proxy", "rm holder", "close log",
	}
	if !reflect.DeepEqual(r.events, want) {
		t.Errorf("events:\n got %v\nwant %v", r.events, want)
	}

	// The host keys, the revoked keys and the socket from the preflight
	// reach the SSH steps.
	if !reflect.DeepEqual(r.sshDirHosts, r.ssh.hostKeys) || !reflect.DeepEqual(r.sshDirRevoked, r.ssh.revoked) {
		t.Errorf("ssh dir hosts: %v, revoked %v", r.sshDirHosts, r.sshDirRevoked)
	}
	c := r.filterConfig
	if !reflect.DeepEqual(c.Hosts, r.ssh.hostKeys) || !reflect.DeepEqual(c.Revoked, r.ssh.revoked) || c.AgentSocket != "/host/agent.sock" || c.Log == nil {
		t.Errorf("filter config: %+v", c)
	}

	if r.spec.SSH != container.SSHRequired {
		t.Errorf("Spec.SSH = %q, want required", r.spec.SSH)
	}
	env := r.spec.Contribution.Env
	if env[session.EnvSSHAgent] != "host.containers.internal:4000" || env[session.EnvSSHAgentPassword] != "pw" ||
		env[session.EnvGitHubProxy] != "http://x" {
		t.Errorf("merged env: %v", env)
	}
	if !hasMountAt(r.spec, sshagent.ContainerDir) {
		t.Errorf("no ssh dir mount: %v", r.spec.Contribution.Mounts)
	}
}

func TestFailingSSHStepCleansUpWhatWasSetUp(t *testing.T) {
	tests := []struct {
		failAt  string
		cleanup []string
	}{
		{"sshdir", []string{"stopping", "close proxy", "rm holder", "close log"}},
		{"ssh filter", []string{"stopping", "close proxy", "rm holder", "close log"}},
		{"run", []string{"stopping", "close control", "rm stillsuit-test-2", "close ssh filter", "close proxy", "rm holder", "close log"}},
	}
	for _, tc := range tests {
		t.Run(tc.failAt, func(t *testing.T) {
			r := sshRecorder(t)
			r.failAt = tc.failAt
			code, err, stderr := doSSHRun(t, r, testSSHHosts)
			if err == nil || !strings.Contains(err.Error(), tc.failAt) || code != 1 {
				t.Fatalf("code=%d err=%v", code, err)
			}
			i := indexOf(r.events, tc.failAt)
			if got := r.events[i+1:]; !reflect.DeepEqual(got, tc.cleanup) {
				t.Errorf("cleanup:\n got %v\nwant %v", got, tc.cleanup)
			}
			if contains(r.events, "run") && tc.failAt != "run" {
				t.Error("container started")
			}
			if _, err := os.Stat(r.session.Dir); !os.IsNotExist(err) {
				t.Error("session dir still exists")
			}
			if !strings.Contains(stderr, "log: "+r.logPath) {
				t.Errorf("stderr lacks the log path: %q", stderr)
			}
		})
	}
}

// Without SSH hosts the SSH steps still run, with an empty allowlist and
// an optional relay.
func TestSSHWithoutHosts(t *testing.T) {
	r := &recorder{ssh: sshSetup{agentSocket: "/host/agent.sock"}}
	code, err, stderr := doSSHRun(t, r, nil)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	for _, e := range []string{"sshdir", "ssh filter", "close ssh filter"} {
		if !contains(r.events, e) {
			t.Errorf("no event %q without SSH hosts: %v", e, r.events)
		}
	}
	if len(r.sshDirHosts) != 0 || len(r.filterConfig.Hosts) != 0 {
		t.Errorf("hosts: dir %v, filter %v", r.sshDirHosts, r.filterConfig.Hosts)
	}
	if r.filterConfig.AgentSocket != "/host/agent.sock" {
		t.Errorf("agent socket %q", r.filterConfig.AgentSocket)
	}
	if r.spec.SSH != container.SSHOptional {
		t.Errorf("Spec.SSH = %q, want optional", r.spec.SSH)
	}
	env := r.spec.Contribution.Env
	if env[session.EnvSSHAgent] == "" || env[session.EnvSSHAgentPassword] == "" {
		t.Errorf("merged env: %v", env)
	}
	if !hasMountAt(r.spec, sshagent.ContainerDir) {
		t.Error("no ssh dir mount without SSH hosts")
	}
	if strings.Contains(stderr, "SSH") {
		t.Errorf("stderr: %q", stderr)
	}

	// No agent socket at all is fine without SSH hosts.
	r = &recorder{}
	if code, err, _ := doSSHRun(t, r, nil); err != nil || code != 0 {
		t.Fatalf("no socket: code=%d err=%v", code, err)
	}
	if r.filterConfig.AgentSocket != "" || !contains(r.events, "ssh filter") {
		t.Errorf("no socket: config %+v, events %v", r.filterConfig, r.events)
	}
}

func TestSSHRelayExitMessage(t *testing.T) {
	r := sshRecorder(t)
	r.code = container.ExitSSHRelay
	code, err, stderr := doSSHRun(t, r, testSSHHosts)
	if code != 122 || err == nil || !strings.Contains(err.Error(), "SSH relay in the container did not start") {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if !strings.Contains(stderr, "log: "+r.logPath) {
		t.Errorf("stderr lacks the log path: %q", stderr)
	}
	if !contains(r.events, "close ssh filter") || !contains(r.events, "rm stillsuit-test-2") {
		t.Errorf("events: %v", r.events)
	}

	// Without SSH hosts the relay is optional, so 122 is just claude's
	// code.
	r = &recorder{code: container.ExitSSHRelay}
	code, err, _ = doSSHRun(t, r, nil)
	if code != 122 || err != nil {
		t.Errorf("without SSH hosts: code=%d err=%v", code, err)
	}

	// A podman error keeps its own message.
	r = sshRecorder(t)
	r.code, r.runErr = container.ExitSSHRelay, errors.New("podman failed")
	_, err, _ = doSSHRun(t, r, testSSHHosts)
	if err == nil || err.Error() != "podman failed" {
		t.Errorf("err = %v", err)
	}
}

func TestPreflightWarningIsPrinted(t *testing.T) {
	r := sshRecorder(t)
	r.ssh.warnings = []string{"the ssh-agent at /host/agent.sock holds no keys"}
	code, err, stderr := doSSHRun(t, r, testSSHHosts)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if !strings.Contains(stderr, "stillsuit: warning: the ssh-agent at /host/agent.sock holds no keys\n") {
		t.Errorf("stderr: %q", stderr)
	}
}

func TestPreflightSSH(t *testing.T) {
	key := newHostKey(t)
	hosts := []config.SSHHost{
		{User: "deploy", Host: "build.example.com"},
		{User: "git", Host: "git.example.com", Port: 2222},
	}
	// fake answers ssh -G with two user files and two global files below
	// home, like OpenSSH without a setting. It also prints hostname and
	// hostkeyalias lines that differ from the entry name. It records each
	// call.
	var fake *fakeSSHG
	sshGFor := func(home string) sshGFunc {
		return func(ctx context.Context, dir string, args ...string) (string, string, error) {
			fake.mu.Lock()
			fake.calls = append(fake.calls, sshGCall{dir, args})
			fake.mu.Unlock()
			return "user " + args[2] + "\n" +
				"hostname resolved.invalid\n" +
				"hostkeyalias alias.invalid\n" +
				"userknownhostsfile " + filepath.Join(home, ".ssh", "known_hosts") + " " + filepath.Join(home, ".ssh", "known_hosts2") + "\n" +
				"globalknownhostsfile " + filepath.Join(home, "etc", "ssh_known_hosts") + " " + filepath.Join(home, "etc", "ssh_known_hosts2") + "\n", "", nil
		}
	}
	base := func(home string) env {
		fake = &fakeSSHG{}
		return env{
			lookPath: func(string) (string, error) { return "/bin/x", nil },
			run:      func(context.Context, string, ...string) (string, error) { return "true 5.7.0", nil },
			stat:     func(string) (os.FileInfo, error) { return nil, nil },
			getenv: func(k string) string {
				if k == "SSH_AUTH_SOCK" {
					return "/host/agent.sock"
				}
				return ""
			},
			checkAgent:   func(string) (int, error) { return 1, nil },
			sshG:         sshGFor(home),
			loadHostKeys: sshagent.LoadKnownHosts,
		}
	}
	writeFile := func(t *testing.T, path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeKnownHosts := func(t *testing.T, home, data string) {
		t.Helper()
		writeFile(t, filepath.Join(home, ".ssh", "known_hosts"), data)
	}
	line := func(name string) string { return name + " " + string(ssh.MarshalAuthorizedKey(key)) }
	// loadedFor records the hosts the loader got and calls the real one.
	loadedFor := func(e *env, got *[]config.SSHHost) {
		e.loadHostKeys = func(entries []sshagent.HostFiles, known []ssh.PublicKey) ([]sshagent.HostKeys, []ssh.PublicKey, []error) {
			for _, en := range entries {
				*got = append(*got, en.Host)
			}
			return sshagent.LoadKnownHosts(entries, known)
		}
	}

	t.Run("all fine", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base(home)
		var socket string
		e.checkAgent = func(s string) (int, error) { socket = s; return 2, nil }
		got, _, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if socket != "/host/agent.sock" || got.agentSocket != "/host/agent.sock" {
			t.Errorf("socket %q, setup %q", socket, got.agentSocket)
		}
		if len(got.hostKeys) != 2 || got.hostKeys[0].Host != hosts[0] || got.hostKeys[1].Host != hosts[1] {
			t.Errorf("host keys: %+v", got.hostKeys)
		}
		if len(got.warnings) != 0 {
			t.Errorf("warnings: %v", got.warnings)
		}
		// One ssh -G per entry, in the home dir, with the user, host and port
		// of the entry.
		want := map[string]bool{
			"-G -l deploy -p 22 -- build.example.com": true,
			"-G -l git -p 2222 -- git.example.com":    true,
		}
		if len(fake.calls) != 2 {
			t.Fatalf("ssh -G calls: %v", fake.calls)
		}
		for _, c := range fake.calls {
			if c.dir != home || !want[strings.Join(c.args, " ")] {
				t.Errorf("ssh -G call in %s with %q", c.dir, c.args)
			}
		}
	})

	t.Run("no hosts", func(t *testing.T) {
		// The socket is read once, but not checked. A dead or missing
		// agent does not stop a session without SSH hosts.
		e := base(t.TempDir())
		e.checkAgent = func(string) (int, error) { panic("agent asked without SSH hosts") }
		e.sshG = func(context.Context, string, ...string) (string, string, error) { panic("ssh -G without SSH hosts") }
		got, _, err := preflight(t.Context(), e, Options{Home: t.TempDir(), Egress: testEgress}, nil, nil)
		if err != nil || got.agentSocket != "/host/agent.sock" || len(got.hostKeys) != 0 || len(got.warnings) != 0 {
			t.Errorf("setup %+v, err %v", got, err)
		}
		e.getenv = func(string) string { return "" }
		if got, _, err := preflight(t.Context(), e, Options{Home: t.TempDir(), Egress: testEgress}, nil, nil); err != nil || got.agentSocket != "" {
			t.Errorf("unset: setup %+v, err %v", got, err)
		}
	})

	t.Run("keys from a global file", func(t *testing.T) {
		home := t.TempDir()
		writeFile(t, filepath.Join(home, "etc", "ssh_known_hosts2"), line("build.example.com")+line("[git.example.com]:2222"))
		got, _, err := preflight(t.Context(), base(home), Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.hostKeys) != 2 {
			t.Errorf("host keys: %+v", got.hostKeys)
		}
	})

	t.Run("no keys in the agent", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base(home)
		e.checkAgent = func(string) (int, error) { return 0, nil }
		got, _, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.warnings) != 1 || !strings.Contains(got.warnings[0], "/host/agent.sock holds no keys") {
			t.Errorf("warnings: %v", got.warnings)
		}
	})

	t.Run("no SSH_AUTH_SOCK", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base(home)
		e.getenv = func(string) string { return "" }
		e.checkAgent = func(string) (int, error) { panic("agent asked without a socket") }
		_, _, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "SSH_AUTH_SOCK is unset or empty") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("agent does not answer", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base(home)
		e.checkAgent = func(s string) (int, error) {
			return 0, errors.New("ssh-agent at " + s + " does not answer: timeout")
		}
		_, _, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "ssh-agent at /host/agent.sock does not answer") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("one line per entry without a key", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("other.example.com"))
		_, _, err := preflight(t.Context(), base(home), Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, nil)
		if err == nil {
			t.Fatal("no error")
		}
		lines := strings.Split(err.Error(), "\n")
		if len(lines) != 2 || !strings.Contains(lines[0], "deploy@build.example.com") ||
			!strings.Contains(lines[1], "git@git.example.com:2222") {
			t.Errorf("lines: %q", lines)
		}
		// The line names every file of the entry and marks the missing ones.
		files := filepath.Join(home, ".ssh", "known_hosts") + ", " + filepath.Join(home, ".ssh", "known_hosts2") + " (missing), " +
			filepath.Join(home, "etc", "ssh_known_hosts") + " (missing), " + filepath.Join(home, "etc", "ssh_known_hosts2") + " (missing)"
		if !strings.Contains(lines[0], "no usable host key or CA key in "+files+". Connect once") {
			t.Errorf("line: %q", lines[0])
		}
	})

	t.Run("CA keys and revoked keys", func(t *testing.T) {
		home := t.TempDir()
		ca, revoked := newHostKey(t), newHostKey(t)
		writeKnownHosts(t, home, "@cert-authority *.example.com,[*.example.com]:* "+string(ssh.MarshalAuthorizedKey(ca))+
			"@revoked * "+string(ssh.MarshalAuthorizedKey(revoked)))
		got, _, err := preflight(t.Context(), base(home), Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.hostKeys) != 2 || len(got.hostKeys[1].Keys) != 0 || !reflect.DeepEqual(got.hostKeys[1].CAKeys, []ssh.PublicKey{ca}) {
			t.Errorf("host keys: %+v", got.hostKeys)
		}
		if !reflect.DeepEqual(got.revoked, []ssh.PublicKey{revoked}) {
			t.Errorf("revoked: %v", got.revoked)
		}
	})

	t.Run("missing known_hosts and no agent", func(t *testing.T) {
		home := t.TempDir()
		e := base(home)
		e.getenv = func(string) string { return "" }
		_, _, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, nil)
		if err == nil {
			t.Fatal("no error")
		}
		if lines := strings.Split(err.Error(), "\n"); len(lines) != 3 {
			t.Errorf("want one line for the agent and one per entry: %q", lines)
		}
	})

	t.Run("no ssh", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base(home)
		e.lookPath = func(n string) (string, error) {
			if n == "ssh" {
				return "", exec.ErrNotFound
			}
			return "/bin/" + n, nil
		}
		e.sshG = func(context.Context, string, ...string) (string, string, error) { panic("ssh -G without ssh") }
		e.loadHostKeys = func([]sshagent.HostFiles, []ssh.PublicKey) ([]sshagent.HostKeys, []ssh.PublicKey, []error) {
			panic("loadHostKeys without files")
		}
		_, _, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, nil)
		if err == nil || err.Error() != "ssh not found in PATH, it is needed to find the known_hosts files of the SSH hosts" {
			t.Errorf("want one line for all entries: %v", err)
		}
	})

	t.Run("ssh -G fails for one entry", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base(home)
		ok := e.sshG
		e.sshG = func(ctx context.Context, dir string, args ...string) (string, string, error) {
			if args[2] == "git" {
				return "", "some\nbad config line\n", errors.New("exit status 255")
			}
			return ok(ctx, dir, args...)
		}
		var loaded []config.SSHHost
		loadedFor(&e, &loaded)
		_, _, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, nil)
		want := "ssh host git@git.example.com:2222: ssh -G failed: bad config line"
		if err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
		if !reflect.DeepEqual(loaded, hosts[:1]) {
			t.Errorf("loaded %v", loaded)
		}
	})

	t.Run("both values none", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base(home)
		ok := e.sshG
		e.sshG = func(ctx context.Context, dir string, args ...string) (string, string, error) {
			if args[2] == "deploy" {
				return "userknownhostsfile none\nglobalknownhostsfile none\n", "", nil
			}
			return ok(ctx, dir, args...)
		}
		var loaded []config.SSHHost
		loadedFor(&e, &loaded)
		_, _, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, nil)
		want := "ssh host deploy@build.example.com: no known_hosts file is set, UserKnownHostsFile and GlobalKnownHostsFile are none"
		if err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
		if !reflect.DeepEqual(loaded, hosts[1:]) {
			t.Errorf("loaded %v", loaded)
		}
	})

	t.Run("path inside a writable dir", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		project := t.TempDir()
		added := filepath.Join(home, "etc")
		e := base(home)
		e.loadHostKeys = func([]sshagent.HostFiles, []ssh.PublicKey) ([]sshagent.HostKeys, []ssh.PublicKey, []error) {
			panic("loadHostKeys with a writable path")
		}
		_, _, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, []string{project, added})
		if err == nil {
			t.Fatal("no error")
		}
		// One line per entry and path, no line about a missing key.
		lines := strings.Split(err.Error(), "\n")
		if len(lines) != 4 {
			t.Fatalf("lines: %q", lines)
		}
		for _, l := range lines {
			if !strings.Contains(l, "lies inside "+added+", which the container can write") {
				t.Errorf("line: %q", l)
			}
		}
	})

	t.Run("path inside the Claude project dir", func(t *testing.T) {
		home := t.TempDir()
		project := t.TempDir()
		// The dir does not exist yet, stillsuit creates it later for the
		// mount.
		claudeProj := filepath.Join(home, ".claude", "projects", claudedir.ProjectDirName(project))
		kh := filepath.Join(claudeProj, "known_hosts")
		e := base(home)
		e.sshG = func(_ context.Context, _ string, args ...string) (string, string, error) {
			return "user " + args[2] + "\nuserknownhostsfile " + kh + "\nglobalknownhostsfile none\n", "", nil
		}
		e.loadHostKeys = func([]sshagent.HostFiles, []ssh.PublicKey) ([]sshagent.HostKeys, []ssh.PublicKey, []error) {
			panic("loadHostKeys with a writable path")
		}
		_, _, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts, Egress: testEgress}, nil, []string{project, claudeProj})
		if err == nil {
			t.Fatal("no error")
		}
		lines := strings.Split(err.Error(), "\n")
		if len(lines) != 2 {
			t.Fatalf("lines: %q", lines)
		}
		for _, l := range lines {
			if !strings.Contains(l, "known_hosts path "+kh+" lies inside "+claudeProj+", which the container can write") {
				t.Errorf("line: %q", l)
			}
		}
	})

	// add ssh runs the same checks with the agent socket of the start.
	reason := func(t *testing.T, err error) string {
		t.Helper()
		var ce *sshagent.CheckError
		if !errors.As(err, &ce) {
			t.Fatalf("err = %v, want a CheckError", err)
		}
		return ce.Reason
	}

	t.Run("add: same checks", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base(home)
		var socket string
		e.checkAgent = func(s string) (int, error) { socket = s; return 0, nil }
		got, err := sshAddCheck(e, home, "/start/agent.sock", nil)(t.Context(), hosts[1:], nil)
		if err != nil {
			t.Fatal(err)
		}
		if socket != "/start/agent.sock" {
			t.Errorf("socket %q", socket)
		}
		if len(got.Hosts) != 1 || got.Hosts[0].Host != hosts[1] || len(got.Hosts[0].Keys) != 1 {
			t.Errorf("hosts: %+v", got.Hosts)
		}
		if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "holds no keys") {
			t.Errorf("warnings: %v", got.Warnings)
		}
		if len(fake.calls) != 1 || fake.calls[0].dir != home {
			t.Errorf("ssh -G calls: %v", fake.calls)
		}
	})

	t.Run("add: agent unset at start", func(t *testing.T) {
		home := t.TempDir()
		e := base(home)
		e.checkAgent = func(string) (int, error) { panic("agent asked without a socket") }
		e.sshG = func(context.Context, string, ...string) (string, string, error) { panic("ssh -G without a socket") }
		_, err := sshAddCheck(e, home, "", nil)(t.Context(), hosts, nil)
		if reason(t, err) != "no-agent" || !strings.Contains(err.Error(), "SSH_AUTH_SOCK was unset or empty when the session started") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("add: agent does not answer", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base(home)
		e.checkAgent = func(string) (int, error) { return 0, errors.New("ssh-agent at /start/agent.sock does not answer") }
		_, err := sshAddCheck(e, home, "/start/agent.sock", nil)(t.Context(), hosts, nil)
		if reason(t, err) != "agent" || err.Error() != "ssh-agent at /start/agent.sock does not answer" {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("add: path inside a writable dir", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com"))
		_, err := sshAddCheck(base(home), home, "/start/agent.sock", []string{filepath.Join(home, ".ssh")})(t.Context(), hosts[:1], nil)
		if reason(t, err) != "known-hosts" || !strings.Contains(err.Error(), "which the container can write") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("add: a key revoked before is no usable key", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com"))
		_, err := sshAddCheck(base(home), home, "/start/agent.sock", nil)(t.Context(), hosts[:1], []ssh.PublicKey{key})
		if reason(t, err) != "no-usable-key" || !strings.HasPrefix(err.Error(), "ssh host deploy@build.example.com: no usable host key or CA key in ") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("add: cancelled", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com"))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := sshAddCheck(base(home), home, "/start/agent.sock", nil)(ctx, hosts[:1], nil)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v", err)
		}
	})
}

// The session registers the ssh kind with the start entries, the agent
// socket and the writable dirs of the start.
func TestSSHKindRegistered(t *testing.T) {
	r := sshRecorder(t)
	var items []byte
	var listErr error
	st := r.steps(t, newCA(t))
	st.runContainer = func(context.Context, container.Spec) (int, error) {
		k, ok := r.controlConfig.Kinds.Get(control.KindSSH)
		if !ok {
			return 1, errors.New("no ssh kind")
		}
		items, listErr = k.List()
		return 0, nil
	}
	r.home = t.TempDir()
	code, err := run(t.Context(), t.Context(), st, Options{
		ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir(), SSHHosts: testSSHHosts[:1],
	})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if listErr != nil || string(items) != `[{"entry":"`+testSSHHosts[0].String()+`","source":"config","keys":1,"cas":0}]` {
		t.Errorf("items %s, err %v", items, listErr)
	}
	if r.sshCheckSocket != "/host/agent.sock" || !reflect.DeepEqual(r.sshCheckWritable, r.writable) || len(r.writable) == 0 {
		t.Errorf("check got socket %q, writable %v, want %v", r.sshCheckSocket, r.sshCheckWritable, r.writable)
	}
}

func hasMountAt(spec container.Spec, path string) bool {
	for _, m := range spec.Contribution.Mounts {
		if m.Container == path {
			return true
		}
	}
	return false
}
