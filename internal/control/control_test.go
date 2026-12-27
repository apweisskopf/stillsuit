package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"stillsuit/internal/session"
)

const testVersion = "test-1"

// syncBuffer is a log that many goroutines write to.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fakeKind keeps a list of strings. Add appends the values, Remove takes
// them away. No real kind is used in these tests.
type fakeKind struct {
	mu    sync.Mutex
	items []string
	// block, when set, makes Add wait. entered gets a value when Add
	// starts to wait.
	block   chan struct{}
	entered chan struct{}
	// undo makes a blocked Add give up when ctx ends and undo its change.
	undo bool
	// running and maxRunning count Add calls at the same time.
	running, maxRunning atomic.Int32
	delay               time.Duration
	err                 error
	noCount             bool
}

func (k *fakeKind) Add(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	n := k.running.Add(1)
	defer k.running.Add(-1)
	for {
		m := k.maxRunning.Load()
		if n <= m || k.maxRunning.CompareAndSwap(m, n) {
			break
		}
	}
	k.mu.Lock()
	err := k.err
	k.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var vals []string
	if err := json.Unmarshal(args, &vals); err != nil {
		return nil, UsageError("bad values")
	}
	k.mu.Lock()
	old := k.items
	k.items = append(append([]string(nil), k.items...), vals...)
	k.mu.Unlock()
	time.Sleep(k.delay)
	if k.block != nil {
		if k.entered != nil {
			k.entered <- struct{}{}
		}
		if k.undo {
			select {
			case <-k.block:
			case <-ctx.Done():
				k.mu.Lock()
				k.items = old
				k.mu.Unlock()
				return nil, ctx.Err()
			}
		} else {
			<-k.block
		}
	}
	return json.Marshal(fmt.Sprintf("added %d", len(vals)))
}

func (k *fakeKind) Remove(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	var vals []string
	if err := json.Unmarshal(args, &vals); err != nil {
		return nil, UsageError("bad values")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, v := range vals {
		found := false
		for i, it := range k.items {
			if it == v {
				k.items = append(k.items[:i:i], k.items[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			return nil, UsageError("the session does not have %s", v)
		}
	}
	return nil, nil
}

func (k *fakeKind) List() (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return json.Marshal(k.items)
}

func (k *fakeKind) Count() (int, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.items), !k.noCount
}

func (k *fakeKind) Items() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.items...)
}

// shortHome returns a home dir with a short path, so the socket path fits
// on every host. t.TempDir is too long on macOS.
func shortHome(t *testing.T) string {
	t.Helper()
	base := "/tmp"
	if _, err := os.Stat(base); err != nil {
		base = ""
	}
	h, err := os.MkdirTemp(base, "sc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(h) })
	return h
}

// newSession creates a live session dir with its lock held and a record.
func newSession(t *testing.T, home string) *session.Session {
	t.Helper()
	s, err := session.New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := WriteRecord(s.Dir, Record{
		ID: filepath.Base(s.Dir), Project: s.ProjectPath, Started: time.Now(), Version: testVersion,
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

type testServer struct {
	srv  *Server
	dir  string
	log  *syncBuffer
	kind *fakeKind
}

// startServer starts a server with one fake kind named "fake" in a new
// live session. mod can change the config.
func startServer(t *testing.T, k *fakeKind, mod func(*Config)) *testServer {
	t.Helper()
	s := newSession(t, shortHome(t))
	log := &syncBuffer{}
	reg := NewRegistry()
	if err := reg.Register("fake", k); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Dir: s.Dir, Version: testVersion, Kinds: reg, Log: log}
	if mod != nil {
		mod(&cfg)
	}
	srv, err := Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return &testServer{srv: srv, dir: s.Dir, log: log, kind: k}
}

func client() *Client {
	return &Client{Version: testVersion, Timeout: 5 * time.Second}
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestModes(t *testing.T) {
	ts := startServer(t, &fakeKind{}, nil)
	if m := mode(t, ts.dir); m != 0o700 {
		t.Errorf("session dir mode %04o", m)
	}
	if m := mode(t, filepath.Dir(filepath.Dir(ts.dir))); m != 0o700 {
		t.Errorf("state dir mode %04o", m)
	}
	if m := mode(t, SocketPath(ts.dir)); m != 0o600 {
		t.Errorf("socket mode %04o", m)
	}
	if m := mode(t, filepath.Join(ts.dir, RecordName)); m != 0o600 {
		t.Errorf("record mode %04o", m)
	}
}

func TestStartRefusesOpenDir(t *testing.T) {
	s := newSession(t, shortHome(t))
	if err := os.Chmod(s.Dir, 0o750); err != nil {
		t.Fatal(err)
	}
	var pe *PermError
	if _, err := Start(Config{Dir: s.Dir, Version: testVersion}); !errors.As(err, &pe) {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Lstat(SocketPath(s.Dir)); !os.IsNotExist(err) {
		t.Error("socket created in an open dir")
	}
}

func TestRecord(t *testing.T) {
	dir := t.TempDir()
	r := Record{ID: "123", Project: "/p", AddedDirs: []string{"/a"}, Started: time.Unix(1700000000, 0).UTC(), Version: "v1"}
	if err := WriteRecord(dir, r); err != nil {
		t.Fatal(err)
	}
	if err := WriteRecord(dir, r); err == nil {
		t.Error("second write succeeded, the record is written once")
	}
	got, err := ReadRecord(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != r.ID || got.Project != r.Project || !got.Started.Equal(r.Started) || got.Version != r.Version ||
		len(got.AddedDirs) != 1 || got.AddedDirs[0] != "/a" {
		t.Errorf("got %+v", got)
	}
	// A record of another version with more fields is still read.
	other := t.TempDir()
	os.WriteFile(filepath.Join(other, RecordName), []byte(`{"version":"v9","new_field":[1,2]}`), 0o600)
	if got, err := ReadRecord(other); err != nil || got.Version != "v9" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestSessions(t *testing.T) {
	home := shortHome(t)
	older := newSession(t, home)
	newer, err := session.New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer newer.Close()
	WriteRecord(newer.Dir, Record{ID: "claimed", Started: time.Now().Add(time.Hour), Version: testVersion})
	// A session of a version without a control channel has no record.
	noRecord, err := session.New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer noRecord.Close()
	// A dead session: lock file, nobody holds it.
	dead := filepath.Join(session.SessionsDir(home), "dead")
	os.MkdirAll(dead, 0o700)
	os.WriteFile(filepath.Join(dead, ".lock"), nil, 0o600)
	WriteRecord(dead, Record{ID: "dead", Started: time.Now().Add(-time.Hour), Version: testVersion})

	got, err := Sessions(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d sessions: %+v", len(got), got)
	}
	if got[0].Dir != newer.Dir || got[1].Dir != older.Dir || got[2].Dir != dead {
		t.Errorf("order: %s %s %s", got[0].Dir, got[1].Dir, got[2].Dir)
	}
	if got[0].Record.ID != filepath.Base(newer.Dir) {
		t.Errorf("id %q, want the dir name", got[0].Record.ID)
	}
	if !got[0].Running || !got[1].Running || got[2].Running {
		t.Errorf("running: %v %v %v", got[0].Running, got[1].Running, got[2].Running)
	}
	// Sessions deletes nothing.
	if _, err := os.Stat(dead); err != nil {
		t.Error("dead dir removed")
	}
	if got, err := Sessions(t.TempDir()); err != nil || got != nil {
		t.Errorf("empty home: %v %v", got, err)
	}
}

func TestAddRemoveListCounts(t *testing.T) {
	k := &fakeKind{}
	ts := startServer(t, k, func(c *Config) {
		other := &fakeKind{noCount: true}
		c.Kinds.Register("other", other)
	})
	c := client()
	ctx := t.Context()
	res, err := c.Add(ctx, ts.dir, "fake", []string{"a", "b"})
	if err != nil || string(res) != `"added 2"` {
		t.Fatalf("add: %s %v", res, err)
	}
	if _, err := c.Remove(ctx, ts.dir, "fake", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	_, err = c.Remove(ctx, ts.dir, "fake", []string{"zzz"})
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeUsage || ExitCode(err) != 2 || !strings.Contains(err.Error(), "zzz") {
		t.Errorf("remove of a missing value: %v", err)
	}
	all, err := c.List(ctx, ts.dir, "")
	if err != nil || len(all) != 2 || all[0].Kind != "fake" || string(all[0].Items) != `["b"]` || all[1].Kind != "other" {
		t.Errorf("list: %+v %v", all, err)
	}
	one, err := c.List(ctx, ts.dir, "fake")
	if err != nil || len(one) != 1 || one[0].Kind != "fake" {
		t.Errorf("list fake: %+v %v", one, err)
	}
	counts, err := c.Counts(ctx, ts.dir)
	if err != nil || counts["fake"] == nil || *counts["fake"] != 1 || counts["other"] != nil {
		t.Errorf("counts: %v %v", counts, err)
	}
	for _, req := range []Request{
		{Op: OpAdd, Kind: "nope"},
		{Op: OpList, Kind: "nope"},
		{Op: "frobnicate"},
	} {
		_, err := c.Do(ctx, ts.dir, req)
		if ExitCode(err) != 2 {
			t.Errorf("%+v: %v", req, err)
		}
	}
}

func TestKindErrors(t *testing.T) {
	k := &fakeKind{}
	ts := startServer(t, k, nil)
	c := client()
	for _, tc := range []struct {
		err  error
		exit int
	}{
		{FailedError("value refused"), 1},
		{UsageError("bad value"), 2},
		{errors.New("plain"), 1},
	} {
		k.mu.Lock()
		k.err = tc.err
		k.mu.Unlock()
		_, err := c.Add(t.Context(), ts.dir, "fake", []string{"x"})
		if err == nil || ExitCode(err) != tc.exit || err.Error() != tc.err.Error() {
			t.Errorf("%v: got %v exit %d", tc.err, err, ExitCode(err))
		}
	}
}

func TestPeerDenied(t *testing.T) {
	k := &fakeKind{}
	ts := startServer(t, k, func(c *Config) {
		c.uid = 1000
		c.peerUID = func(*net.UnixConn) (int, error) { return 1001, nil }
	})
	_, err := client().Add(t.Context(), ts.dir, "fake", []string{"x"})
	if err == nil {
		t.Fatal("denied peer got an answer")
	}
	if len(k.Items()) != 0 {
		t.Error("denied peer changed the session")
	}
	if !strings.Contains(ts.log.String(), "control: deny peer uid=1001\n") {
		t.Errorf("log: %q", ts.log.String())
	}
}

func TestPeerCheckError(t *testing.T) {
	k := &fakeKind{}
	ts := startServer(t, k, func(c *Config) {
		c.peerUID = func(*net.UnixConn) (int, error) { return 0, errors.New("no cred") }
	})
	if _, err := client().Add(t.Context(), ts.dir, "fake", []string{"x"}); err == nil {
		t.Fatal("peer without a uid got an answer")
	}
	if len(k.Items()) != 0 || !strings.Contains(ts.log.String(), "control: deny peer uid=unknown") {
		t.Errorf("items %v log %q", k.Items(), ts.log.String())
	}
}

// The real kernel check lets the own uid through.
func TestPeerOwnUID(t *testing.T) {
	ts := startServer(t, &fakeKind{}, nil)
	if _, err := client().Add(t.Context(), ts.dir, "fake", []string{"x"}); err != nil {
		t.Fatal(err)
	}
}

func TestClientRefusesWrongModeOrOwner(t *testing.T) {
	ts := startServer(t, &fakeKind{}, nil)
	c := client()
	sock := SocketPath(ts.dir)

	check := func(name, wantPath string) {
		t.Helper()
		_, err := c.Add(t.Context(), ts.dir, "fake", []string{"x"})
		var pe *PermError
		if !errors.As(err, &pe) || pe.Path != wantPath || ExitCode(err) != 1 {
			t.Errorf("%s: %v", name, err)
		}
	}
	os.Chmod(ts.dir, 0o750)
	check("open dir", ts.dir)
	os.Chmod(ts.dir, 0o700)
	os.Chmod(sock, 0o660)
	check("open socket", sock)
	os.Chmod(sock, 0o600)

	other := &Client{Version: testVersion, Timeout: time.Second, uid: func() int { return os.Getuid() + 1 }}
	_, err := other.Add(t.Context(), ts.dir, "fake", []string{"x"})
	var pe *PermError
	if !errors.As(err, &pe) || pe.Path != ts.dir || !strings.Contains(err.Error(), "belongs to uid") {
		t.Errorf("other owner: %v", err)
	}
	if err := checkSocket(sock, os.Getuid()+1); err == nil || !strings.Contains(err.Error(), "belongs to uid") {
		t.Errorf("socket of another owner: %v", err)
	}
	if err := checkSocket(filepath.Join(ts.dir, RecordName), os.Getuid()); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Errorf("file in place of the socket: %v", err)
	}

	// A symlink in place of the socket is refused, not followed.
	ts.srv.Close()
	os.Remove(filepath.Join(ts.dir, StoppingName))
	if err := os.Symlink("/nonexistent/sock", sock); err != nil {
		t.Fatal(err)
	}
	check("symlink socket", sock)

	// The mode and owner checks pass after a fix, and nothing was sent.
	if len(ts.kind.Items()) != 0 {
		t.Errorf("refused command changed the session: %v", ts.kind.Items())
	}
}

func TestRequestsRunOneAfterAnother(t *testing.T) {
	k := &fakeKind{delay: 20 * time.Millisecond}
	ts := startServer(t, k, nil)
	c := client()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.Add(t.Context(), ts.dir, "fake", []string{fmt.Sprint(i)})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if m := k.maxRunning.Load(); m != 1 {
		t.Errorf("%d requests ran at once", m)
	}
	if n := len(k.Items()); n != 8 {
		t.Errorf("%d items", n)
	}
}

func TestTimeoutCountsQueueTime(t *testing.T) {
	k := &fakeKind{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	ts := startServer(t, k, nil)
	slow := &Client{Version: testVersion, Timeout: 30 * time.Second}
	firstDone := make(chan error, 1)
	go func() {
		_, err := slow.Add(context.Background(), ts.dir, "fake", []string{"first"})
		firstDone <- err
	}()
	<-k.entered

	// The second command waits for its turn. Its timeout covers the wait.
	c := &Client{Version: testVersion, Timeout: 200 * time.Millisecond}
	start := time.Now()
	_, err := c.Add(t.Context(), ts.dir, "fake", []string{"second"})
	if !errors.Is(err, ErrNoAnswer) || ExitCode(err) != 1 {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("timeout took %v", d)
	}
	close(k.block)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	// The second request was received in full, so it is applied even
	// though its command gave up.
	deadline := time.Now().Add(5 * time.Second)
	for len(k.Items()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := k.Items(); len(got) != 2 || got[1] != "second" {
		t.Errorf("items %v", got)
	}
}

// Ctrl-C after the send: the request waits for its turn. The result is
// unknown, and the session still applies the request.
func TestCtrlCWhileWaiting(t *testing.T) {
	k := &fakeKind{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	ts := startServer(t, k, nil)
	firstDone := make(chan error, 1)
	go func() {
		_, err := client().Add(context.Background(), ts.dir, "fake", []string{"first"})
		firstDone <- err
	}()
	<-k.entered
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err := client().Add(ctx, ts.dir, "fake", []string{"second"})
	if !errors.Is(err, ErrResultUnknown) || !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	close(k.block)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(k.Items()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := k.Items(); len(got) != 2 || got[1] != "second" {
		t.Errorf("items %v", got)
	}
}

// Ctrl-C before the send: the error of ctx, and nothing changes.
func TestCtrlCBeforeSend(t *testing.T) {
	k := &fakeKind{}
	ts := startServer(t, k, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := client().Add(ctx, ts.dir, "fake", []string{"x"})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrResultUnknown) {
		t.Errorf("err = %v", err)
	}
	// A later request has its turn at once, so the first one is done.
	if _, err := client().List(t.Context(), ts.dir, ""); err != nil {
		t.Fatal(err)
	}
	if got := k.Items(); len(got) != 0 {
		t.Errorf("items %v", got)
	}
}

func TestVersionMismatch(t *testing.T) {
	k := &fakeKind{}
	ts := startServer(t, k, nil)
	c := &Client{Version: "test-2", Timeout: 5 * time.Second}
	_, err := c.Add(t.Context(), ts.dir, "fake", []string{"x"})
	if !errors.Is(err, ErrOtherVersion) || ExitCode(err) != 1 || !strings.Contains(err.Error(), testVersion) {
		t.Fatalf("err = %v", err)
	}
	if len(k.Items()) != 0 {
		t.Error("request of another version applied")
	}
	if !strings.Contains(ts.log.String(), "control: fail add fake reason=version\n") {
		t.Errorf("log: %q", ts.log.String())
	}
	// ps reads the version from session.json and sends nothing.
	before := ts.log.String()
	if _, err := c.Counts(t.Context(), ts.dir); !errors.Is(err, ErrOtherVersion) {
		t.Errorf("counts: %v", err)
	}
	if ts.log.String() != before {
		t.Errorf("counts of another version reached the session: %q", ts.log.String())
	}
	// A request the session cannot parse, but whose version it can read.
	conn, err := net.Dial("unix", SocketPath(ts.dir))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte(`{"version":"old","op":["changed"]}` + "\n"))
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil || resp.Error == nil || resp.Error.Code != CodeVersion {
		t.Errorf("resp %+v err %v", resp, err)
	}
}

// sendRaw sends line on a new connection and returns everything the
// session sends back until it closes the connection.
func sendRaw(t *testing.T, dir, line string) ([]byte, error) {
	t.Helper()
	conn, err := net.Dial("unix", SocketPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	// The session stops to read an oversized line, so the write can fail.
	go conn.Write([]byte(line))
	return io.ReadAll(conn)
}

func TestBadRequests(t *testing.T) {
	ts := startServer(t, &fakeKind{}, nil)
	for _, line := range []string{"not json\n", `{"version":"test-1"` + "\n"} {
		out, err := sendRaw(t, ts.dir, line)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		var resp Response
		if err := json.Unmarshal(out, &resp); err != nil || resp.Error == nil || resp.Error.Code != CodeUsage ||
			resp.Version != testVersion || !bytes.HasSuffix(out, []byte("\n")) {
			t.Errorf("%q: answer %q, %v", line, out, err)
		}
	}

	// A line over 1 MiB gets no answer, and the session closes the
	// connection. A reset counts as closed.
	out, err := sendRaw(t, ts.dir, strings.Repeat("x", maxRequest+10)+"\n")
	if len(out) != 0 || (err != nil && isTimeout(err)) {
		t.Errorf("oversized line: answer %q, %v", out, err)
	}

	// The server still answers.
	if _, err := client().List(t.Context(), ts.dir, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ts.log.String(), "control: ") {
		t.Errorf("log: %q", ts.log.String())
	}
}

// connCount returns the number of connections the server tracks.
func (s *Server) connCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

// A peer that connects and sends nothing is dropped after the read
// timeout. Its connection is no longer tracked.
func TestSlowPeerDropped(t *testing.T) {
	ts := startServer(t, &fakeKind{}, func(c *Config) { c.readTimeout = 100 * time.Millisecond })
	conn, err := net.Dial("unix", SocketPath(ts.dir))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	n, err := conn.Read(make([]byte, 1))
	if n != 0 || (err != nil && isTimeout(err)) || err == nil {
		t.Fatalf("idle peer not dropped: n=%d err=%v", n, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for ts.srv.connCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := ts.srv.connCount(); n != 0 {
		t.Errorf("%d connections still tracked", n)
	}
	if _, err := client().List(t.Context(), ts.dir, ""); err != nil {
		t.Fatal(err)
	}
}

// A peer that sends a request and never reads the answer holds the turn
// only until the write timeout.
func TestSlowReaderFreesTurn(t *testing.T) {
	// The answer must not fit into the socket buffer.
	k := &fakeKind{}
	for range 64 {
		k.items = append(k.items, strings.Repeat("x", 1<<16))
	}
	ts := startServer(t, k, func(c *Config) { c.writeTimeout = 100 * time.Millisecond })
	conn, err := net.Dial("unix", SocketPath(ts.dir))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte(`{"version":"test-1","op":"list"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	// One byte of the answer shows that the session writes it and holds
	// the turn. Then the peer stops to read.
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := client().Add(t.Context(), ts.dir, "fake", []string{"y"}); err != nil {
		t.Fatalf("the turn stayed with the slow reader: %v", err)
	}
}

// Close starts after a request took its turn and before it runs. The
// request gets "ending" and changes nothing.
func TestCloseAfterTurnTaken(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	k := &fakeKind{}
	ts := startServer(t, k, func(c *Config) {
		c.afterTurn = func() {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := client().Add(context.Background(), ts.dir, "fake", []string{"x"})
		done <- err
	}()
	<-entered
	closed := make(chan error, 1)
	go func() { closed <- ts.srv.Close() }()
	<-ts.srv.stopping
	close(release)
	if err := <-done; !errors.Is(err, ErrEnding) {
		t.Errorf("err = %v", err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if got := k.Items(); len(got) != 0 {
		t.Errorf("items %v", got)
	}
}

func TestExec(t *testing.T) {
	t.Run("no container", func(t *testing.T) {
		ts := startServer(t, &fakeKind{}, nil)
		_, err := client().Exec(t.Context(), ts.dir, "bash")
		if ExitCode(err) != 1 || err == nil {
			t.Errorf("err = %v", err)
		}
		if log := ts.log.String(); log != "control: fail exec bash reason=no-container\n" {
			t.Errorf("log: %q", log)
		}
	})
	t.Run("container runs", func(t *testing.T) {
		var got []string
		ts := startServer(t, &fakeKind{}, func(c *Config) {
			c.Exec = func(_ context.Context, cmd string) (string, error) {
				got = append(got, cmd)
				return "stillsuit-abc", nil
			}
		})
		name, err := client().Exec(t.Context(), ts.dir, "bash")
		if err != nil || name != "stillsuit-abc" {
			t.Fatalf("name=%q err=%v", name, err)
		}
		if _, err := client().Exec(t.Context(), ts.dir, "evil\ncontrol: add"); err != nil {
			t.Fatal(err)
		}
		log := ts.log.String()
		if !strings.Contains(log, "control: exec bash\n") || !strings.Contains(log, `control: exec "evil\ncontrol: add"`) {
			t.Errorf("log: %q", log)
		}
		if strings.Count(log, "\n") != 2 {
			t.Errorf("a command word added a log line: %q", log)
		}
	})
	t.Run("container stopped", func(t *testing.T) {
		ts := startServer(t, &fakeKind{}, func(c *Config) {
			c.Exec = func(context.Context, string) (string, error) { return "", errors.New("the container does not run yet") }
		})
		_, err := client().Exec(t.Context(), ts.dir, "bash")
		if ExitCode(err) != 1 || !strings.Contains(fmt.Sprint(err), "does not run yet") {
			t.Errorf("err = %v", err)
		}
		if _, err := client().Exec(t.Context(), ts.dir, "evil\ncontrol: add"); ExitCode(err) != 1 {
			t.Errorf("err = %v", err)
		}
		want := "control: fail exec bash reason=no-container\n" + `control: fail exec "evil\ncontrol: add" reason=no-container` + "\n"
		if log := ts.log.String(); log != want {
			t.Errorf("log: %q", log)
		}
	})
}

// Stop cuts short an exec whose state check hangs. The command gets
// "ending".
func TestStopCutsShortExec(t *testing.T) {
	entered := make(chan struct{})
	ts := startServer(t, &fakeKind{}, func(c *Config) {
		c.Exec = func(ctx context.Context, _ string) (string, error) {
			close(entered)
			<-ctx.Done()
			return "", fmt.Errorf("the container state is unknown: %w", ctx.Err())
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := client().Exec(context.Background(), ts.dir, "bash")
		done <- err
	}()
	<-entered
	if err := ts.srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrEnding) {
		t.Errorf("exec: %v", err)
	}
}

// waitFile waits until path exists.
func waitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s did not appear", path)
}

func TestStopFinishesRunningChange(t *testing.T) {
	k := &fakeKind{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	ts := startServer(t, k, nil)
	firstDone := make(chan error, 1)
	go func() {
		_, err := client().Add(context.Background(), ts.dir, "fake", []string{"x"})
		firstDone <- err
	}()
	<-k.entered
	closed := make(chan error, 1)
	go func() { closed <- ts.srv.Close() }()
	waitFile(t, filepath.Join(ts.dir, StoppingName))

	// The listener stays open until the change is done. A new request
	// gets "ending" and changes nothing.
	if _, err := os.Lstat(SocketPath(ts.dir)); err != nil {
		t.Fatalf("socket gone before the change finished: %v", err)
	}
	if _, err := client().Add(t.Context(), ts.dir, "fake", []string{"late"}); !errors.Is(err, ErrEnding) {
		t.Errorf("late request: %v", err)
	}
	select {
	case <-closed:
		t.Fatal("Close returned while a change ran")
	case <-time.After(50 * time.Millisecond):
	}
	close(k.block)
	if err := <-firstDone; err != nil {
		t.Errorf("running change: %v", err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if got := k.Items(); len(got) != 1 || got[0] != "x" {
		t.Errorf("items %v", got)
	}
	if _, err := os.Lstat(SocketPath(ts.dir)); !os.IsNotExist(err) {
		t.Errorf("socket left after stop: %v", err)
	}
	if _, err := client().List(t.Context(), ts.dir, ""); !errors.Is(err, ErrEnding) {
		t.Errorf("after stop: %v", err)
	}
}

func TestStopUndoesRunningChange(t *testing.T) {
	k := &fakeKind{block: make(chan struct{}), entered: make(chan struct{}, 1), undo: true}
	ts := startServer(t, k, nil)
	firstDone := make(chan error, 1)
	go func() {
		_, err := client().Add(context.Background(), ts.dir, "fake", []string{"x"})
		firstDone <- err
	}()
	<-k.entered
	if err := ts.srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-firstDone; !errors.Is(err, ErrEnding) {
		t.Errorf("undone change: %v", err)
	}
	if got := k.Items(); len(got) != 0 {
		t.Errorf("items %v", got)
	}
	if _, err := os.Lstat(SocketPath(ts.dir)); !os.IsNotExist(err) {
		t.Errorf("socket left after stop: %v", err)
	}
}

func TestStopWithIdleConnection(t *testing.T) {
	ts := startServer(t, &fakeKind{}, nil)
	// A peer that connects and sends nothing does not hold up the stop.
	conn, err := net.Dial("unix", SocketPath(ts.dir))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	done := make(chan error, 1)
	go func() { done <- ts.srv.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close waited for an idle connection")
	}
	// A second Close is fine.
	if err := ts.srv.Close(); err != nil {
		t.Error(err)
	}
}

func TestStartingEndingNotRunning(t *testing.T) {
	home := shortHome(t)
	s := newSession(t, home)
	c := client()

	// A record and no listener: the session is starting.
	if _, err := c.List(t.Context(), s.Dir, ""); !errors.Is(err, ErrStarting) {
		t.Errorf("starting: %v", err)
	}
	if _, err := c.Counts(t.Context(), s.Dir); !errors.Is(err, ErrStarting) {
		t.Errorf("starting counts: %v", err)
	}
	// With stopping: the session is ending.
	if err := MarkStopping(s.Dir); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, filepath.Join(s.Dir, StoppingName)); m&0o077 != 0 {
		t.Errorf("stopping mode %04o", m)
	}
	if _, err := c.List(t.Context(), s.Dir, ""); !errors.Is(err, ErrEnding) {
		t.Errorf("ending: %v", err)
	}

	// After kill -9: the socket file stays, nothing listens, the lock is
	// free. The session is not running.
	dead := filepath.Join(session.SessionsDir(home), "dead")
	os.MkdirAll(dead, 0o700)
	os.WriteFile(filepath.Join(dead, ".lock"), nil, 0o600)
	WriteRecord(dead, Record{ID: "dead", Version: testVersion})
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: SocketPath(dead), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	os.Chmod(SocketPath(dead), 0o600)
	if _, err := c.List(t.Context(), dead, ""); !errors.Is(err, ErrNotRunning) {
		t.Errorf("dead with socket: %v", err)
	}
	os.Remove(SocketPath(dead))
	if _, err := c.List(t.Context(), dead, ""); !errors.Is(err, ErrNotRunning) {
		t.Errorf("dead without socket: %v", err)
	}
	// A dir that is gone.
	if _, err := c.List(t.Context(), filepath.Join(session.SessionsDir(home), "gone"), ""); !errors.Is(err, ErrNotRunning) {
		t.Errorf("gone: %v", err)
	}
}

// Counts checks the session dir before it reads session.json.
func TestCountsChecksDirFirst(t *testing.T) {
	s, err := session.New(t.TempDir(), shortHome(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	WriteRecord(s.Dir, Record{ID: filepath.Base(s.Dir), Version: "other"})
	os.Chmod(s.Dir, 0o750)
	var pe *PermError
	if _, err := client().Counts(t.Context(), s.Dir); !errors.As(err, &pe) || pe.Path != s.Dir {
		t.Errorf("err = %v", err)
	}
	if _, err := client().Counts(t.Context(), filepath.Join(s.Dir, "gone")); !errors.Is(err, ErrNotRunning) {
		t.Errorf("gone: %v", err)
	}
}

// A full backlog makes the connect fail with EAGAIN. The session is busy,
// not starting.
func TestDialError(t *testing.T) {
	s := newSession(t, shortHome(t))
	busy := &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.EAGAIN)}
	if err := dialError(t.Context(), s.Dir, busy); !errors.Is(err, ErrNoAnswer) {
		t.Errorf("full backlog: %v", err)
	}
	refused := &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	if err := dialError(t.Context(), s.Dir, refused); !errors.Is(err, ErrStarting) {
		t.Errorf("refused: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := dialError(ctx, s.Dir, busy); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestPathTooLong(t *testing.T) {
	// The home path alone pushes the socket over the limit.
	home := filepath.Join(shortHome(t), strings.Repeat("h", 100))
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	s := newSession(t, home)
	if SocketPathFits(s.Dir) {
		t.Fatal("path fits")
	}
	_, err := Start(Config{Dir: s.Dir, Version: testVersion})
	if !errors.Is(err, ErrPathTooLong) {
		t.Fatalf("err = %v", err)
	}
	if _, err := client().List(t.Context(), s.Dir, ""); !errors.Is(err, ErrNoControl) {
		t.Errorf("client: %v", err)
	}
	if _, err := os.Lstat(SocketPath(s.Dir)); !os.IsNotExist(err) {
		t.Error("socket created")
	}
}

func TestMaxSocketPath(t *testing.T) {
	dir := strings.Repeat("d", MaxSocketPath()-len("/"+SocketName))
	if !SocketPathFits(dir) || SocketPathFits(dir+"d") {
		t.Errorf("limit %d not exact", MaxSocketPath())
	}
}

func TestRegistry(t *testing.T) {
	r := NewRegistry()
	if err := r.Register("b", &fakeKind{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Register("a", &fakeKind{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Register("a", &fakeKind{}); err == nil {
		t.Error("duplicate accepted")
	}
	if err := r.Register("", &fakeKind{}); err == nil {
		t.Error("empty name accepted")
	}
	if got := r.Names(); len(got) != 2 || got[0] != "b" || got[1] != "a" {
		t.Errorf("names %v", got)
	}
	var nilReg *Registry
	if _, ok := nilReg.Get("a"); ok || nilReg.Names() != nil {
		t.Error("nil registry")
	}
}

func TestNoKinds(t *testing.T) {
	s := newSession(t, shortHome(t))
	srv, err := Start(Config{Dir: s.Dir, Version: testVersion})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	counts, err := client().Counts(t.Context(), s.Dir)
	if err != nil || len(counts) != 0 {
		t.Errorf("counts %v err %v", counts, err)
	}
	all, err := client().List(t.Context(), s.Dir, "")
	if err != nil || len(all) != 0 {
		t.Errorf("list %v err %v", all, err)
	}
}

// AfterChange runs after every add and remove, also a failed one, and
// never after the other requests. It runs in the turn of the request, so
// two runs never overlap.
func TestAfterChange(t *testing.T) {
	k := &fakeKind{}
	var srv *Server
	var seen []string
	ts := startServer(t, k, func(c *Config) {
		c.AfterChange = func() {
			seen = append(seen, fmt.Sprintf("%v turn=%d", k.Items(), len(srv.turn)))
		}
	})
	srv = ts.srv
	c := client()
	ctx := t.Context()
	if _, err := c.Add(ctx, ts.dir, "fake", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Remove(ctx, ts.dir, "fake", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Add(ctx, ts.dir, "fake", "not a list"); err == nil {
		t.Fatal("bad add accepted")
	}
	c.List(ctx, ts.dir, "")
	c.Counts(ctx, ts.dir)
	c.Do(ctx, ts.dir, Request{Op: OpExec, Args: json.RawMessage(`{"command":"bash"}`)})
	want := []string{"[a] turn=1", "[] turn=1", "[] turn=1"}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("AfterChange runs %q, want %q", seen, want)
	}
}
