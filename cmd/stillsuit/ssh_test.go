package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/session"
	"stillsuit/internal/sshagent"
)

// sshSession is a live session with the real ssh kind. Its checks are
// fake: an entry gets one key, or the check fails with checkErr.
type sshSession struct {
	log      *syncBuffer
	checkErr error
	updates  int
}

func (h *harness) startSSHSession(start ...string) *sshSession {
	h.t.Helper()
	t := h.t
	s, err := session.New(t.TempDir(), h.home, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	id := filepath.Base(s.Dir)
	if err := control.WriteRecord(s.Dir, control.Record{ID: id, Project: t.TempDir(), Started: time.Now(), Version: testVersion}); err != nil {
		t.Fatal(err)
	}
	ss := &sshSession{log: &syncBuffer{}}
	var hosts []sshagent.HostKeys
	for _, e := range start {
		h, err := config.ParseSSHHost(e)
		if err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, sshagent.HostKeys{Host: h, Keys: []ssh.PublicKey{testKey(t)}})
	}
	k := sshagent.NewKind(sshagent.KindConfig{
		Hosts:      hosts,
		Update:     func([]sshagent.HostKeys, []ssh.PublicKey) error { ss.updates++; return nil },
		KnownHosts: filepath.Join(t.TempDir(), "known_hosts"),
		Check: func(_ context.Context, hs []config.SSHHost, _ []ssh.PublicKey) (sshagent.Checked, error) {
			if ss.checkErr != nil {
				return sshagent.Checked{}, ss.checkErr
			}
			var c sshagent.Checked
			for range hs {
				c.Hosts = append(c.Hosts, sshagent.HostKeys{Keys: []ssh.PublicKey{testKey(t)}})
			}
			c.Warnings = []string{"the ssh-agent at /a.sock holds no keys"}
			return c, nil
		},
		Log: ss.log,
	})
	reg := control.NewRegistry()
	if err := reg.Register(control.KindSSH, k); err != nil {
		t.Fatal(err)
	}
	srv, err := control.Start(control.Config{Dir: s.Dir, Version: testVersion, Kinds: reg, Log: ss.log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return ss
}

func testKey(t *testing.T) ssh.PublicKey {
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

func TestSSHCmdAddListRemove(t *testing.T) {
	h := newHarness(t)
	ss := h.startSSHSession("deploy@build.example.com")

	if code := h.run("", "add", "ssh", "git@git.example.com:2222", "deploy@BUILD.example.com"); code != 0 {
		t.Fatalf("add: code %d, stderr %q", code, h.errb.String())
	}
	for _, l := range []string{
		"stillsuit: warning: the ssh-agent at /a.sock holds no keys\n",
		"ssh deploy@BUILD.example.com is already allowed\n",
		"Added ssh git@git.example.com:2222 keys=1 cas=0\n",
	} {
		if !strings.Contains(h.errb.String(), l) {
			t.Errorf("stderr has no %q: %q", l, h.errb.String())
		}
	}
	if h.out.Len() != 0 {
		t.Errorf("stdout: %q", h.out.String())
	}

	if code := h.run("", "list", "ssh"); code != 0 {
		t.Fatalf("list: code %d, stderr %q", code, h.errb.String())
	}
	want := "ssh\n" +
		"  deploy@build.example.com  config  keys=1 cas=0\n" +
		"  git@git.example.com:2222  added   keys=1 cas=0\n"
	if h.out.String() != want {
		t.Errorf("list:\n%s\nwant:\n%s", h.out.String(), want)
	}

	if code := h.run("", "remove", "ssh", "deploy@build.example.com"); code != 0 {
		t.Fatalf("remove: code %d, stderr %q", code, h.errb.String())
	}
	if !strings.HasSuffix(h.errb.String(), "\nRemoved ssh deploy@build.example.com\n") {
		t.Errorf("stderr: %q", h.errb.String())
	}
	if ss.updates != 2 {
		t.Errorf("updates %d", ss.updates)
	}
	if code := h.run("", "remove", "ssh", "deploy@build.example.com"); code != 2 {
		t.Errorf("remove again: code %d, stderr %q", code, h.errb.String())
	}
}

func TestSSHCmdErrors(t *testing.T) {
	h := newHarness(t)
	ss := h.startSSHSession()

	// Without a terminal the message names the argument to give.
	if code := h.run("", "add", "ssh"); code != 2 || !strings.Contains(h.errb.String(), "give USER@HOST or USER@HOST:PORT") {
		t.Errorf("no entry: code %d, stderr %q", code, h.errb.String())
	}
	if code := h.run("", "add", "ssh", "deploy@bad_host"); code != 2 || !strings.Contains(h.errb.String(), `ssh entry "deploy@bad_host"`) {
		t.Errorf("bad entry: code %d, stderr %q", code, h.errb.String())
	}
	if code := h.run("", "remove", "ssh", "deploy@build.example.com"); code != 2 {
		t.Errorf("remove unknown: code %d, stderr %q", code, h.errb.String())
	}

	ss.checkErr = &sshagent.CheckError{Reason: "no-agent", Err: errors.New("SSH_AUTH_SOCK was unset or empty when the session started")}
	if code := h.run("", "add", "ssh", "deploy@build.example.com"); code != 1 || !strings.Contains(h.errb.String(), "stillsuit: SSH_AUTH_SOCK was unset") {
		t.Errorf("failed check: code %d, stderr %q", code, h.errb.String())
	}
	if !strings.Contains(ss.log.String(), "control: fail add ssh deploy@build.example.com reason=no-agent\n") {
		t.Errorf("log: %q", ss.log.String())
	}
	if code := h.run("", "list", "ssh"); code != 0 || h.out.String() != "ssh\n  none\n" {
		t.Errorf("list: code %d, stdout %q", code, h.out.String())
	}
	if ss.updates != 0 {
		t.Errorf("updates %d", ss.updates)
	}
}

func TestSSHCmdPrompts(t *testing.T) {
	h := newHarness(t)
	h.startSSHSession("deploy@build.example.com", "git@build.example.com")
	h.env.Interactive = true

	if code := h.run("web@web.example.com\n", "add", "ssh"); code != 0 {
		t.Fatalf("add: code %d, stderr %q", code, h.errb.String())
	}
	if !strings.Contains(h.errb.String(), "SSH entry (USER@HOST or USER@HOST:PORT): ") ||
		!strings.Contains(h.errb.String(), "Added ssh web@web.example.com keys=1 cas=0\n") {
		t.Errorf("stderr: %q", h.errb.String())
	}

	// The remove menu shows the entries in list order.
	h.script(pickItem(1))
	if code := h.run("", "remove", "ssh"); code != 0 {
		t.Fatalf("remove: code %d, stderr %q", code, h.errb.String())
	}
	h.wantMenu(0, "Remove what?", "deploy@build.example.com", "git@build.example.com", "web@web.example.com")
	if !strings.Contains(h.errb.String(), "Removed ssh git@build.example.com\n") {
		t.Errorf("stderr: %q", h.errb.String())
	}
}
