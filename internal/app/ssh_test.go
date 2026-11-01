package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/config"
	"stillsuit/internal/container"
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
		"open log", "preflight", "container sweep", "sweep", "session",
		"ghtoken", "token", "ca", "image", "aws", "claudedir", "proxy", "sshdir", "ssh filter",
		"run", "rm stillsuit-test", "close ssh filter", "close proxy", "close log",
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

	if !r.spec.SSH {
		t.Error("Spec.SSH is not set")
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
		{"sshdir", []string{"close proxy", "close log"}},
		{"ssh filter", []string{"close proxy", "close log"}},
		{"run", []string{"rm stillsuit-test", "close ssh filter", "close proxy", "close log"}},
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
			if !strings.Contains(stderr, "log: /fake/log") {
				t.Errorf("stderr lacks the log path: %q", stderr)
			}
		})
	}
}

func TestNoSSHWithoutHosts(t *testing.T) {
	r := sshRecorder(t)
	// Even with a preflight result, no host means no SSH step.
	code, err, stderr := doSSHRun(t, r, nil)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
	for _, e := range []string{"sshdir", "ssh filter", "close ssh filter"} {
		if contains(r.events, e) {
			t.Errorf("event %q without SSH hosts: %v", e, r.events)
		}
	}
	if r.spec.SSH {
		t.Error("Spec.SSH is set without SSH hosts")
	}
	for k := range r.spec.Contribution.Env {
		if strings.Contains(k, "SSH") {
			t.Errorf("env %s without SSH hosts", k)
		}
	}
	if hasMountAt(r.spec, sshagent.ContainerDir) {
		t.Error("ssh dir mount without SSH hosts")
	}
	if strings.Contains(stderr, "SSH") {
		t.Errorf("stderr: %q", stderr)
	}
}

func TestSSHRelayExitMessage(t *testing.T) {
	r := sshRecorder(t)
	r.code = container.ExitSSHRelay
	code, err, stderr := doSSHRun(t, r, testSSHHosts)
	if code != 122 || err == nil || !strings.Contains(err.Error(), "SSH relay in the container did not start") {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if !strings.Contains(stderr, "log: /fake/log") {
		t.Errorf("stderr lacks the log path: %q", stderr)
	}
	if !contains(r.events, "close ssh filter") || !contains(r.events, "rm stillsuit-test") {
		t.Errorf("events: %v", r.events)
	}

	// Without SSH hosts, 122 is just claude's code.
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
	base := func() env {
		return env{
			lookPath: func(string) (string, error) { return "/bin/x", nil },
			run:      func(context.Context, string, ...string) (string, error) { return "", nil },
			stat:     func(string) (os.FileInfo, error) { return nil, nil },
			getenv: func(k string) string {
				if k == "SSH_AUTH_SOCK" {
					return "/host/agent.sock"
				}
				return ""
			},
			checkAgent:   func(string) (int, error) { return 1, nil },
			loadHostKeys: sshagent.LoadHostKeys,
		}
	}
	writeKnownHosts := func(t *testing.T, home, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	line := func(name string) string { return name + " " + string(ssh.MarshalAuthorizedKey(key)) }

	t.Run("all fine", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base()
		var socket string
		e.checkAgent = func(s string) (int, error) { socket = s; return 2, nil }
		got, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts})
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
	})

	t.Run("no keys in the agent", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base()
		e.checkAgent = func(string) (int, error) { return 0, nil }
		got, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts})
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
		e := base()
		e.getenv = func(string) string { return "" }
		e.checkAgent = func(string) (int, error) { panic("agent asked without a socket") }
		_, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts})
		if err == nil || !strings.Contains(err.Error(), "SSH_AUTH_SOCK is unset or empty") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("agent does not answer", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("build.example.com")+line("[git.example.com]:2222"))
		e := base()
		e.checkAgent = func(s string) (int, error) {
			return 0, errors.New("ssh-agent at " + s + " does not answer: timeout")
		}
		_, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts})
		if err == nil || !strings.Contains(err.Error(), "ssh-agent at /host/agent.sock does not answer") {
			t.Errorf("err = %v", err)
		}
	})

	t.Run("one line per entry without a key", func(t *testing.T) {
		home := t.TempDir()
		writeKnownHosts(t, home, line("other.example.com"))
		_, err := preflight(t.Context(), base(), Options{Home: home, SSHHosts: hosts})
		if err == nil {
			t.Fatal("no error")
		}
		lines := strings.Split(err.Error(), "\n")
		if len(lines) != 2 || !strings.Contains(lines[0], "deploy@build.example.com") ||
			!strings.Contains(lines[1], "git@git.example.com:2222") {
			t.Errorf("lines: %q", lines)
		}
		if !strings.Contains(err.Error(), filepath.Join(home, ".ssh", "known_hosts")) {
			t.Errorf("err does not name the file: %v", err)
		}
		if !strings.Contains(lines[0], "no usable host key or CA key") {
			t.Errorf("err does not name CA keys: %v", err)
		}
	})

	t.Run("CA keys and revoked keys", func(t *testing.T) {
		home := t.TempDir()
		ca, revoked := newHostKey(t), newHostKey(t)
		writeKnownHosts(t, home, "@cert-authority *.example.com,[*.example.com]:* "+string(ssh.MarshalAuthorizedKey(ca))+
			"@revoked * "+string(ssh.MarshalAuthorizedKey(revoked)))
		got, err := preflight(t.Context(), base(), Options{Home: home, SSHHosts: hosts})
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
		e := base()
		e.getenv = func(string) string { return "" }
		_, err := preflight(t.Context(), e, Options{Home: home, SSHHosts: hosts})
		if err == nil {
			t.Fatal("no error")
		}
		if lines := strings.Split(err.Error(), "\n"); len(lines) != 3 {
			t.Errorf("want one line for the agent and one per entry: %q", lines)
		}
	})
}

func hasMountAt(spec container.Spec, path string) bool {
	for _, m := range spec.Contribution.Mounts {
		if m.Container == path {
			return true
		}
	}
	return false
}
