//go:build unix

package mcpproxy

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/filelock"
)

// A refresh that waits too long for the lock of the token file fails the
// request with 502.
func TestLockTimeout(t *testing.T) {
	e := newEnv(t, envOpt{lockWait: 100 * time.Millisecond})
	// Another process holds the lock.
	if err := os.MkdirAll(e.store.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := filelock.Lock(context.Background(), e.store.LockPath(testName), filelock.Options{Wait: time.Second, Poll: time.Millisecond})
	if err != nil || f == nil {
		t.Fatalf("lock: %v", err)
	}
	defer f.Close()
	e.advance(56 * time.Minute)
	res, body := e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "timed out waiting for the token file lock of atlassian")
	e.logHas("mcp: refresh atlassian fail lock-timeout")
	e.logHas("mcp: deny POST atlassian lock-timeout")
	if n := len(e.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}

	// The next request after the lock is free refreshes.
	f.Close()
	if res, _ := e.do(req{}); res.StatusCode != http.StatusOK {
		t.Errorf("status %d", res.StatusCode)
	}
	e.checkNoLeak()
}

// Close does not hang on a handler that waits for the token lock. The
// closed connection ends the wait.
func TestCloseWaitsForHandlers(t *testing.T) {
	e := newEnv(t, envOpt{lockWait: time.Minute, cfg: func(_ *env, c *Config) { c.closeWait = 3 * time.Second }})
	if err := os.MkdirAll(e.store.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := filelock.Lock(context.Background(), e.store.LockPath(testName), filelock.Options{Wait: time.Second, Poll: time.Millisecond})
	if err != nil || f == nil {
		t.Fatalf("lock: %v", err)
	}
	defer f.Close()
	e.advance(56 * time.Minute)
	go func() {
		c := &http.Client{}
		r, _ := http.NewRequest(http.MethodPost, e.base()+"/mcp/"+testName, nil)
		r.Header.Set(KeyHeader, e.proxy.Key())
		if res, err := c.Do(r); err == nil {
			res.Body.Close()
		}
	}()
	waitFor(t, func() bool { return e.proxy.handlers() == 1 })
	start := time.Now()
	e.proxy.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Close took %s", d)
	}
	if n := e.proxy.handlers(); n != 0 {
		t.Errorf("%d handlers still run", n)
	}
}

// Close also ends a handler that waits for the token lock while the
// request body still streams. The server reads nothing from such a
// connection, so only the context of the proxy ends the wait.
func TestCloseBodyWaitsForLock(t *testing.T) {
	e := newEnv(t, envOpt{lockWait: time.Minute, cfg: func(_ *env, c *Config) { c.closeWait = 3 * time.Second }})
	if err := os.MkdirAll(e.store.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := filelock.Lock(context.Background(), e.store.LockPath(testName), filelock.Options{Wait: time.Second, Poll: time.Millisecond})
	if err != nil || f == nil {
		t.Fatalf("lock: %v", err)
	}
	defer f.Close()
	e.advance(56 * time.Minute)
	pr, pw := io.Pipe()
	defer pw.Close()
	go func() {
		c := &http.Client{}
		r, _ := http.NewRequest(http.MethodPost, e.base()+"/mcp/"+testName, pr)
		r.Header.Set(KeyHeader, e.proxy.Key())
		if res, err := c.Do(r); err == nil {
			res.Body.Close()
		}
	}()
	pw.Write([]byte(`{"jsonrpc":"2.0",`))
	waitFor(t, func() bool { return e.proxy.handlers() == 1 })
	start := time.Now()
	e.proxy.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Close took %s", d)
	}
	if n := e.proxy.handlers(); n != 0 {
		t.Errorf("%d handlers still run", n)
	}
}

// A lock file that is a symlink fails the request with a short text and
// no path.
func TestTokenError(t *testing.T) {
	e := newEnv(t, envOpt{})
	// The login made the lock file. Put a symlink in its place.
	if err := os.Remove(e.store.LockPath(testName)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir()+"/elsewhere", e.store.LockPath(testName)); err != nil {
		t.Fatal(err)
	}
	e.advance(56 * time.Minute)
	res, body := e.do(req{})
	e.checkFail(res, body, http.StatusBadGateway, "could not get the access token of atlassian")
	if strings.Contains(body, "/") {
		t.Errorf("body %q names a path", body)
	}
	e.logHas("mcp: deny POST atlassian token-error")
	e.checkNoLeak()
}
