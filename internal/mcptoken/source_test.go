package mcptoken

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"stillsuit/internal/mcptoken/fakeoauth"
)

func isLoggedOut(err error) bool {
	var lo *LoggedOutError
	return errors.As(err, &lo) && errors.Is(err, ErrLoggedOut)
}

func refreshReason(err error) string {
	var re *RefreshError
	if errors.As(err, &re) {
		return re.Reason
	}
	return ""
}

func TestTokenFromFile(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	s := e.source()
	if a := e.mustToken(s); a != tok.AccessToken {
		t.Errorf("Token = %s", a)
	}
	if n := e.fake.Counts().Refreshes; n != 0 {
		t.Errorf("%d refreshes", n)
	}
	for _, x := range []string{tok.AccessToken, tok.RefreshToken} {
		if !e.scrubbed[x] {
			t.Errorf("%s not given to the scrubber", x)
		}
	}
	if e.log.String() != "" {
		t.Errorf("log %q", e.log.String())
	}
}

// The token is used until 5 minutes before expires_at, then refreshed.
func TestTokenMargin(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	s := e.source()
	e.advance(55 * time.Minute)
	if a := e.mustToken(s); a != tok.AccessToken {
		t.Fatalf("Token with 5 minutes left = %s", a)
	}
	e.advance(time.Second)
	a := e.mustToken(s)
	if a == tok.AccessToken || !e.fake.Valid(a) {
		t.Fatalf("Token after the margin = %s", a)
	}
	if n := e.fake.Counts().Refreshes; n != 1 {
		t.Errorf("%d refreshes", n)
	}
	f := e.read()
	wantExp := testStart.Add(55*time.Minute + time.Second + time.Hour)
	if f.AccessToken != a || !f.ExpiresAt.Equal(wantExp) || f.LoginAt != tok.LoginAt || f.ClientID != tok.ClientID {
		t.Errorf("file = %+v", f)
	}
	if want := "mcp: refresh atlassian ok expires " + wantExp.Format(time.RFC3339) + "\n"; e.log.String() != want {
		t.Errorf("log %q, want %q", e.log.String(), want)
	}
	reqs := e.fake.Requests()
	r := reqs[len(reqs)-1]
	if r.GrantType != "refresh_token" || r.Resource != testResource || r.ClientID != tok.ClientID || r.AuthStyle != "none" {
		t.Errorf("request = %+v", r)
	}
	if !e.scrubbed[a] || !e.scrubbed[f.RefreshToken] {
		t.Error("new tokens not given to the scrubber")
	}
	// The new token is used from memory.
	if b := e.mustToken(s); b != a || e.fake.Counts().Refreshes != 1 {
		t.Errorf("Token = %s", b)
	}
	e.checkNoLeak()
}

// A token without a resource sends none.
func TestRefreshNoResource(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	tok.Resource = ""
	e.save(tok)
	e.advance(time.Hour)
	e.mustToken(e.source())
	reqs := e.fake.Requests()
	if r := reqs[len(reqs)-1]; r.HasResource {
		t.Errorf("request = %+v", r)
	}
}

// Another session renewed the token: the session takes it and does not
// refresh.
func TestTokenRenewedByOther(t *testing.T) {
	e := newEnv(t)
	e.login()
	s1, s2 := e.source(), e.source()
	e.mustToken(s1)
	e.advance(56 * time.Minute)
	a2 := e.mustToken(s2)
	if e.fake.Counts().Refreshes != 1 {
		t.Fatalf("%d refreshes", e.fake.Counts().Refreshes)
	}
	if a1 := e.mustToken(s1); a1 != a2 {
		t.Errorf("s1 = %s, s2 = %s", a1, a2)
	}
	if n := e.fake.Counts().Refreshes; n != 1 {
		t.Errorf("%d refreshes", n)
	}
}

// Another token in the file with less than 5 minutes left is refreshed.
func TestTokenOtherButExpiring(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	s := e.source()
	e.mustToken(s)
	e.advance(56 * time.Minute)
	other := tok
	other.AccessToken, other.RefreshToken = e.fake.Issue(tok.ClientID, testResource)
	other.ExpiresAt = e.clock().Add(4 * time.Minute)
	e.save(other)
	a := e.mustToken(s)
	if a == other.AccessToken || e.fake.Counts().Refreshes != 1 {
		t.Errorf("Token = %s, %d refreshes", a, e.fake.Counts().Refreshes)
	}
	if reqs := e.fake.Requests(); len(reqs) != 1 {
		t.Errorf("requests %+v", reqs)
	}
}

// Rotation: a new refresh token replaces the old one. Without one the old
// one stays.
func TestRotation(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	s := e.source()
	e.advance(time.Hour)
	e.mustToken(s)
	f := e.read()
	if f.RefreshToken == tok.RefreshToken || f.RefreshToken == "" {
		t.Fatalf("refresh token not rotated: %s", f.RefreshToken)
	}

	e.fake.Set(func(sw *fakeoauth.Switches) { sw.NoRotate = true })
	e.advance(time.Hour)
	a := e.mustToken(s)
	g := e.read()
	if g.RefreshToken != f.RefreshToken || g.AccessToken != a {
		t.Errorf("file = %+v, want refresh token %s", g, f.RefreshToken)
	}
	e.advance(time.Hour)
	if b := e.mustToken(s); b == a {
		t.Error("no refresh with the kept refresh token")
	}
	e.checkNoLeak()
}

func TestRefreshScope(t *testing.T) {
	e := newEnv(t)
	e.login()
	s := e.source()
	e.advance(time.Hour)
	e.mustToken(s)
	if f := e.read(); f.Scope != "read write" {
		t.Errorf("scope without answer = %q", f.Scope)
	}
	e.fake.Set(func(sw *fakeoauth.Switches) { sw.Scope = "a b c" })
	e.advance(time.Hour)
	e.mustToken(s)
	if f := e.read(); f.Scope != "a b c" {
		t.Errorf("scope = %q", f.Scope)
	}
}

// A refresh answer without expires_in gives a token without expiry.
func TestRefreshNoExpiry(t *testing.T) {
	e := newEnv(t)
	e.login()
	s := e.source()
	e.fake.Set(func(sw *fakeoauth.Switches) { sw.NoExpiry = true })
	e.advance(time.Hour)
	a := e.mustToken(s)
	if f := e.read(); !f.ExpiresAt.IsZero() {
		t.Errorf("expires_at = %v", f.ExpiresAt)
	}
	if e.log.String() != "mcp: refresh atlassian ok no-expiry\n" {
		t.Errorf("log %q", e.log.String())
	}
	// Used until the server rejects it.
	e.advance(1000 * time.Hour)
	if b := e.mustToken(s); b != a || e.fake.Counts().Refreshes != 1 {
		t.Errorf("Token = %s", b)
	}
}

// A rejected grant logs the server out in this session.
func TestRejectedGrant(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		code   string
		reason string
	}{
		"invalid_grant 400": {400, "invalid_grant", "invalid_grant"},
		"invalid_grant 200": {200, "invalid_grant", "invalid_grant"},
		"400":               {400, "", "http-400"},
		"401":               {401, "", "http-401"},
		"invalid_client":    {401, "invalid_client", "invalid_client"},
		"invalid_request":   {400, "invalid_request", "invalid_request"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.login()
			s := e.source()
			e.fake.Set(func(sw *fakeoauth.Switches) { sw.TokenStatus, sw.TokenError = tc.status, tc.code })
			e.advance(time.Hour)
			_, err := e.token(s)
			if !isLoggedOut(err) {
				t.Fatalf("Token = %v", err)
			}
			if err.Error() != "mcp server atlassian is logged out, run `stillsuit login mcp atlassian`" {
				t.Errorf("err = %v", err)
			}
			if want := "mcp: refresh atlassian fail " + tc.reason + "\n"; e.log.String() != want {
				t.Errorf("log %q", e.log.String())
			}
			// No refresh per request while logged out.
			e.fake.Set(func(sw *fakeoauth.Switches) { sw.TokenStatus = 0 })
			if _, err := e.token(s); !isLoggedOut(err) || e.fake.Counts().Refreshes != 1 {
				t.Errorf("Token = %v, %d refreshes", err, e.fake.Counts().Refreshes)
			}
			e.checkNoLeak(err.Error())
		})
	}
}

// A refresh token the server no longer knows is a rejected grant.
func TestRevokedRefreshToken(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	s := e.source()
	e.fake.RevokeRefresh(tok.RefreshToken)
	e.advance(time.Hour)
	if _, err := e.token(s); !isLoggedOut(err) {
		t.Errorf("Token = %v", err)
	}
	e.checkNoLeak()
}

// Other failures fail only the current request.
func TestRefreshTransient(t *testing.T) {
	for name, tc := range map[string]struct {
		set    func(*fakeoauth.Switches)
		reason string
	}{
		"503":       {func(sw *fakeoauth.Switches) { sw.TokenStatus = 503 }, "http-503"},
		"500 code":  {func(sw *fakeoauth.Switches) { sw.TokenStatus, sw.TokenError = 500, "server_error" }, "server_error"},
		"302":       {func(sw *fakeoauth.Switches) { sw.TokenStatus = 302 }, "http-302"},
		"bad code":  {func(sw *fakeoauth.Switches) { sw.TokenStatus, sw.TokenError = 502, "a b" }, "http-502"},
		"no access": {func(sw *fakeoauth.Switches) { sw.NoAccessToken = true }, "bad-answer"},
		"long code": {func(sw *fakeoauth.Switches) { sw.TokenStatus, sw.TokenError = 503, strings.Repeat("x", 41) }, "http-503"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			tok := e.login()
			s := e.source()
			e.fake.Set(tc.set)
			e.advance(time.Hour)
			_, err := e.token(s)
			if refreshReason(err) != tc.reason {
				t.Fatalf("Token = %v", err)
			}
			if want := "mcp: refresh atlassian fail " + tc.reason + "\n"; e.log.String() != want {
				t.Errorf("log %q", e.log.String())
			}
			if f := e.read(); f.AccessToken != tok.AccessToken {
				t.Error("file changed")
			}
			e.checkNoLeak(err.Error())
			// The next request tries again.
			e.fake.Set(func(sw *fakeoauth.Switches) { *sw = fakeoauth.Switches{} })
			if _, err := e.token(s); err != nil || e.fake.Counts().Refreshes != 2 {
				t.Errorf("Token = %v, %d refreshes", err, e.fake.Counts().Refreshes)
			}
		})
	}
}

func TestRefreshNetworkError(t *testing.T) {
	e := newEnv(t)
	e.login()
	s := e.source()
	e.fake.Close()
	e.advance(time.Hour)
	_, err := e.token(s)
	if refreshReason(err) != "network" || err.Error() != "mcp server atlassian: refresh failed: network" {
		t.Fatalf("Token = %v", err)
	}
	if e.log.String() != "mcp: refresh atlassian fail network\n" {
		t.Errorf("log %q", e.log.String())
	}
	if _, err := e.token(s); refreshReason(err) != "network" {
		t.Errorf("second Token = %v", err)
	}
	e.checkNoLeak(err.Error())
}

func TestRefreshTimeout(t *testing.T) {
	e := newEnv(t)
	e.login()
	s := e.source()
	s.cfg.RefreshTimeout = 50 * time.Millisecond
	e.fake.Set(func(sw *fakeoauth.Switches) { sw.TokenDelay = 300 * time.Millisecond })
	e.advance(time.Hour)
	if _, err := e.token(s); refreshReason(err) != "network" {
		t.Errorf("Token = %v", err)
	}
}

// A client secret goes in the header or in the form, as the
// token_endpoint_auth_method of the file says.
func TestRefreshClientSecret(t *testing.T) {
	for method, styles := range map[string][]string{
		"client_secret_basic": {"basic"},
		"client_secret_post":  {"post"},
	} {
		t.Run(method, func(t *testing.T) {
			e := newEnv(t)
			e.fake.Set(func(sw *fakeoauth.Switches) { sw.Secret, sw.AuthMethod = true, method })
			tok := e.login()
			if tok.ClientSecret == "" || tok.AuthMethod != method {
				t.Fatalf("secret %q, method %q", tok.ClientSecret, tok.AuthMethod)
			}
			s := e.source()
			e.advance(time.Hour)
			e.mustToken(s)
			var got []string
			for _, r := range e.fake.Requests() {
				got = append(got, r.AuthStyle)
			}
			if strings.Join(got, ",") != strings.Join(styles, ",") {
				t.Errorf("auth styles %v, want %v", got, styles)
			}
			if !e.scrubbed[tok.ClientSecret] {
				t.Error("secret not given to the scrubber")
			}
			e.checkNoLeak()
		})
	}
}

// A 401 on the token from the refresh after a 401 logs the server out.
func TestRejectRefreshedToken(t *testing.T) {
	e := newEnv(t)
	e.login()
	s := e.source()
	a := e.mustToken(s)
	s.Reject(a)
	b := e.mustToken(s)
	if b == a || e.fake.Counts().Refreshes != 1 {
		t.Fatalf("Token after 401 = %s", b)
	}
	s.Reject(b)
	if _, err := e.token(s); !isLoggedOut(err) {
		t.Fatalf("Token = %v", err)
	}
	if n := e.fake.Counts().Refreshes; n != 1 {
		t.Errorf("%d refreshes", n)
	}
}

// A 401 on a token read from the file after a 401 logs the server out.
func TestRejectTokenFromFile(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	s := e.source()
	a := e.mustToken(s)
	s.Reject(a)
	// Another session refreshed in the meantime.
	other := tok
	other.AccessToken, other.RefreshToken = e.fake.Issue(tok.ClientID, testResource)
	e.save(other)
	if b := e.mustToken(s); b != other.AccessToken || e.fake.Counts().Refreshes != 0 {
		t.Fatalf("Token = %s", b)
	}
	s.Reject(other.AccessToken)
	if _, err := e.token(s); !isLoggedOut(err) {
		t.Errorf("Token = %v", err)
	}
}

// A 401 when the file still holds the rejected token refreshes.
func TestRejectSameTokenInFile(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	s := e.source()
	s.Reject(e.mustToken(s))
	if b := e.mustToken(s); b == tok.AccessToken || e.fake.Counts().Refreshes != 1 {
		t.Errorf("Token = %s", b)
	}
}

// A passed request resets the count, and so does a refresh for the margin.
func TestRejectAfterAccept(t *testing.T) {
	e := newEnv(t)
	e.login()
	s := e.source()
	s.Reject(e.mustToken(s))
	b := e.mustToken(s)
	s.Accept(b)
	s.Reject(b)
	c, err := e.token(s)
	if err != nil || c == b {
		t.Fatalf("Token = %s, %v", c, err)
	}
	e.advance(time.Hour)
	d := e.mustToken(s)
	s.Reject(d)
	if _, err := e.token(s); err != nil {
		t.Errorf("Token after margin refresh and 401 = %v", err)
	}
}

// A 401 on a token that is no longer in use counts once or not at all.
func TestRejectStale(t *testing.T) {
	e := newEnv(t)
	e.login()
	s := e.source()
	a := e.mustToken(s)
	s.Reject("not-in-use")
	s.Reject("")
	if b := e.mustToken(s); b != a {
		t.Fatalf("Token = %s", b)
	}
	// Two requests with a got a 401.
	s.Reject(a)
	s.Reject(a)
	b := e.mustToken(s)
	s.Reject(a)
	if c := e.mustToken(s); c != b {
		t.Errorf("Token = %s, want %s", c, b)
	}
}

// Without a refresh token the first 401 logs the server out, and so does
// the margin.
func TestNoRefreshToken(t *testing.T) {
	t.Run("401", func(t *testing.T) {
		e := newEnv(t)
		e.fake.Set(func(sw *fakeoauth.Switches) { sw.NoRefreshToken = true })
		e.login()
		s := e.source()
		s.Reject(e.mustToken(s))
		if _, err := e.token(s); !isLoggedOut(err) {
			t.Errorf("Token = %v", err)
		}
	})
	t.Run("margin", func(t *testing.T) {
		e := newEnv(t)
		e.fake.Set(func(sw *fakeoauth.Switches) { sw.NoRefreshToken = true })
		e.login()
		s := e.source()
		e.advance(time.Hour)
		if _, err := e.token(s); !isLoggedOut(err) {
			t.Errorf("Token = %v", err)
		}
		if e.log.String() != "mcp: refresh atlassian fail no-refresh-token\n" {
			t.Errorf("log %q", e.log.String())
		}
		if n := e.fake.Counts().Refreshes; n != 0 {
			t.Errorf("%d refreshes", n)
		}
	})
}

// A newer login_at ends the logged out state. A token with 5 minutes left
// is used as is, an older one is refreshed.
func TestRecoverByLogin(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	s := e.source()
	e.fake.RevokeRefresh(tok.RefreshToken)
	e.advance(time.Hour)
	if _, err := e.token(s); !isLoggedOut(err) {
		t.Fatalf("Token = %v", err)
	}
	// The same login_at does not count.
	same := tok
	same.AccessToken, same.RefreshToken = e.fake.Issue(tok.ClientID, testResource)
	same.ExpiresAt = e.clock().Add(time.Hour)
	e.save(same)
	if _, err := e.token(s); !isLoggedOut(err) {
		t.Fatalf("Token with the same login_at = %v", err)
	}
	e.advance(time.Minute)
	fresh := e.login()
	if a := e.mustToken(s); a != fresh.AccessToken {
		t.Fatalf("Token after login = %s", a)
	}
	if n := e.fake.Counts().Refreshes; n != 1 {
		t.Errorf("%d refreshes", n)
	}

	// Logged out again, then a login whose token is about to expire.
	s.Reject(fresh.AccessToken)
	e.fake.Revoke(fresh.AccessToken)
	e.fake.RevokeRefresh(fresh.RefreshToken)
	if _, err := e.token(s); !isLoggedOut(err) {
		t.Fatalf("Token = %v", err)
	}
	e.advance(time.Minute)
	old := e.login()
	old.ExpiresAt = e.clock().Add(time.Minute)
	e.save(old)
	a := e.mustToken(s)
	if a == old.AccessToken || !e.fake.Valid(a) {
		t.Errorf("Token = %s", a)
	}
}

// A new login during a session replaces the tokens even when the old ones
// still work.
func TestNewLoginDuringSession(t *testing.T) {
	e := newEnv(t)
	e.login()
	s := e.source()
	e.mustToken(s)
	e.advance(time.Minute)
	n := e.login()
	e.advance(time.Hour)
	// The new login's token is about to expire, so it is refreshed with
	// the new refresh token.
	a := e.mustToken(s)
	reqs := e.fake.Requests()
	if !e.fake.Valid(a) || reqs[len(reqs)-1].ClientID != n.ClientID {
		t.Errorf("refresh with %+v", reqs)
	}
}

// A deleted token file ends the session's login at the next refresh.
func TestDeletedFile(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	s := e.source()
	e.mustToken(s)
	if err := os.Remove(e.store.Path(testName)); err != nil {
		t.Fatal(err)
	}
	if a := e.mustToken(s); a != tok.AccessToken {
		t.Errorf("Token = %s", a)
	}
	e.advance(time.Hour)
	if _, err := e.token(s); !isLoggedOut(err) {
		t.Errorf("Token = %v", err)
	}
	if e.log.String() != "mcp: refresh atlassian fail no-login\n" {
		t.Errorf("log %q", e.log.String())
	}
	e.advance(time.Minute)
	n := e.login()
	if a := e.mustToken(s); a != n.AccessToken {
		t.Errorf("Token after login = %s", a)
	}
}

// Without a login at start, a later login repairs the session.
func TestNoLoginAtStart(t *testing.T) {
	e := newEnv(t)
	s := e.source()
	if _, err := e.token(s); !isLoggedOut(err) {
		t.Fatalf("Token = %v", err)
	}
	tok := e.login()
	if a := e.mustToken(s); a != tok.AccessToken {
		t.Errorf("Token = %s", a)
	}
}

// Inside one session only one refresh runs at a time.
func TestOneRefreshAtATime(t *testing.T) {
	e := newEnv(t)
	e.login()
	s := e.source()
	e.fake.Set(func(sw *fakeoauth.Switches) { sw.TokenDelay = 100 * time.Millisecond })
	e.advance(time.Hour)
	var wg sync.WaitGroup
	got := make([]string, 8)
	errs := make([]error, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = s.Token(context.Background())
		}()
	}
	wg.Wait()
	for i := range got {
		if errs[i] != nil || got[i] != got[0] {
			t.Errorf("%d: %s, %v", i, got[i], errs[i])
		}
	}
	if n := e.fake.Counts().Refreshes; n != 1 {
		t.Errorf("%d refreshes", n)
	}
}

// A request that waits for another one's refresh gives up with its ctx.
func TestTokenWaitCanceled(t *testing.T) {
	e := newEnv(t)
	e.login()
	s := e.source()
	e.fake.Set(func(sw *fakeoauth.Switches) { sw.TokenDelay = 300 * time.Millisecond })
	e.advance(time.Hour)
	done := make(chan struct{})
	go func() {
		s.Token(context.Background())
		close(done)
	}()
	defer func() { <-done }()
	time.Sleep(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := s.Token(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Token = %v", err)
	}
}

// A refresh whose file write fails still gives the token to this session.
// The file keeps the spent refresh token, so the next refresh is rejected
// and the server counts as logged out.
func TestRefreshWriteFails(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores the dir mode")
	}
	e := newEnv(t)
	tok := e.login()
	s := e.source()
	e.advance(time.Hour)
	if err := os.Chmod(e.store.Dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(e.store.Dir, 0o700) })
	a := e.mustToken(s)
	if !e.fake.Valid(a) || !strings.Contains(e.log.String(), "mcp: write atlassian fail: ") {
		t.Errorf("Token = %s, log %q", a, e.log.String())
	}
	if f := e.read(); f.AccessToken != tok.AccessToken {
		t.Fatal("file written")
	}
	e.advance(time.Hour)
	if _, err := e.token(s); !isLoggedOut(err) {
		t.Errorf("second Token = %v", err)
	}
	if !strings.HasSuffix(e.log.String(), "mcp: refresh atlassian fail invalid_grant\n") {
		t.Errorf("log %q", e.log.String())
	}
	e.checkNoLeak()
}

// A form-encoded token answer with expires_in fails the refresh.
func TestRefreshFormAnswer(t *testing.T) {
	e := newEnv(t)
	e.login()
	before, err := os.ReadFile(e.store.Path(testName))
	if err != nil {
		t.Fatal(err)
	}
	s := e.source()
	e.fake.Set(func(sw *fakeoauth.Switches) { sw.FormAnswer, sw.ExpiresIn = true, 600 })
	e.advance(time.Hour)
	if _, err := e.token(s); refreshReason(err) != "bad-answer" {
		t.Fatalf("Token = %v", err)
	}
	if e.log.String() != "mcp: refresh atlassian fail bad-answer\n" {
		t.Errorf("log %q", e.log.String())
	}
	if after, _ := os.ReadFile(e.store.Path(testName)); string(after) != string(before) {
		t.Error("file changed")
	}
}
