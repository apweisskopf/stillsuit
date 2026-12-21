package sshagent

// The filter listens on 127.0.0.1 and needs a per-session password. Each
// client connection gets its own connection to the host agent. Each
// request goes through rules.Conn.Decide, only allowed ones reach the
// host agent.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/session"
	"stillsuit/internal/sshagent/rules"
)

const (
	// containerHost is the host as the container sees it.
	containerHost = "host.containers.internal"

	passwordBytes = 32
	authTimeout   = 10 * time.Second
	closeWait     = 5 * time.Second
)

// Config is the input to Start.
type Config struct {
	// Hosts are the allowed entries with their host keys, in config
	// order. LoadKnownHosts returns them. Empty means the filter denies
	// every request, also the list of keys.
	Hosts []HostKeys
	// Revoked are the keys of the @revoked lines. LoadKnownHosts
	// returns them.
	Revoked []ssh.PublicKey
	// AgentSocket is the path of the host agent, SSH_AUTH_SOCK on the
	// host. It is read once, a new path does not reach a running filter.
	// It can be empty only when Hosts is empty. The filter then never
	// contacts a host agent, and Update refuses hosts.
	AgentSocket string
	// Log gets one line per request. Never the password, sign data,
	// signatures or session ids.
	Log io.Writer
	// Listener is where the filter serves, opened early by the caller. Nil
	// makes Start listen on 127.0.0.1 on a random port. Close closes it.
	Listener net.Listener

	// Test hooks.
	//
	// authTimeout replaces authTimeout.
	authTimeout time.Duration
	// now replaces time.Now as the host clock for host certificates.
	now func() time.Time
}

// Filter is a running SSH agent filter.
type Filter struct {
	cfg Config
	// allow is the current allowlist. Update swaps it.
	allow    *rules.Live
	log      *lineLog
	ln       net.Listener
	password string

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
	wg     sync.WaitGroup
	done   chan struct{}

	closeOnce sync.Once
	closeErr  error
}

// Start listens on 127.0.0.1 on a random port with a per-session password.
// It logs one host line per allowed host. The filter stops when ctx is
// done or Close is called.
func Start(ctx context.Context, cfg Config) (*Filter, error) {
	if len(cfg.Hosts) > 0 && cfg.AgentSocket == "" {
		return nil, errors.New("sshagent: SSH hosts but no host agent socket")
	}
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	if cfg.authTimeout == 0 {
		cfg.authTimeout = authTimeout
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}

	pw := make([]byte, passwordBytes)
	if _, err := rand.Read(pw); err != nil {
		return nil, fmt.Errorf("sshagent: password: %w", err)
	}
	f := &Filter{
		cfg:      cfg,
		log:      &lineLog{w: cfg.Log},
		password: hex.EncodeToString(pw),
		conns:    map[net.Conn]struct{}{},
		done:     make(chan struct{}),
	}
	a, hostLines := allowlist(cfg.Hosts, cfg.Revoked)
	f.allow = rules.NewLive(a)

	// Without a listener, listen on 127.0.0.1 on a random port.
	ln := cfg.Listener
	if ln == nil {
		var err error
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, fmt.Errorf("sshagent: listen: %w", err)
		}
	}
	f.ln = ln
	for _, l := range hostLines {
		f.log.printf("%s", l)
	}
	go f.accept()
	go func() {
		select {
		case <-ctx.Done():
			f.Close()
		case <-f.done:
		}
	}()
	return f, nil
}

// Update makes a new allowlist current: hosts in list order with their
// keys, and every revoked key the session has seen. Requests that arrive
// after it are decided on the new list, also on open connections. The
// caller keeps the revoked keys growing, the filter does not merge them.
// Without a host agent socket, hosts are refused.
func (f *Filter) Update(hosts []HostKeys, revoked []ssh.PublicKey) error {
	if len(hosts) > 0 && f.cfg.AgentSocket == "" {
		return errors.New("sshagent: SSH hosts but no host agent socket")
	}
	a, _ := allowlist(hosts, revoked)
	f.allow.Store(a)
	return nil
}

// allowlist builds the allowlist in list order with the revoked keys,
// and the host lines for the log, one per allowed host.
func allowlist(hosts []HostKeys, revoked []ssh.PublicKey) (*rules.Allowlist, []string) {
	a := rules.NewAllowlist()
	a.Revoke(blobs(revoked))
	for _, hk := range hosts {
		a.Add(rules.Host{
			User:   hk.Host.User,
			Name:   KnownHostsName(hk.Host),
			Host:   hk.Host.Host,
			Keys:   blobs(hk.Keys),
			CAKeys: blobs(hk.CAKeys),
		})
	}
	return a, hostLines(hosts)
}

// hostLines returns the host lines for the log, one per name form in
// list order, with the keys and CA keys found for it.
func hostLines(hosts []HostKeys) []string {
	var lines []string
	seen := map[string]bool{}
	for _, hk := range hosts {
		name := KnownHostsName(hk.Host)
		if l := rules.LowerASCII(name); !seen[l] {
			seen[l] = true
			lines = append(lines, fmt.Sprintf("host %s keys=%d cas=%d", name, len(hk.Keys), len(hk.CAKeys)))
		}
	}
	return lines
}

// blobs returns the wire form of each key.
func blobs(keys []ssh.PublicKey) [][]byte {
	b := make([][]byte, len(keys))
	for i, k := range keys {
		b[i] = k.Marshal()
	}
	return b
}

// Contribution returns the env the relay in the container needs: the
// filter address and the password. SSH_AUTH_SOCK and the start script
// come from the container package.
func (f *Filter) Contribution() session.Contribution {
	return session.Contribution{Env: map[string]string{
		session.EnvSSHAgent:         fmt.Sprintf("%s:%d", containerHost, f.port()),
		session.EnvSSHAgentPassword: f.password,
	}}
}

func (f *Filter) port() int {
	return f.ln.Addr().(*net.TCPAddr).Port
}

// Close stops the listener and closes all open connections, also those
// to the host agent. It is safe to call more than once.
func (f *Filter) Close() error {
	f.closeOnce.Do(func() {
		f.mu.Lock()
		f.closed = true
		conns := make([]net.Conn, 0, len(f.conns))
		for c := range f.conns {
			conns = append(conns, c)
		}
		f.mu.Unlock()
		close(f.done)

		if err := f.ln.Close(); err != nil {
			f.closeErr = fmt.Errorf("sshagent: close: %w", err)
		}
		for _, c := range conns {
			c.Close()
		}

		waited := make(chan struct{})
		go func() { f.wg.Wait(); close(waited) }()
		select {
		case <-waited:
		case <-time.After(closeWait):
		}
	})
	return f.closeErr
}

func (f *Filter) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// track remembers c so Close can close it. It returns false if the filter
// is closing.
func (f *Filter) track(c net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return false
	}
	f.conns[c] = struct{}{}
	return true
}

// untrack forgets c and closes it.
func (f *Filter) untrack(c net.Conn) {
	f.mu.Lock()
	delete(f.conns, c)
	f.mu.Unlock()
	c.Close()
}

func (f *Filter) accept() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			if f.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			// For example too many open files. Try again soon.
			time.Sleep(50 * time.Millisecond)
			continue
		}
		f.mu.Lock()
		if f.closed {
			f.mu.Unlock()
			c.Close()
			return
		}
		f.conns[c] = struct{}{}
		f.wg.Add(1)
		f.mu.Unlock()
		go f.serve(c)
	}
}

// serve handles one client connection: the password, then one request at
// a time.
func (f *Filter) serve(c net.Conn) {
	defer f.wg.Done()
	defer f.untrack(c)
	if !f.auth(c) {
		if !f.isClosed() {
			f.log.printf("auth-fail")
		}
		return
	}
	f.relay(c)
}

// auth reads the password line within the deadline and compares it in
// constant time. Nothing is sent back.
func (f *Filter) auth(c net.Conn) bool {
	if c.SetReadDeadline(time.Now().Add(f.cfg.authTimeout)) != nil {
		return false
	}
	want := []byte(f.password + "\n")
	got := make([]byte, len(want))
	if _, err := io.ReadFull(c, got); err != nil {
		return false
	}
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return false
	}
	return c.SetReadDeadline(time.Time{}) == nil
}

// relay reads requests from the client c until it closes, decides on each
// and answers it, with the help of the host agent for allowed ones. The
// host agent is dialed on the first allowed request. Without a host agent
// socket every allowed request fails. That cannot happen while the
// allowlist is empty.
func (f *Filter) relay(c net.Conn) {
	var a net.Conn
	rc := rules.NewLiveConn(f.allow, f.cfg.now)
	for {
		msg, err := readMsg(c)
		if err != nil {
			if errors.Is(err, errTooLong) {
				f.log.printf("%s", rules.Decision{Kind: "message", Reason: rules.ReasonTooLong})
			}
			return
		}
		d := rc.Decide(msg)
		f.log.printf("%s", d)
		var reply []byte
		switch d.Action {
		case rules.Pass, rules.PassBind:
			if f.cfg.AgentSocket == "" {
				f.log.printf("agent-error no host agent")
				reply = []byte{rules.MsgFailure}
				break
			}
			if a == nil {
				a, err = net.Dial("unix", f.cfg.AgentSocket)
				if err != nil {
					a = nil
					f.log.printf("agent-error connect: %v", err)
					return
				}
				if !f.track(a) {
					a.Close()
					return
				}
				defer f.untrack(a)
			}
			reply, err = ask(a, msg)
			if err != nil {
				if !f.isClosed() {
					f.log.printf("agent-error %v", err)
				}
				return
			}
			if d.Action == rules.PassBind {
				// The filter did its own check. The host agent may not
				// know session-bind at all.
				if reply[0] != rules.MsgSuccess {
					f.log.printf("agent-bind-fail %s", d.Host)
				}
				reply = []byte{rules.MsgSuccess}
			}
		case rules.Success:
			reply = []byte{rules.MsgSuccess}
		default:
			reply = []byte{rules.MsgFailure}
		}
		if writeMsg(c, reply) != nil {
			return
		}
	}
}

// ask sends msg to the host agent and reads its reply. There is no
// timeout, the host agent may wait for a confirmation.
func ask(a net.Conn, msg []byte) ([]byte, error) {
	if err := writeMsg(a, msg); err != nil {
		return nil, fmt.Errorf("send: %w", err)
	}
	reply, err := readMsg(a)
	if err != nil {
		return nil, fmt.Errorf("reply: %w", err)
	}
	if len(reply) == 0 {
		return nil, errors.New("reply: empty message")
	}
	return reply, nil
}

var errTooLong = errors.New("message longer than 256 KiB")

// readMsg reads one agent message and returns it without the length
// prefix. A message longer than rules.MaxMessage is an error.
func readMsg(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > rules.MaxMessage {
		return nil, errTooLong
	}
	msg := make([]byte, n)
	if _, err := io.ReadFull(r, msg); err != nil {
		return nil, err
	}
	return msg, nil
}

// writeMsg writes msg with its length prefix in one write.
func writeMsg(w io.Writer, msg []byte) error {
	b := make([]byte, 4, 4+len(msg))
	binary.BigEndian.PutUint32(b, uint32(len(msg)))
	_, err := w.Write(append(b, msg...))
	return err
}

// lineLog writes "sshagent: " lines. Lines from several connections do
// not mix.
type lineLog struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lineLog) printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.w, "sshagent: "+format+"\n", args...)
}
