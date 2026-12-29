package ghproxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGH replaces gh with a shell script and returns a func to change it.
func fakeGH(t *testing.T) func(script string) {
	f := filepath.Join(t.TempDir(), "gh")
	old := ghCmd
	ghCmd = f
	t.Cleanup(func() { ghCmd = old })
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	return func(script string) {
		t.Helper()
		if err := os.WriteFile(f, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTokenFromGH(t *testing.T) {
	write := fakeGH(t)

	write(`[ "$*" = "auth token --hostname github.com" ] || exit 9; echo gho_abc123`)
	tok, _, err := TokenFromGH(context.Background())
	if err != nil || tok != "gho_abc123" {
		t.Errorf("got %q %v", tok, err)
	}

	write(`echo gho_partial; echo "no oauth token found for github.com" >&2; exit 1`)
	_, _, err = TokenFromGH(context.Background())
	if err == nil || strings.Contains(err.Error(), "gho_partial") || !strings.Contains(err.Error(), "no oauth token") {
		t.Errorf("got %v", err)
	}

	write(`echo ""`)
	if _, _, err := TokenFromGH(context.Background()); err == nil {
		t.Error("want error for empty token")
	}
}

func TestTokenFromGHPinsAccount(t *testing.T) {
	// gh with the active account $1.
	gh := func(active string) string {
		return `case "$*" in
"config get --host github.com user") echo ` + active + `;;
"auth token --hostname github.com --user "*) echo "gho_$6";;
"auth token --hostname github.com") echo "gho_${GH_TOKEN:-` + active + `}";;
*) exit 9;;
esac`
	}
	// gh before 2.40 knows no --user.
	oldGH := func(tok string) string {
		return `case "$*" in
"config get --host github.com user") echo first;;
"auth token --hostname github.com") echo ` + tok + `;;
*) echo "unknown flag: --user" >&2; exit 1;;
esac`
	}
	for _, tc := range []struct {
		name, env, before, after, want, wantAfter string
	}{
		{"pinned", "", gh("first"), gh("second"), "gho_first", "gho_first"},
		{"old gh", "", oldGH("gho_a"), oldGH("gho_b"), "gho_a", "gho_b"},
		{"env token", "env", gh("first"), gh("first"), "gho_env", "gho_env"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write := fakeGH(t)
			t.Setenv("GH_TOKEN", tc.env)
			write(tc.before)
			tok, read, err := TokenFromGH(context.Background())
			if err != nil || tok != tc.want {
				t.Fatalf("start: got %q %v", tok, err)
			}
			write(tc.after)
			if tok, err = read(context.Background()); err != nil || tok != tc.wantAfter {
				t.Errorf("later: got %q %v", tok, err)
			}
		})
	}
}

// ghLogin is a gh login whose token changes. reads counts the reads.
type ghLogin struct {
	mu    sync.Mutex
	tok   string
	err   error
	reads int
}

func (g *ghLogin) set(tok string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tok, g.err = tok, err
}

func (g *ghLogin) read(context.Context) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reads++
	return g.tok, g.err
}

func (g *ghLogin) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads
}

// age makes the token of the proxy d old.
func (h *harness) age(d time.Duration) {
	t := h.p.github.token
	t.mu.Lock()
	defer t.mu.Unlock()
	t.readAt = time.Now().Add(-d)
}

func TestTokenReadAgainWhenOld(t *testing.T) {
	g := &ghLogin{tok: "gho_second"}
	h := newHarness(t, func(c *Config) { c.ReadToken = g.read })
	last := func() string {
		r := h.up.requests()
		return r[len(r)-1].Header.Get("Authorization")
	}

	// The first request reads it, the next one does not.
	h.get("https://api.github.com/user")
	h.get("https://github.com/cli/cli.git/info/refs?service=git-upload-pack")
	if last() != "Basic "+basicToken("gho_second") || g.count() != 1 {
		t.Errorf("start: got %q after %d reads", last(), g.count())
	}
	g.set("gho_third", nil)
	h.age(tokenMaxAge)
	h.get("https://api.github.com/user")
	if last() != "token gho_third" || g.count() != 2 {
		t.Errorf("old token: got %q after %d reads", last(), g.count())
	}

	// A failed read keeps the token and is not tried again at once.
	g.set("", errors.New("no login"))
	h.age(tokenMaxAge)
	h.get("https://api.github.com/user")
	h.get("https://api.github.com/user")
	if last() != "token gho_third" || g.count() != 3 {
		t.Errorf("failed read: got %q after %d reads", last(), g.count())
	}

	// Every token is scrubbed.
	h.get("https://api.github.com/" + testToken + "/gho_second/gho_third")
	lg := h.log.String()
	if !strings.Contains(lg, "ghproxy: token-error no login") {
		t.Errorf("no token-error line:\n%s", lg)
	}
	if strings.Contains(lg, testToken) || strings.Contains(lg, "gho_second") || strings.Contains(lg, "gho_third") {
		t.Errorf("token in log:\n%s", lg)
	}
}

// only401 makes the upstream answer 401 to every token but good.
func (u *upstream) only401(good string, hits *atomic.Int32) {
	u.hook = func(w http.ResponseWriter, r *http.Request) bool {
		hits.Add(1)
		a := r.Header.Get("Authorization")
		if a == "token "+good || a == "Basic "+basicToken(good) {
			return false
		}
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusUnauthorized)
		return true
	}
}

func TestTokenReadAgainAfter401(t *testing.T) {
	const query = `{"query":"query { viewer { login } }"}`
	for _, tc := range []struct {
		name, method, url, ctype, body string
		want, hits                     int
	}{
		{"rest", "GET", "https://api.github.com/user", "", "", 200, 2},
		{"git", "GET", "https://github.com/o/r.git/info/refs?service=git-upload-pack", "", "", 200, 2},
		{"graphql", "POST", "https://api.github.com/graphql", "application/json", query, 200, 2},
		// The body is streamed, so it cannot be sent again.
		{"stream", "POST", "https://github.com/o/r.git/git-upload-pack", "application/x-git-upload-pack-request", "data", 401, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &ghLogin{tok: "gho_second"}
			h := newHarness(t, func(c *Config) { c.ReadToken = g.read })
			var hits atomic.Int32
			h.up.only401("gho_second", &hits)
			h.age(tokenRetryAge)
			req, _ := http.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
			if tc.ctype != "" {
				req.Header.Set("Content-Type", tc.ctype)
			}
			if code, body := h.do(req); code != tc.want || int(hits.Load()) != tc.hits {
				t.Fatalf("got %d %q after %d requests", code, body, hits.Load())
			}
			if tc.want == 200 {
				if got := string(h.up.requests()[0].Body); got != tc.body {
					t.Errorf("body %q", got)
				}
			}
			// The next request has the new token at once.
			if resp, _ := h.get("https://api.github.com/user"); resp.StatusCode != 200 || g.count() != 1 {
				t.Errorf("next: got %d after %d reads", resp.StatusCode, g.count())
			}
		})
	}
}

func TestDeadLoginPasses401(t *testing.T) {
	g := &ghLogin{tok: testToken}
	h := newHarness(t, func(c *Config) { c.ReadToken = g.read })
	var hits atomic.Int32
	h.up.only401("gho_other", &hits)
	h.age(tokenRetryAge)
	for range 3 {
		if resp, _ := h.get("https://api.github.com/user"); resp.StatusCode != 401 {
			t.Fatalf("got %d", resp.StatusCode)
		}
	}
	if hits.Load() != 3 || g.count() != 1 {
		t.Errorf("%d requests, %d reads", hits.Load(), g.count())
	}
}

func TestTokenOneReadAtATime(t *testing.T) {
	// The token lock guards reads too.
	reads := 0
	h := newHarness(t, func(c *Config) {
		c.ReadToken = func(ctx context.Context) (string, error) {
			reads++
			time.Sleep(10 * time.Millisecond)
			return "gho_second", ctx.Err()
		}
	})
	// The requests are cancelled, the read is not.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://api.github.com/user", nil)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { h.p.github.RoundTrip(req) })
	}
	wg.Wait()
	if tok := h.p.github.token.tok; tok != "gho_second" || reads != 1 {
		t.Errorf("got %q after %d reads", tok, reads)
	}
}
