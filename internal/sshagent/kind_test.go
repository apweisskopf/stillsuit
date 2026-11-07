package sshagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
)

// fakeCheck answers the add checks from a table of keys per entry.
type fakeCheck struct {
	keys    map[string]HostKeys
	revoked []ssh.PublicKey
	err     error
	// calls are the entries of each call, known the revoked keys the
	// last call got.
	calls [][]string
	known []ssh.PublicKey
}

func (c *fakeCheck) check(ctx context.Context, hosts []config.SSHHost, known []ssh.PublicKey) (Checked, error) {
	var names []string
	var out Checked
	for _, h := range hosts {
		names = append(names, h.String())
		out.Hosts = append(out.Hosts, c.keys[h.String()])
	}
	c.calls = append(c.calls, names)
	c.known = known
	if c.err != nil {
		return Checked{}, c.err
	}
	out.Revoked = c.revoked
	return out, nil
}

// kindSetup is a running filter with the ssh kind, a fake host agent and
// a client connection that is open before any change.
type kindSetup struct {
	f       *Filter
	k       *Kind
	log     *syncBuf
	check   *fakeCheck
	kh      string
	c       agent.ExtendedAgent
	userKey ssh.PublicKey
}

func newKindSetup(t *testing.T, start []HostKeys, revoked []ssh.PublicKey) *kindSetup {
	t.Helper()
	_, sock, userKey := fakeAgent(t)
	f, log := startFilter(t, Config{Hosts: start, Revoked: revoked, AgentSocket: sock})
	kh := filepath.Join(t.TempDir(), "known_hosts")
	if err := WriteKnownHosts(kh, start, revoked); err != nil {
		t.Fatal(err)
	}
	s := &kindSetup{f: f, log: log, kh: kh, userKey: userKey, check: &fakeCheck{keys: map[string]HostKeys{}}}
	s.k = NewKind(KindConfig{
		Hosts: start, Revoked: revoked, Update: f.Update, KnownHosts: kh, Check: s.check.check, Log: log,
	})
	s.c = agent.NewClient(dial(t, f)).(agent.ExtendedAgent)
	return s
}

func args(entries ...string) json.RawMessage {
	b, _ := json.Marshal(KindArgs{Entries: entries})
	return b
}

func (s *kindSetup) add(t *testing.T, entries ...string) KindResult {
	t.Helper()
	b, err := s.k.Add(t.Context(), args(entries...))
	if err != nil {
		t.Fatalf("add %v: %v", entries, err)
	}
	var r KindResult
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (s *kindSetup) remove(t *testing.T, entries ...string) KindResult {
	t.Helper()
	b, err := s.k.Remove(t.Context(), args(entries...))
	if err != nil {
		t.Fatalf("remove %v: %v", entries, err)
	}
	var r KindResult
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (s *kindSetup) list(t *testing.T) []KindItem {
	t.Helper()
	b, err := s.k.List()
	if err != nil {
		t.Fatal(err)
	}
	var items []KindItem
	if err := json.Unmarshal(b, &items); err != nil {
		t.Fatal(err)
	}
	return items
}

// bind sends a login bind for host with session id n.
func (s *kindSetup) bind(t *testing.T, host ssh.Signer, n byte) error {
	t.Helper()
	_, err := s.c.Extension("session-bind@openssh.com", bindContents(t, host, bytes.Repeat([]byte{n}, 32), false))
	return err
}

// sign asks for a login signature for user on session id n.
func (s *kindSetup) sign(user string, n byte) error {
	_, err := s.c.SignWithFlags(s.userKey, userauth(bytes.Repeat([]byte{n}, 32), user, s.userKey), 0)
	return err
}

func (s *kindSetup) knownHosts(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(s.kh)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func authorized(k ssh.PublicKey) string {
	return string(ssh.MarshalAuthorizedKey(k))
}

// errCode returns the code of a control error.
func errCode(t *testing.T, err error) string {
	t.Helper()
	var e *control.Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v, want a control error", err)
	}
	return e.Code
}

// add ssh in a session started without hosts: the next bind and sign on
// a connection opened before the add are allowed.
func TestKindAddThenSign(t *testing.T) {
	s := newKindSetup(t, nil, nil)
	host := newHostSigner(t)
	if _, err := s.c.List(); err == nil {
		t.Error("list allowed before the add")
	}
	if s.bind(t, host, 1) == nil {
		t.Error("bind accepted before the add")
	}
	if s.knownHosts(t) != "" {
		t.Errorf("known_hosts before: %q", s.knownHosts(t))
	}

	s.check.keys["deploy@build.example.com"] = HostKeys{Keys: []ssh.PublicKey{host.PublicKey()}}
	r := s.add(t, "deploy@build.example.com")
	want := []KindItem{{Entry: "deploy@build.example.com", Source: SourceAdded, Keys: 1}}
	if !reflect.DeepEqual(r.Done, want) || len(r.Already) != 0 {
		t.Errorf("result: %+v", r)
	}
	if keys, err := s.c.List(); err != nil || len(keys) != 1 {
		t.Errorf("list after the add: %v %v", keys, err)
	}
	if err := s.bind(t, host, 1); err != nil {
		t.Fatalf("bind after the add: %v", err)
	}
	if err := s.sign("deploy", 1); err != nil {
		t.Errorf("sign after the add: %v", err)
	}
	if s.sign("root", 1) == nil {
		t.Error("sign for root allowed")
	}
	if got, w := s.knownHosts(t), "build.example.com "+authorized(host.PublicKey()); got != w {
		t.Errorf("known_hosts:\n%s\nwant:\n%s", got, w)
	}
	waitLog(t, s.log, "reason=user-not-allowed")
	for _, l := range []string{
		"sshagent: host build.example.com keys=1 cas=0\ncontrol: add ssh deploy@build.example.com keys=1 cas=0\n",
		"sshagent: allow sign deploy@build.example.com",
	} {
		if !strings.Contains(s.log.String(), l) {
			t.Errorf("log has no %q:\n%s", l, s.log.String())
		}
	}
	if n, ok := s.k.Count(); n != 1 || !ok {
		t.Errorf("count %d %v", n, ok)
	}
}

// remove ssh denies the next sign on a connection that is already bound.
// Another user on the same host keeps working.
func TestKindRemoveOnBoundConn(t *testing.T) {
	host, other := newHostSigner(t), newHostSigner(t)
	start := []HostKeys{
		{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}},
		{Host: entry(t, "git@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}},
		{Host: entry(t, "web@web.example.com"), Keys: []ssh.PublicKey{other.PublicKey()}},
	}
	s := newKindSetup(t, start, nil)
	if err := s.bind(t, host, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.sign("deploy", 1); err != nil {
		t.Fatalf("sign before: %v", err)
	}

	// Case and port 22 do not matter for the duplicate rule.
	r := s.remove(t, "deploy@BUILD.example.com:22")
	if len(r.Done) != 1 || r.Done[0].Entry != "deploy@build.example.com" {
		t.Errorf("result: %+v", r)
	}
	if s.sign("deploy", 1) == nil {
		t.Error("deploy may still sign after the remove")
	}
	if err := s.sign("git", 1); err != nil {
		t.Errorf("git may no longer sign: %v", err)
	}
	wantKH := "build.example.com " + authorized(host.PublicKey()) + "web.example.com " + authorized(other.PublicKey())
	if got := s.knownHosts(t); got != wantKH {
		t.Errorf("known_hosts:\n%s\nwant:\n%s", got, wantKH)
	}

	s.remove(t, "git@build.example.com")
	if s.sign("git", 1) == nil {
		t.Error("git may still sign after the host is gone")
	}
	if got, w := s.knownHosts(t), "web.example.com "+authorized(other.PublicKey()); got != w {
		t.Errorf("known_hosts:\n%s\nwant:\n%s", got, w)
	}
	waitLog(t, s.log, "reason=host-unknown")
	if !strings.Contains(s.log.String(), "control: remove ssh deploy@build.example.com\n") ||
		!strings.Contains(s.log.String(), "control: remove ssh git@build.example.com\n") {
		t.Errorf("log:\n%s", s.log.String())
	}
}

// The revoked keys of a file read at an add apply to every host. A
// remove never drops them.
func TestKindAddRevoked(t *testing.T) {
	host, web := newHostSigner(t), newHostSigner(t)
	start := []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}}}
	startRevoked := edKey(t)
	s := newKindSetup(t, start, []ssh.PublicKey{startRevoked})
	s.check.keys["web@web.example.com"] = HostKeys{Keys: []ssh.PublicKey{web.PublicKey()}}
	s.check.revoked = []ssh.PublicKey{host.PublicKey(), startRevoked}

	s.add(t, "web@web.example.com")
	if len(s.check.known) != 1 || !bytes.Equal(s.check.known[0].Marshal(), startRevoked.Marshal()) {
		t.Errorf("the check got known %v", s.check.known)
	}
	if s.bind(t, host, 1) == nil {
		t.Error("bind for a revoked key accepted")
	}
	wantKH := "web.example.com " + authorized(web.PublicKey()) +
		"@revoked * " + authorized(startRevoked) +
		"@revoked * " + authorized(host.PublicKey())
	if got := s.knownHosts(t); got != wantKH {
		t.Errorf("known_hosts:\n%s\nwant:\n%s", got, wantKH)
	}

	s.remove(t, "web@web.example.com")
	if s.bind(t, host, 2) == nil {
		t.Error("bind for a revoked key accepted after the remove")
	}
	s.check.add(t, s, "ci@web.example.com")
	if len(s.check.known) != 2 {
		t.Errorf("the next check got %d known keys", len(s.check.known))
	}
	// deploy@build.example.com is still in the list, its key is not.
	if got := s.knownHosts(t); strings.Contains(got, "build.example.com "+authorized(host.PublicKey())) {
		t.Errorf("known_hosts has a revoked key:\n%s", got)
	}
}

// add runs one more add through the setup, for a later check of known.
func (c *fakeCheck) add(t *testing.T, s *kindSetup, entry string) {
	t.Helper()
	c.keys[entry] = HostKeys{Keys: []ssh.PublicKey{edKey(t)}}
	s.add(t, entry)
}

// A failed check changes nothing: not the list, not the filter, not
// known_hosts. All entries of one command pass, or none is added.
func TestKindFailedCheck(t *testing.T) {
	host, web := newHostSigner(t), newHostSigner(t)
	start := []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}}}
	s := newKindSetup(t, start, nil)
	s.check.keys["web@web.example.com"] = HostKeys{Keys: []ssh.PublicKey{web.PublicKey()}}
	s.check.err = &CheckError{Reason: "no-usable-key", Err: errors.New("ssh host ci@ci.example.com: no usable host key or CA key in /k (missing). Connect once on the host to add it")}
	beforeKH := s.knownHosts(t)
	beforeList := s.list(t)

	_, err := s.k.Add(t.Context(), args("web@web.example.com", "ci@ci.example.com"))
	if errCode(t, err) != control.CodeFailed || !strings.Contains(err.Error(), "no usable host key") {
		t.Errorf("err = %v", err)
	}
	if !reflect.DeepEqual(s.check.calls, [][]string{{"web@web.example.com", "ci@ci.example.com"}}) {
		t.Errorf("calls %v", s.check.calls)
	}
	if got := s.knownHosts(t); got != beforeKH {
		t.Errorf("known_hosts changed:\n%s", got)
	}
	if got := s.list(t); !reflect.DeepEqual(got, beforeList) {
		t.Errorf("list changed: %+v", got)
	}
	if s.bind(t, web, 1) == nil {
		t.Error("bind for a host of the failed add accepted")
	}
	if !strings.Contains(s.log.String(), "control: fail add ssh web@web.example.com ci@ci.example.com reason=no-usable-key\n") ||
		strings.Contains(s.log.String(), "control: add ssh") {
		t.Errorf("log:\n%s", s.log.String())
	}
}

// A check error that is not a CheckError and a cancel during the check.
func TestKindCheckOtherErrors(t *testing.T) {
	s := newKindSetup(t, nil, nil)
	s.check.err = errors.New("boom")
	_, err := s.k.Add(t.Context(), args("deploy@build.example.com"))
	if errCode(t, err) != control.CodeFailed {
		t.Errorf("err = %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.check.err = ctx.Err()
	if _, err := s.k.Add(ctx, args("deploy@build.example.com")); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if len(s.list(t)) != 0 {
		t.Error("an entry was added")
	}
	for _, l := range []string{
		"control: fail add ssh deploy@build.example.com reason=check\n",
		"control: fail add ssh deploy@build.example.com reason=ending\n",
	} {
		if !strings.Contains(s.log.String(), l) {
			t.Errorf("log has no %q:\n%s", l, s.log.String())
		}
	}
}

// A known_hosts that cannot be written changes nothing.
func TestKindWriteFails(t *testing.T) {
	host := newHostSigner(t)
	s := newKindSetup(t, nil, nil)
	s.k.cfg.KnownHosts = filepath.Join(t.TempDir(), "missing", "known_hosts")
	s.check.keys["deploy@build.example.com"] = HostKeys{Keys: []ssh.PublicKey{host.PublicKey()}}
	_, err := s.k.Add(t.Context(), args("deploy@build.example.com"))
	if errCode(t, err) != control.CodeFailed {
		t.Errorf("err = %v", err)
	}
	if len(s.list(t)) != 0 {
		t.Error("an entry was added")
	}
	if s.bind(t, host, 1) == nil {
		t.Error("bind accepted")
	}
}

// Without a host agent socket at start the filter refuses hosts, even if
// a check let them pass.
func TestKindNoAgentSocket(t *testing.T) {
	f, log := startFilter(t, Config{})
	kh := filepath.Join(t.TempDir(), "known_hosts")
	check := &fakeCheck{keys: map[string]HostKeys{"deploy@build.example.com": {Keys: []ssh.PublicKey{edKey(t)}}}}
	k := NewKind(KindConfig{Update: f.Update, KnownHosts: kh, Check: check.check, Log: log})
	_, err := k.Add(t.Context(), args("deploy@build.example.com"))
	if errCode(t, err) != control.CodeFailed {
		t.Errorf("err = %v", err)
	}
	if b, _ := os.ReadFile(kh); len(b) != 0 {
		t.Errorf("known_hosts: %q", b)
	}
	if n, ok := k.Count(); n != 0 || ok {
		t.Errorf("count %d %v", n, ok)
	}
}

// Duplicates count once. An entry the session has is "already allowed"
// and runs no check.
func TestKindDuplicates(t *testing.T) {
	host := newHostSigner(t)
	start := []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}}}
	s := newKindSetup(t, start, nil)
	r := s.add(t, "deploy@build.example.com:22")
	if !reflect.DeepEqual(r.Already, []string{"deploy@build.example.com:22"}) || len(r.Done) != 0 || len(s.check.calls) != 0 {
		t.Errorf("result %+v, calls %v", r, s.check.calls)
	}
	s.check.keys["git@git.example.com"] = HostKeys{Keys: []ssh.PublicKey{edKey(t)}}
	r = s.add(t, "git@git.example.com", "git@GIT.example.com", "deploy@build.example.com")
	if len(r.Done) != 1 || r.Done[0].Entry != "git@git.example.com" || !reflect.DeepEqual(r.Already, []string{"deploy@build.example.com"}) {
		t.Errorf("result %+v", r)
	}
	if !reflect.DeepEqual(s.check.calls, [][]string{{"git@git.example.com"}}) {
		t.Errorf("calls %v", s.check.calls)
	}
	r = s.remove(t, "git@git.example.com", "git@git.example.com:22")
	if len(r.Done) != 1 {
		t.Errorf("result %+v", r)
	}
}

// Bad entries and entries the session does not have are usage errors
// and change nothing. A bad value is not logged.
func TestKindUsageErrors(t *testing.T) {
	host := newHostSigner(t)
	start := []HostKeys{{Host: entry(t, "deploy@build.example.com"), Keys: []ssh.PublicKey{host.PublicKey()}}}
	s := newKindSetup(t, start, nil)
	before := s.knownHosts(t)
	for name, tc := range map[string]struct {
		remove bool
		args   json.RawMessage
	}{
		"add bad":           {false, args("deploy@build.example.com\nx")},
		"add none":          {false, args()},
		"add not json":      {false, json.RawMessage(`"x"`)},
		"remove bad":        {true, args("-x@y")},
		"remove unknown":    {true, args("deploy@build.example.com", "git@build.example.com")},
		"remove other port": {true, args("deploy@build.example.com:2222")},
	} {
		var err error
		if tc.remove {
			_, err = s.k.Remove(t.Context(), tc.args)
		} else {
			_, err = s.k.Add(t.Context(), tc.args)
		}
		if errCode(t, err) != control.CodeUsage {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(s.check.calls) != 0 {
		t.Errorf("calls %v", s.check.calls)
	}
	if got := s.list(t); len(got) != 1 {
		t.Errorf("list: %+v", got)
	}
	if s.knownHosts(t) != before {
		t.Error("known_hosts changed")
	}
	if err := s.bind(t, host, 1); err != nil {
		t.Errorf("bind: %v", err)
	}
	log := s.log.String()
	if strings.Contains(log, "\nx") || !strings.Contains(log, "control: fail add ssh reason=bad-request\n") ||
		!strings.Contains(log, "control: fail remove ssh deploy@build.example.com git@build.example.com reason=not-found\n") {
		t.Errorf("log:\n%s", log)
	}
}

// Added entries go to the end. List order is the order of the list, and
// so is the log.
func TestKindListAndLogOrder(t *testing.T) {
	a, b, c := newHostSigner(t), newHostSigner(t), newHostSigner(t)
	ca := edKey(t)
	start := []HostKeys{
		{Host: entry(t, "u@a.example.com"), Keys: []ssh.PublicKey{a.PublicKey()}},
		{Host: entry(t, "u@b.example.com:2222"), Keys: []ssh.PublicKey{b.PublicKey()}},
	}
	s := newKindSetup(t, start, nil)
	s.check.keys["u@c.example.com"] = HostKeys{Keys: []ssh.PublicKey{c.PublicKey()}, CAKeys: []ssh.PublicKey{ca}}
	s.check.keys["v@a.example.com"] = HostKeys{Keys: []ssh.PublicKey{a.PublicKey()}}
	r := s.add(t, "u@c.example.com", "v@a.example.com")
	if len(r.Done) != 2 || r.Done[0].Entry != "u@c.example.com" || r.Done[1].Entry != "v@a.example.com" {
		t.Errorf("result %+v", r)
	}
	s.remove(t, "u@b.example.com:2222")

	want := []KindItem{
		{Entry: "u@a.example.com", Source: SourceConfig, Keys: 1},
		{Entry: "u@c.example.com", Source: SourceAdded, Keys: 1, CAs: 1},
		{Entry: "v@a.example.com", Source: SourceAdded, Keys: 1},
	}
	if got := s.list(t); !reflect.DeepEqual(got, want) {
		t.Errorf("list:\n%+v\nwant:\n%+v", got, want)
	}
	wantKH := "a.example.com " + authorized(a.PublicKey()) +
		"c.example.com " + authorized(c.PublicKey()) +
		"@cert-authority c.example.com " + authorized(ca)
	if got := s.knownHosts(t); got != wantKH {
		t.Errorf("known_hosts:\n%s\nwant:\n%s", got, wantKH)
	}
	// A host line only for the host that is new to the list.
	wantLog := "sshagent: host a.example.com keys=1 cas=0\n" +
		"sshagent: host [b.example.com]:2222 keys=1 cas=0\n" +
		"sshagent: host c.example.com keys=1 cas=1\n" +
		"control: add ssh u@c.example.com keys=1 cas=1\n" +
		"control: add ssh v@a.example.com keys=1 cas=0\n" +
		"control: remove ssh u@b.example.com:2222\n"
	if got := s.log.String(); got != wantLog {
		t.Errorf("log:\n%s\nwant:\n%s", got, wantLog)
	}
	// v@a.example.com may log in on a.
	if err := s.bind(t, a, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.sign("v", 1); err != nil {
		t.Errorf("sign: %v", err)
	}
}

// add and remove rewrite known_hosts in place. The container mounts the
// file, so its inode must stay.
func TestKindKnownHostsKeepsInode(t *testing.T) {
	a, b := newHostSigner(t), newHostSigner(t)
	start := []HostKeys{{Host: entry(t, "u@a.example.com"), Keys: []ssh.PublicKey{a.PublicKey()}}}
	s := newKindSetup(t, start, nil)
	s.check.keys["u@b.example.com"] = HostKeys{Keys: []ssh.PublicKey{b.PublicKey()}}
	before, err := os.Stat(s.kh)
	if err != nil {
		t.Fatal(err)
	}
	s.add(t, "u@b.example.com")
	s.remove(t, "u@a.example.com")
	after, err := os.Stat(s.kh)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("known_hosts got a new inode")
	}
}

// After the last entry is removed the filter denies the key list again.
func TestKindRemoveLastDeniesList(t *testing.T) {
	a := newHostSigner(t)
	start := []HostKeys{{Host: entry(t, "u@a.example.com"), Keys: []ssh.PublicKey{a.PublicKey()}}}
	s := newKindSetup(t, start, nil)
	if keys, err := s.c.List(); err != nil || len(keys) != 1 {
		t.Fatalf("list before: %v %v", keys, err)
	}
	s.remove(t, "u@a.example.com")
	if keys, err := s.c.List(); err == nil {
		t.Errorf("list after the last remove: %v, want a denial", keys)
	}
}
