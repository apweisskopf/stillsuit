//go:build unix

package mcptoken

import (
	"bufio"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"stillsuit/internal/mcptoken/fakeoauth"
)

func fakeFlock(t *testing.T, err error) {
	t.Helper()
	old := flock
	flock = func(int, int) error { return err }
	t.Cleanup(func() { flock = old })
}

// holdLock takes the lock of the server through another open file, as
// another process would.
func holdLock(t *testing.T, s Store) *os.File {
	t.Helper()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(s.LockPath(testName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestLockTimeout(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	e.store.LockWait = 200 * time.Millisecond
	s := e.source()
	e.advance(time.Hour)
	holdLock(t, e.store)
	start := time.Now()
	_, err := e.token(s)
	if !errors.Is(err, ErrLockTimeout) || !strings.Contains(err.Error(), "mcp server atlassian: waited 200ms for the lock ~/.local/state/stillsuit/mcp/atlassian.lock") {
		t.Errorf("Token = %v", err)
	}
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Errorf("gave up after %v", d)
	}
	if e.log.String() != "mcp: refresh atlassian fail lock-timeout\n" {
		t.Errorf("log %q", e.log.String())
	}
	if e.fake.Counts().Refreshes != 0 || e.read().AccessToken != tok.AccessToken {
		t.Error("refreshed without the lock")
	}
}

// Without working locks the refresh and the login write run without the
// lock.
func TestNoLocks(t *testing.T) {
	e := newEnv(t)
	e.login()
	fakeFlock(t, syscall.ENOLCK)
	s := e.source()
	e.advance(time.Hour)
	if _, err := e.token(s); err != nil || e.fake.Counts().Refreshes != 1 {
		t.Errorf("Token = %v", err)
	}
	e.advance(time.Minute)
	e.login()
}

// helperEnv switches the test binary into a session that asks for one
// token. See TestHelperToken.
const helperEnv = "STILLSUIT_MCPTOKEN_HELPER"

// helperCAEnv holds the certificate of the fake server for the helper.
const helperCAEnv = "STILLSUIT_MCPTOKEN_HELPER_CA"

// TestHelperToken is a session in its own process. It reads the store
// under the home dir in helperEnv and prints the token it gets.
func TestHelperToken(t *testing.T) {
	home := os.Getenv(helperEnv)
	if home == "" {
		return
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(os.Getenv(helperCAEnv))) {
		t.Fatalf("%s holds no valid PEM certificate", helperCAEnv)
	}
	c, err := NewClient(HTTPConfig{Roots: pool})
	if err != nil {
		t.Fatal(err)
	}
	s := NewSource(SourceConfig{
		Name:   testName,
		URL:    testURL,
		Store:  Store{Dir: Dir(home), Home: home, LockPoll: 5 * time.Millisecond},
		Client: c,
		Log:    os.Stdout,
	})
	a, err := s.Token(context.Background())
	if err != nil {
		fmt.Printf("error %v\n", err)
		return
	}
	fmt.Printf("token %s\n", a)
}

// helper starts a session process. Its result comes from wait.
func helper(t *testing.T, e *env) func() string {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperToken$", "-test.count=1")
	cmd.Env = append(os.Environ(), helperEnv+"="+e.home, helperCAEnv+"="+string(e.fake.CAPEM()))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return func() string {
		var result string
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "token ") || strings.HasPrefix(line, "error ") {
				result = line
			}
		}
		if err := cmd.Wait(); err != nil {
			t.Errorf("helper: %v", err)
		}
		return result
	}
}

// expiredLogin writes a login whose token has expired on the real clock,
// for the helper processes.
func expiredLogin(e *env) Token {
	tok := e.login()
	tok.ExpiresAt = time.Now().Add(-time.Minute)
	tok.LoginAt = time.Now().Add(-time.Hour).Truncate(time.Second)
	e.save(tok)
	return tok
}

// Two processes refresh at once. The lock lets only one of them send the
// refresh token, the other takes the result.
func TestTwoProcesses(t *testing.T) {
	e := newEnv(t)
	e.fake.Set(func(sw *fakeoauth.Switches) { sw.TokenDelay = 300 * time.Millisecond })
	expiredLogin(e)
	wait1 := helper(t, e)
	wait2 := helper(t, e)
	r1, r2 := wait1(), wait2()
	if !strings.HasPrefix(r1, "token ") || r1 != r2 {
		t.Fatalf("results %q and %q", r1, r2)
	}
	e.remember(strings.TrimPrefix(r1, "token "))
	if n := e.fake.Counts().Refreshes; n != 1 {
		t.Errorf("%d refreshes", n)
	}
	if f := e.read(); "token "+f.AccessToken != r1 {
		t.Errorf("file holds %s", f.AccessToken)
	}
}

// A login write during a refresh waits for the refresh. The login is
// written last and wins.
func TestLoginDuringRefresh(t *testing.T) {
	e := newEnv(t)
	e.fake.Set(func(sw *fakeoauth.Switches) { sw.TokenDelay = 400 * time.Millisecond })
	tok := expiredLogin(e)
	wait := helper(t, e)
	// Wait until the helper holds the lock.
	f, err := os.OpenFile(e.store.LockPath(testName), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		if err == nil {
			syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		}
		if time.Now().After(deadline) {
			t.Fatal("the helper never took the lock")
		}
		time.Sleep(5 * time.Millisecond)
	}
	login := tok
	login.AccessToken, login.RefreshToken = e.fake.Issue(tok.ClientID, testResource)
	login.LoginAt = time.Now().Truncate(time.Second)
	e.save(login)
	if n := e.fake.Counts().Refreshes; n != 1 {
		t.Errorf("login written before the refresh ended, %d refreshes", n)
	}
	r := wait()
	if !strings.HasPrefix(r, "token ") || r == "token "+login.AccessToken {
		t.Errorf("helper got %q", r)
	}
	e.remember(strings.TrimPrefix(r, "token "))
	if got := e.read(); got.AccessToken != login.AccessToken || !got.LoginAt.Equal(login.LoginAt) {
		t.Errorf("file holds %+v", got)
	}
}

// A token file that is a symlink counts as no login. Its target keeps its
// mode.
func TestReadSymlink(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	target := filepath.Join(e.home, "elsewhere.json")
	if err := os.Rename(e.store.Path(testName), target); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, e.store.Path(testName)); err != nil {
		t.Fatal(err)
	}
	_, err := e.store.Read(testName, testURL)
	if !errors.Is(err, ErrNoLogin) || !strings.Contains(err.Error(), "cannot be used: it is a symlink.") {
		t.Errorf("Read = %v", err)
	}
	if fi, err := os.Stat(target); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("target mode %v, %v", fi.Mode().Perm(), err)
	}
	e.remember(tok.secrets()...)
	e.checkNoLeak(errText(err))
}

// A dir that is a symlink is not changed.
func TestFixModesDirSymlink(t *testing.T) {
	e := newEnv(t)
	e.login()
	target := filepath.Join(e.home, "elsewhere")
	if err := os.Rename(e.store.Dir, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, e.store.Dir); err != nil {
		t.Fatal(err)
	}
	e.read()
	if fi, err := os.Stat(target); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("target mode %v, %v", fi.Mode().Perm(), err)
	}
	if e.warn.String() != "" {
		t.Errorf("warnings %q", e.warn.String())
	}
}
