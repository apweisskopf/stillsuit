package sshagent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"stillsuit/internal/config"
	"stillsuit/internal/session"
	"stillsuit/internal/sshagent/rules"
)

// recAgent is a fake host agent. It records every call that reaches it.
type recAgent struct {
	agent.ExtendedAgent
	// bindOK makes the agent accept session-bind.
	bindOK bool

	mu    sync.Mutex
	calls []string
}

func (a *recAgent) rec(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, name)
}

func (a *recAgent) got() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.calls...)
}

func (a *recAgent) List() ([]*agent.Key, error) { a.rec("list"); return a.ExtendedAgent.List() }
func (a *recAgent) Sign(k ssh.PublicKey, d []byte) (*ssh.Signature, error) {
	a.rec("sign")
	return a.ExtendedAgent.Sign(k, d)
}
func (a *recAgent) SignWithFlags(k ssh.PublicKey, d []byte, f agent.SignatureFlags) (*ssh.Signature, error) {
	a.rec("sign")
	return a.ExtendedAgent.SignWithFlags(k, d, f)
}
func (a *recAgent) Add(k agent.AddedKey) error   { a.rec("add"); return a.ExtendedAgent.Add(k) }
func (a *recAgent) Remove(k ssh.PublicKey) error { a.rec("remove"); return a.ExtendedAgent.Remove(k) }
func (a *recAgent) RemoveAll() error             { a.rec("remove-all"); return a.ExtendedAgent.RemoveAll() }
func (a *recAgent) Lock(p []byte) error          { a.rec("lock"); return a.ExtendedAgent.Lock(p) }
func (a *recAgent) Unlock(p []byte) error        { a.rec("unlock"); return a.ExtendedAgent.Unlock(p) }
func (a *recAgent) Signers() ([]ssh.Signer, error) {
	a.rec("signers")
	return a.ExtendedAgent.Signers()
}
func (a *recAgent) Extension(t string, c []byte) ([]byte, error) {
	a.rec("extension " + t)
	if t == "session-bind@openssh.com" && a.bindOK {
		return nil, nil
	}
	return nil, agent.ErrExtensionUnsupported
}

// sockDir returns a short temp dir, so unix socket paths stay under the
// length limit.
func sockDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// serveUnix serves handle for each connection on a new unix socket and
// returns its path.
func serveUnix(t *testing.T, handle func(net.Conn)) string {
	t.Helper()
	path := filepath.Join(sockDir(t), "agent.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				handle(c)
			}()
		}
	}()
	return path
}

// fakeAgent starts a recording host agent with one user key.
func fakeAgent(t *testing.T) (*recAgent, string, ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	kr := agent.NewKeyring()
	if err := kr.Add(agent.AddedKey{PrivateKey: priv, Comment: "user key"}); err != nil {
		t.Fatal(err)
	}
	ra := &recAgent{ExtendedAgent: kr.(agent.ExtendedAgent)}
	path := serveUnix(t, func(c net.Conn) { agent.ServeAgent(ra, c) })
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return ra, path, signer.PublicKey()
}

// syncBuf is a log that tests read while the filter writes.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// waitLog waits until the log has a line that contains want.
func waitLog(t *testing.T, log *syncBuf, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(log.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("log has no %q:\n%s", want, log.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func newHostSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func entry(t *testing.T, s string) config.SSHHost {
	t.Helper()
	h, err := config.ParseSSHHost(s)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func startFilter(t *testing.T, cfg Config) (*Filter, *syncBuf) {
	t.Helper()
	log := &syncBuf{}
	cfg.Log = log
	f, err := Start(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f, log
}

// dial connects to the filter and sends the password line.
func dial(t *testing.T, f *Filter) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", f.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if _, err := io.WriteString(c, f.password+"\n"); err != nil {
		t.Fatal(err)
	}
	return c
}

// wire builds SSH wire data from strings, []byte and bools.
func wire(parts ...any) []byte {
	var b []byte
	for _, p := range parts {
		switch v := p.(type) {
		case byte:
			b = append(b, v)
		case bool:
			if v {
				b = append(b, 1)
			} else {
				b = append(b, 0)
			}
		case string:
			b = binary.BigEndian.AppendUint32(b, uint32(len(v)))
			b = append(b, v...)
		case []byte:
			b = binary.BigEndian.AppendUint32(b, uint32(len(v)))
			b = append(b, v...)
		default:
			panic("wire: bad part")
		}
	}
	return b
}

// bindContents is the session-bind payload after the extension name.
func bindContents(t *testing.T, host ssh.Signer, sid []byte, fwd bool) []byte {
	t.Helper()
	sig, err := host.Sign(rand.Reader, sid)
	if err != nil {
		t.Fatal(err)
	}
	return wire(host.PublicKey().Marshal(), sid, ssh.Marshal(sig), fwd)
}

// userauth is the data a client signs for a publickey login.
func userauth(sid []byte, user string, key ssh.PublicKey) []byte {
	return wire(sid, byte(50), user, "ssh-connection", "publickey", true, key.Type(), key.Marshal())
}

func TestSignFlow(t *testing.T) {
	ra, sock, userKey := fakeAgent(t)
	host := newHostSigner(t)
	f, log := startFilter(t, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}}},
		AgentSocket: sock,
	})
	c := agent.NewClient(dial(t, f)).(agent.ExtendedAgent)

	keys, err := c.List()
	if err != nil || len(keys) != 1 || !bytes.Equal(keys[0].Blob, userKey.Marshal()) {
		t.Fatalf("list: %v %v", keys, err)
	}

	sid := bytes.Repeat([]byte{7}, 32)
	data := userauth(sid, "deploy", userKey)
	if _, err := c.SignWithFlags(userKey, data, 0); err == nil {
		t.Error("sign without a bind was allowed")
	}

	// The host agent refuses the bind. The client still gets success.
	if _, err := c.Extension("session-bind@openssh.com", bindContents(t, host, sid, false)); err != nil {
		t.Fatalf("bind: %v", err)
	}
	sig, err := c.SignWithFlags(userKey, data, 0)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if err := userKey.Verify(data, sig); err != nil {
		t.Errorf("signature: %v", err)
	}
	if _, err := c.SignWithFlags(userKey, userauth(sid, "root", userKey), 0); err == nil {
		t.Error("sign for root was allowed")
	}

	want := []string{"list", "extension session-bind@openssh.com", "sign"}
	if got := ra.got(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("host agent calls %q, want %q", got, want)
	}

	hostFP := ssh.FingerprintSHA256(host.PublicKey())
	userFP := ssh.FingerprintSHA256(userKey)
	waitLog(t, log, "reason=user-not-allowed")
	wantLog := strings.Join([]string{
		"sshagent: host build.example.com keys=1 cas=0",
		"sshagent: allow list",
		"sshagent: deny sign key=" + userFP + " reason=no-bind",
		"sshagent: allow bind build.example.com fwd=no key=" + hostFP,
		"sshagent: agent-bind-fail build.example.com",
		"sshagent: allow sign deploy@build.example.com key=" + userFP,
		"sshagent: deny sign root@build.example.com key=" + userFP + " reason=user-not-allowed",
	}, "\n") + "\n"
	if got := log.String(); got != wantLog {
		t.Errorf("log:\n%s\nwant:\n%s", got, wantLog)
	}
	if strings.Contains(log.String(), f.password) {
		t.Error("password in the log")
	}
}

func TestBindAcceptedByHostAgent(t *testing.T) {
	ra, sock, _ := fakeAgent(t)
	ra.bindOK = true
	host := newHostSigner(t)
	f, log := startFilter(t, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}}},
		AgentSocket: sock,
	})
	c := agent.NewClient(dial(t, f)).(agent.ExtendedAgent)
	sid := bytes.Repeat([]byte{1}, 32)
	if _, err := c.Extension("session-bind@openssh.com", bindContents(t, host, sid, true)); err != nil {
		t.Fatalf("bind: %v", err)
	}
	// An equal forwarding bind is accepted but not passed on.
	if _, err := c.Extension("session-bind@openssh.com", bindContents(t, host, sid, true)); err != nil {
		t.Fatalf("second bind: %v", err)
	}
	// The reply of the host agent was read, so the next request gets its
	// own reply.
	if _, err := c.List(); err != nil {
		t.Fatal(err)
	}
	if got := ra.got(); strings.Join(got, ",") != "extension session-bind@openssh.com,list" {
		t.Errorf("host agent calls %q", got)
	}
	waitLog(t, log, "allow list")
	if strings.Contains(log.String(), "agent-bind-fail") {
		t.Errorf("agent-bind-fail for an accepted bind:\n%s", log)
	}
}

func TestDeniedNeverReachHostAgent(t *testing.T) {
	ra, sock, userKey := fakeAgent(t)
	host := newHostSigner(t)
	other := newHostSigner(t)
	f, log := startFilter(t, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}}},
		AgentSocket: sock,
	})
	c := agent.NewClient(dial(t, f)).(agent.ExtendedAgent)

	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	if err := c.Add(agent.AddedKey{PrivateKey: priv}); err == nil {
		t.Error("add was allowed")
	}
	if err := c.Remove(userKey); err == nil {
		t.Error("remove was allowed")
	}
	if err := c.RemoveAll(); err == nil {
		t.Error("remove all was allowed")
	}
	if err := c.Lock([]byte("x")); err == nil {
		t.Error("lock was allowed")
	}
	if err := c.Unlock([]byte("x")); err == nil {
		t.Error("unlock was allowed")
	}
	if _, err := c.Extension("query", nil); err == nil {
		t.Error("query extension was allowed")
	}
	// A bind for a host that is not allowed.
	sid := bytes.Repeat([]byte{2}, 32)
	if _, err := c.Extension("session-bind@openssh.com", bindContents(t, other, sid, false)); err == nil {
		t.Error("bind for an unknown host was accepted")
	}
	// Sign data that is not a login, after a valid bind.
	if _, err := c.Extension("session-bind@openssh.com", bindContents(t, host, sid, false)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SignWithFlags(userKey, []byte("commit"), 0); err == nil {
		t.Error("sign of other data was allowed")
	}

	if got := ra.got(); strings.Join(got, ",") != "extension session-bind@openssh.com" {
		t.Errorf("host agent calls %q, want only the allowed bind", got)
	}
	waitLog(t, log, "reason=not-userauth")
	for _, w := range []string{
		"deny add-identity reason=message",
		"deny remove-identity reason=message",
		"deny remove-all reason=message",
		"deny lock reason=message",
		"deny unlock reason=message",
		"deny extension reason=message",
		"deny bind key=" + ssh.FingerprintSHA256(other.PublicKey()) + " reason=host-unknown",
		"deny sign build.example.com key=" + ssh.FingerprintSHA256(userKey) + " reason=not-userauth",
	} {
		if !strings.Contains(log.String(), "sshagent: "+w+"\n") {
			t.Errorf("log has no %q:\n%s", w, log)
		}
	}
}

func TestLogQuotesUser(t *testing.T) {
	_, sock, userKey := fakeAgent(t)
	host := newHostSigner(t)
	f, log := startFilter(t, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}}},
		AgentSocket: sock,
	})
	c := agent.NewClient(dial(t, f)).(agent.ExtendedAgent)
	sid := bytes.Repeat([]byte{3}, 32)
	if _, err := c.Extension("session-bind@openssh.com", bindContents(t, host, sid, false)); err != nil {
		t.Fatal(err)
	}
	c.SignWithFlags(userKey, userauth(sid, "a b\n\"x", userKey), 0)
	waitLog(t, log, "reason=user-not-allowed")
	if !strings.Contains(log.String(), `deny sign "a\x20b\x0a\x22x"@build.example.com key=`) {
		t.Errorf("log:\n%s", log)
	}
	// One line per request, the newline in the name does not split it.
	for _, l := range strings.Split(strings.TrimSpace(log.String()), "\n") {
		if !strings.HasPrefix(l, "sshagent: ") {
			t.Errorf("line without prefix: %q", l)
		}
	}
}

func TestPassword(t *testing.T) {
	var mu sync.Mutex
	agentConns := 0
	sock := serveUnix(t, func(c net.Conn) {
		mu.Lock()
		agentConns++
		mu.Unlock()
		io.Copy(io.Discard, c)
	})
	host := newHostSigner(t)
	f, log := startFilter(t, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}}},
		AgentSocket: sock,
		authTimeout: 200 * time.Millisecond,
	})

	upper := strings.ToUpper(f.password)
	if upper == f.password {
		upper = strings.Repeat("0", 64)
	}
	for name, send := range map[string]string{
		"wrong":      strings.Repeat("0", 63) + "1\n",
		"uppercase":  upper + "\n",
		"no newline": f.password + "x",
		"short":      f.password[:10] + "\n",
		"empty":      "",
		"agent msg":  "\x00\x00\x00\x01\x0b",
	} {
		t.Run(name, func(t *testing.T) {
			before := strings.Count(log.String(), "auth-fail")
			c, err := net.Dial("tcp", f.ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			io.WriteString(c, send)
			// The filter closes the connection without a word.
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			b, err := io.ReadAll(c)
			if len(b) != 0 || err != nil {
				t.Errorf("read %q, %v, want EOF", b, err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for strings.Count(log.String(), "sshagent: auth-fail\n") <= before {
				if time.Now().After(deadline) {
					t.Fatalf("no auth-fail line:\n%s", log)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
	mu.Lock()
	defer mu.Unlock()
	if agentConns != 0 {
		t.Errorf("%d host agent connections without a password", agentConns)
	}
}

func TestPasswordTimeout(t *testing.T) {
	_, sock, _ := fakeAgent(t)
	f, log := startFilter(t, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{newHostSigner(t).PublicKey()}}},
		AgentSocket: sock,
		authTimeout: 200 * time.Millisecond,
	})
	c, err := net.Dial("tcp", f.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if b, err := io.ReadAll(c); len(b) != 0 || err != nil {
		t.Errorf("read %q, %v, want EOF", b, err)
	}
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Errorf("closed after %v, before the deadline", d)
	}
	waitLog(t, log, "auth-fail")

	if f.cfg.authTimeout != 200*time.Millisecond || authTimeout != 10*time.Second {
		t.Error("the default deadline is not 10 seconds")
	}
}

func TestPasswordForm(t *testing.T) {
	_, sock, _ := fakeAgent(t)
	f, _ := startFilter(t, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{newHostSigner(t).PublicKey()}}},
		AgentSocket: sock,
	})
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(f.password) {
		t.Errorf("password %q is not 64 lowercase hex characters", f.password)
	}
	f2, _ := startFilter(t, Config{Hosts: f.cfg.Hosts, AgentSocket: sock})
	if f2.password == f.password {
		t.Error("two filters share a password")
	}
	if host, _, _ := net.SplitHostPort(f.ln.Addr().String()); host != "127.0.0.1" {
		t.Errorf("listens on %s", f.ln.Addr())
	}

	env := f.Contribution().Env
	_, port, _ := net.SplitHostPort(f.ln.Addr().String())
	if env[session.EnvSSHAgent] != "host.containers.internal:"+port || env[session.EnvSSHAgentPassword] != f.password || len(env) != 2 {
		t.Errorf("env: %v", env)
	}
}

// rawRequest sends one framed message and returns the reply, or an error
// when the filter closes the connection.
func rawRequest(c net.Conn, msg []byte) ([]byte, error) {
	if err := writeMsg(c, msg); err != nil {
		return nil, err
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	return readMsg(c)
}

func TestSizeLimit(t *testing.T) {
	ra, sock, _ := fakeAgent(t)
	f, log := startFilter(t, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{newHostSigner(t).PublicKey()}}},
		AgentSocket: sock,
	})

	// A message of exactly the limit is read and denied.
	c := dial(t, f)
	big := make([]byte, rules.MaxMessage)
	big[0] = 99
	if r, err := rawRequest(c, big); err != nil || !bytes.Equal(r, []byte{rules.MsgFailure}) {
		t.Errorf("message at the limit: %v %v", r, err)
	}

	// One byte more closes the connection, without reading the body.
	c = dial(t, f)
	hdr := binary.BigEndian.AppendUint32(nil, rules.MaxMessage+1)
	c.Write(hdr)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if b, err := io.ReadAll(c); len(b) != 0 || err != nil {
		t.Errorf("read %q, %v, want EOF", b, err)
	}
	waitLog(t, log, "deny message reason=too-long")
	if got := ra.got(); len(got) != 0 {
		t.Errorf("host agent calls %q", got)
	}
}

func TestHostAgentReplyLimit(t *testing.T) {
	sock := serveUnix(t, func(c net.Conn) {
		if _, err := readMsg(c); err != nil {
			return
		}
		reply := make([]byte, rules.MaxMessage+1)
		reply[0] = 12
		writeMsg(c, reply)
		io.Copy(io.Discard, c)
	})
	f, log := startFilter(t, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{newHostSigner(t).PublicKey()}}},
		AgentSocket: sock,
	})
	c := dial(t, f)
	if r, err := rawRequest(c, []byte{11}); err == nil {
		t.Errorf("got reply of %d bytes, want a closed connection", len(r))
	}
	waitLog(t, log, "agent-error reply: "+errTooLong.Error())
}

func TestHostAgentErrors(t *testing.T) {
	host := newHostSigner(t)
	hosts := []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}}}

	t.Run("no socket", func(t *testing.T) {
		f, log := startFilter(t, Config{Hosts: hosts, AgentSocket: filepath.Join(sockDir(t), "none.sock")})
		c := dial(t, f)
		if _, err := rawRequest(c, []byte{11}); err == nil {
			t.Error("connection stays open without a host agent")
		}
		waitLog(t, log, "sshagent: agent-error connect: ")
	})

	for name, handle := range map[string]func(net.Conn){
		"closes": func(c net.Conn) { readMsg(c) },
		"empty":  func(c net.Conn) { readMsg(c); writeMsg(c, nil); io.Copy(io.Discard, c) },
		"short":  func(c net.Conn) { readMsg(c); c.Write([]byte{0, 0, 0, 9, 12}) },
	} {
		t.Run(name, func(t *testing.T) {
			f, log := startFilter(t, Config{Hosts: hosts, AgentSocket: serveUnix(t, handle)})
			c := dial(t, f)
			if _, err := rawRequest(c, []byte{11}); err == nil {
				t.Error("connection stays open after a bad host agent reply")
			}
			waitLog(t, log, "sshagent: agent-error reply: ")
		})
	}
}

func TestOneHostAgentConnPerClient(t *testing.T) {
	var mu sync.Mutex
	n := 0
	ra := &recAgent{ExtendedAgent: agent.NewKeyring().(agent.ExtendedAgent)}
	sock := serveUnix(t, func(c net.Conn) {
		mu.Lock()
		n++
		mu.Unlock()
		agent.ServeAgent(ra, c)
	})
	f, _ := startFilter(t, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{newHostSigner(t).PublicKey()}}},
		AgentSocket: sock,
	})
	for range 2 {
		c := agent.NewClient(dial(t, f))
		for range 3 {
			if _, err := c.List(); err != nil {
				t.Fatal(err)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if n != 2 {
		t.Errorf("%d host agent connections, want 2", n)
	}
}

func TestClose(t *testing.T) {
	agentClosed := make(chan struct{}, 1)
	ra := &recAgent{ExtendedAgent: agent.NewKeyring().(agent.ExtendedAgent)}
	sock := serveUnix(t, func(c net.Conn) {
		agent.ServeAgent(ra, c)
		agentClosed <- struct{}{}
	})
	f, log := startFilter(t, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{newHostSigner(t).PublicKey()}}},
		AgentSocket: sock,
	})
	// One connection past the password, one still waiting for it.
	c := dial(t, f)
	if _, err := agent.NewClient(c).List(); err != nil {
		t.Fatal(err)
	}
	waiting, err := net.Dial("tcp", f.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer waiting.Close()
	addr := f.ln.Addr().String()

	start := time.Now()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Close took %v", d)
	}
	if err := f.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	for _, conn := range []net.Conn{c, waiting} {
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) && !isReset(err) {
			t.Errorf("read after Close: %v", err)
		}
	}
	select {
	case <-agentClosed:
	case <-time.After(5 * time.Second):
		t.Error("host agent connection stays open after Close")
	}
	if _, err := net.Dial("tcp", addr); err == nil {
		t.Error("dial after Close works")
	}
	if strings.Contains(log.String(), "auth-fail") || strings.Contains(log.String(), "agent-error") {
		t.Errorf("Close logs errors:\n%s", log)
	}
}

func isReset(err error) bool {
	return err != nil && strings.Contains(err.Error(), "connection reset")
}

func TestStopsWithContext(t *testing.T) {
	_, sock, _ := fakeAgent(t)
	ctx, cancel := context.WithCancel(t.Context())
	f, err := Start(ctx, Config{
		Hosts:       []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{newHostSigner(t).PublicKey()}}},
		AgentSocket: sock,
	})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-f.done:
	case <-time.After(5 * time.Second):
		t.Fatal("filter still runs after the context is done")
	}
}

func TestHostLines(t *testing.T) {
	_, sock, _ := fakeAgent(t)
	k1, k2, k3 := newHostSigner(t).PublicKey(), newHostSigner(t).PublicKey(), newHostSigner(t).PublicKey()
	_, log := startFilter(t, Config{
		Hosts: []HostKeys{
			{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{k1, k2}},
			{Host: entry(t, "root@Build.example.com"), Keys: []ssh.PublicKey{k1, k2}},
			{Host: entry(t, "git@git.example.com:2222"), Keys: []ssh.PublicKey{k3}},
			{Host: entry(t, "deploy@web.example.com"), CAKeys: []ssh.PublicKey{k1, k3}},
		},
		AgentSocket: sock,
	})
	want := "sshagent: host build.example.com keys=2 cas=0\n" +
		"sshagent: host [git.example.com]:2222 keys=1 cas=0\n" +
		"sshagent: host web.example.com keys=0 cas=2\n"
	if got := log.String(); got != want {
		t.Errorf("log:\n%s\nwant:\n%s", got, want)
	}
}

// readTestdata reads a file of the rules test data. The host
// certificates there come from real ssh-keygen, see
// rules/testdata/gen.sh.
func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("rules", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// readTestKey reads a public key or certificate of the rules test data.
func readTestKey(t *testing.T, name string) ssh.PublicKey {
	t.Helper()
	k, _, _, _, err := ssh.ParseAuthorizedKey(readTestdata(t, name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return k
}

// certBind is a session-bind payload with the certificate cert as the
// host key, signed by the host key inside it.
func certBind(t *testing.T, host ssh.Signer, cert ssh.PublicKey, sid []byte) []byte {
	t.Helper()
	sig, err := host.Sign(rand.Reader, sid)
	if err != nil {
		t.Fatal(err)
	}
	return wire(cert.Marshal(), sid, ssh.Marshal(sig), false)
}

// TestCertAuthority binds a host certificate made by ssh-keygen -s and
// signs over the TCP filter. The host has only a CA key. The certificate
// is valid from 2025 to 2035 for build.example.com.
func TestCertAuthority(t *testing.T) {
	host, err := ssh.ParsePrivateKey(readTestdata(t, "host"))
	if err != nil {
		t.Fatal(err)
	}
	cert := readTestKey(t, "ed25519-cert.pub")
	ca := readTestKey(t, "ca_ed25519.pub")
	hostFP := ssh.FingerprintSHA256(host.PublicKey())
	caFP := ssh.FingerprintSHA256(ca)
	inWindow := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		now     time.Time
		keys    []ssh.PublicKey
		revoked []ssh.PublicKey
		// bind is the log line of the bind, without "sshagent: ".
		bind string
	}{
		{
			name: "valid",
			now:  inWindow,
			bind: "allow bind build.example.com fwd=no key=" + hostFP + " ca=" + caFP,
		},
		{
			name: "expired",
			now:  time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC),
			bind: "deny bind key=" + hostFP + " reason=cert-invalid check=expired",
		},
		// These two revoked cases only test the filter. LoadKnownHosts drops revoked
		// keys, TestRevokedKeyBlocksCert in knownhosts_test.go covers that flow.
		{
			name:    "CA key revoked",
			now:     inWindow,
			revoked: []ssh.PublicKey{ca},
			bind:    "deny bind key=" + hostFP + " reason=cert-revoked",
		},
		{
			name:    "certificate revoked with plain key listed",
			now:     inWindow,
			keys:    []ssh.PublicKey{host.PublicKey()},
			revoked: []ssh.PublicKey{host.PublicKey()},
			bind:    "deny bind key=" + hostFP + " reason=cert-revoked",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ra, sock, userKey := fakeAgent(t)
			f, log := startFilter(t, Config{
				Hosts: []HostKeys{{
					Host:   entry(t, "deploy@build.example.com"),
					Keys:   tt.keys,
					CAKeys: []ssh.PublicKey{ca},
				}},
				Revoked:     tt.revoked,
				AgentSocket: sock,
				now:         func() time.Time { return tt.now },
			})
			c := agent.NewClient(dial(t, f)).(agent.ExtendedAgent)
			sid := bytes.Repeat([]byte{3}, 32)
			_, bindErr := c.Extension("session-bind@openssh.com", certBind(t, host, cert, sid))
			data := userauth(sid, "deploy", userKey)
			sig, signErr := c.SignWithFlags(userKey, data, 0)

			allowed := strings.HasPrefix(tt.bind, "allow")
			if allowed {
				if bindErr != nil || signErr != nil {
					t.Fatalf("bind: %v, sign: %v", bindErr, signErr)
				}
				if err := userKey.Verify(data, sig); err != nil {
					t.Errorf("signature: %v", err)
				}
			} else if bindErr == nil || signErr == nil {
				t.Errorf("bind: %v, sign: %v, want both denied", bindErr, signErr)
			}

			userFP := ssh.FingerprintSHA256(userKey)
			sign := "deny sign key=" + userFP + " reason=no-bind"
			calls := ""
			if allowed {
				sign = "allow sign deploy@build.example.com key=" + userFP
				calls = "extension session-bind@openssh.com,sign"
			}
			waitLog(t, log, "sign ")
			wantLog := fmt.Sprintf("sshagent: host build.example.com keys=%d cas=1\nsshagent: %s\n", len(tt.keys), tt.bind)
			if allowed {
				wantLog += "sshagent: agent-bind-fail build.example.com\n"
			}
			wantLog += "sshagent: " + sign + "\n"
			if got := log.String(); got != wantLog {
				t.Errorf("log:\n%s\nwant:\n%s", got, wantLog)
			}
			if got := strings.Join(ra.got(), ","); got != calls {
				t.Errorf("host agent calls %q, want %q", got, calls)
			}
		})
	}
}

// A certificate with a "*" principal binds through a "*" CA line in
// known_hosts, read by LoadKnownHosts.
func TestCertAuthorityStar(t *testing.T) {
	host, err := ssh.ParsePrivateKey(readTestdata(t, "host"))
	if err != nil {
		t.Fatal(err)
	}
	ca := readTestKey(t, "ca_ed25519.pub")
	path := writeKnownHosts(t, line("@cert-authority *", ca))
	hosts, revoked, errs := loadOne(path, []config.SSHHost{entry(t, "deploy@anything.example.org")})
	if len(errs) != 0 || len(hosts) != 1 || len(hosts[0].CAKeys) != 1 {
		t.Fatalf("got %d hosts, errors %v", len(hosts), errs)
	}
	ra, sock, userKey := fakeAgent(t)
	f, log := startFilter(t, Config{
		Hosts:       hosts,
		Revoked:     revoked,
		AgentSocket: sock,
		now:         func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) },
	})
	c := agent.NewClient(dial(t, f)).(agent.ExtendedAgent)
	sid := bytes.Repeat([]byte{3}, 32)
	if _, err := c.Extension("session-bind@openssh.com", certBind(t, host, readTestKey(t, "star-cert.pub"), sid)); err != nil {
		t.Fatalf("bind: %v", err)
	}
	data := userauth(sid, "deploy", userKey)
	sig, err := c.SignWithFlags(userKey, data, 0)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if err := userKey.Verify(data, sig); err != nil {
		t.Errorf("signature: %v", err)
	}
	waitLog(t, log, "sign ")
	bind := "sshagent: allow bind anything.example.org fwd=no key=" + ssh.FingerprintSHA256(host.PublicKey()) + " ca=" + ssh.FingerprintSHA256(ca) + "\n"
	if got := log.String(); !strings.Contains(got, bind) {
		t.Errorf("log:\n%s\nwant line:\n%s", got, bind)
	}
	if got := strings.Join(ra.got(), ","); got != "extension session-bind@openssh.com,sign" {
		t.Errorf("host agent calls %q", got)
	}
}

func TestStartErrors(t *testing.T) {
	hosts := []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{newHostSigner(t).PublicKey()}}}
	if _, err := Start(t.Context(), Config{Hosts: hosts}); err == nil {
		t.Error("hosts without a socket: no error")
	}
}

// With no SSH host the filter starts, also without a host agent socket.
// It denies every request, also the list of keys. A host agent that is
// set gets no request.
func TestEmptyAllowlist(t *testing.T) {
	for _, withAgent := range []bool{true, false} {
		t.Run(fmt.Sprintf("agent=%v", withAgent), func(t *testing.T) {
			ra, sock, userKey := fakeAgent(t)
			if !withAgent {
				sock = ""
			}
			f, log := startFilter(t, Config{AgentSocket: sock})
			if env := f.Contribution().Env; env[session.EnvSSHAgent] == "" || env[session.EnvSSHAgentPassword] == "" {
				t.Errorf("contribution: %v", env)
			}
			c := agent.NewClient(dial(t, f)).(agent.ExtendedAgent)
			if keys, err := c.List(); err == nil {
				t.Errorf("list was allowed: %v", keys)
			}
			host := newHostSigner(t)
			sid := bytes.Repeat([]byte{3}, 32)
			if _, err := c.Extension("session-bind@openssh.com", bindContents(t, host, sid, false)); err == nil {
				t.Error("bind was accepted")
			}
			if _, err := c.SignWithFlags(userKey, userauth(sid, "deploy", userKey), 0); err == nil {
				t.Error("sign was allowed")
			}
			if got := ra.got(); len(got) != 0 {
				t.Errorf("host agent calls %q", got)
			}
			waitLog(t, log, "reason=no-bind")
			wantLog := strings.Join([]string{
				"sshagent: deny list reason=no-hosts",
				"sshagent: deny bind key=" + ssh.FingerprintSHA256(host.PublicKey()) + " reason=host-unknown",
				"sshagent: deny sign key=" + ssh.FingerprintSHA256(userKey) + " reason=no-bind",
			}, "\n") + "\n"
			if got := log.String(); got != wantLog {
				t.Errorf("log:\n%s\nwant:\n%s", got, wantLog)
			}
		})
	}
}

// With no SSH host and a host agent socket that is dead, the filter does
// not dial it. Requests are denied as without a host agent.
func TestEmptyAllowlistNoDial(t *testing.T) {
	sock := filepath.Join(sockDir(t), "dead.sock")
	f, log := startFilter(t, Config{AgentSocket: sock})
	c := agent.NewClient(dial(t, f))
	if keys, err := c.List(); err == nil {
		t.Errorf("list was allowed: %v", keys)
	}
	waitLog(t, log, "sshagent: deny list reason=no-hosts")
	if got := log.String(); strings.Contains(got, "agent-error") {
		t.Errorf("log:\n%s", got)
	}
}
