package mcptoken

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Margin is the time before expires_at when a session stops using an
// access token and refreshes it.
const Margin = 5 * time.Minute

// defaultRefreshTimeout bounds one refresh request.
const defaultRefreshTimeout = 30 * time.Second

// ErrLoggedOut means the server counts as logged out in this session. A
// *LoggedOutError wraps it.
var ErrLoggedOut = errors.New("logged out")

// LoggedOutError means the server counts as logged out in this session.
// It wraps ErrLoggedOut.
type LoggedOutError struct {
	Name string
}

func (e *LoggedOutError) Error() string {
	return fmt.Sprintf("mcp server %s is logged out, run `stillsuit login mcp %s`", e.Name, e.Name)
}

func (e *LoggedOutError) Unwrap() error { return ErrLoggedOut }

// RefreshError means a refresh failed for this request only. The next
// request tries again. Its text holds no token, secret or code.
type RefreshError struct {
	Name string
	// Reason is the short word of the log line.
	Reason string
}

func (e *RefreshError) Error() string {
	return fmt.Sprintf("mcp server %s: refresh failed: %s", e.Name, e.Reason)
}

// SourceConfig is the input to NewSource.
type SourceConfig struct {
	// Name and URL are the config entry of the server.
	Name string
	URL  string
	// Store holds the token file and the lock.
	Store Store
	// Client sends the refresh. NewClient builds it.
	Client *http.Client
	// Log gets one line per refresh. nil drops them.
	Log io.Writer
	// OnSecret gets each access token, refresh token and client secret
	// the source holds, for the log scrubber. nil drops them.
	OnSecret func(string)
	// Now is the clock. Default time.Now.
	Now func() time.Time
	// RefreshTimeout bounds one refresh request. Zero means 30 seconds.
	RefreshTimeout time.Duration
}

// Source hands out the access token of one server in one session. It
// keeps the token in memory and refreshes it under the lock of the token
// file. See "Refresh" in docs/spec/mcp.md. It is safe for concurrent use.
type Source struct {
	cfg SourceConfig
	// sem lets only one Token call at a time read the file or refresh.
	// Other requests wait for it.
	sem chan struct{}

	mu     sync.Mutex
	loaded bool
	// tok is the last file content the source took. tok.AccessToken is the
	// token in use, or the one last rejected.
	tok Token
	// access is the token to hand out. It is empty when it was rejected.
	access string
	// rejected is true after an upstream 401, until a token passes or a
	// new login comes. A 401 on the next token then logs out.
	rejected  bool
	loggedOut bool
	// loggedOutAt is the login_at of the file when the server was logged
	// out. Only a newer login_at ends that state.
	loggedOutAt time.Time
}

// NewSource returns the token source of one server. It reads the token
// file on the first call to Token.
func NewSource(cfg SourceConfig) *Source {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.RefreshTimeout == 0 {
		cfg.RefreshTimeout = defaultRefreshTimeout
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{}
	}
	return &Source{cfg: cfg, sem: make(chan struct{}, 1)}
}

// load reads the token file and takes its tokens. After an error the
// server counts as logged out, and a later login repairs it.
func (s *Source) load() error {
	t, err := s.cfg.Store.Read(s.cfg.Name, s.cfg.URL)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loaded = true
	if err != nil {
		s.loggedOut = true
		return err
	}
	s.takeLocked(t)
	s.access = t.AccessToken
	return nil
}

// Token returns the access token for one upstream request. It refreshes
// the token when it is missing, was rejected or has less than Margin left.
// The error is a *LoggedOutError, a *RefreshError or the error of the lock
// wait or of ctx.
func (s *Source) Token(ctx context.Context) (string, error) {
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-s.sem }()

	s.mu.Lock()
	loaded := s.loaded
	s.mu.Unlock()
	if !loaded {
		if err := s.load(); err != nil {
			return "", s.loggedOutErr()
		}
	}

	s.mu.Lock()
	if s.loggedOut {
		since := s.loggedOutAt
		s.mu.Unlock()
		t, err := s.cfg.Store.Read(s.cfg.Name, s.cfg.URL)
		if err != nil || !t.LoginAt.After(since) {
			return "", s.loggedOutErr()
		}
		s.mu.Lock()
		s.loggedOut = false
		s.rejected = false
		s.takeLocked(t)
		if s.fresh(t.ExpiresAt) {
			s.access = t.AccessToken
			s.mu.Unlock()
			return t.AccessToken, nil
		}
		s.access = ""
	}
	if s.access != "" && s.fresh(s.tok.ExpiresAt) {
		a := s.access
		s.mu.Unlock()
		return a, nil
	}
	if s.access != "" {
		// A refresh for the margin. The token in use passed, so a 401 on
		// the next one counts as the first.
		s.rejected = false
	}
	s.mu.Unlock()
	return s.renew(ctx)
}

// renew takes the lock, reads the file again and refreshes unless another
// process already did.
func (s *Source) renew(ctx context.Context) (string, error) {
	lock, err := s.cfg.Store.lock(ctx, s.cfg.Name)
	if err != nil {
		if errors.Is(err, ErrLockTimeout) {
			s.logf("mcp: refresh %s fail lock-timeout", s.cfg.Name)
		}
		return "", err
	}
	defer unlock(lock)

	t, err := s.cfg.Store.Read(s.cfg.Name, s.cfg.URL)
	s.mu.Lock()
	held := s.tok
	if err != nil {
		s.markLoggedOutLocked(held.LoginAt)
		s.mu.Unlock()
		s.logf("mcp: refresh %s fail no-login", s.cfg.Name)
		return "", s.loggedOutErr()
	}
	if t.LoginAt.After(held.LoginAt) {
		// A new login. Its token gets a fresh start.
		s.rejected = false
	}
	s.takeLocked(t)
	if (t.AccessToken != held.AccessToken || t.LoginAt.After(held.LoginAt)) && s.fresh(t.ExpiresAt) {
		// Another session or a login renewed the token.
		s.access = t.AccessToken
		s.mu.Unlock()
		return t.AccessToken, nil
	}
	if t.RefreshToken == "" {
		s.markLoggedOutLocked(t.LoginAt)
		s.mu.Unlock()
		s.logf("mcp: refresh %s fail no-refresh-token", s.cfg.Name)
		return "", s.loggedOutErr()
	}
	s.mu.Unlock()

	rctx, cancel := context.WithTimeout(ctx, s.cfg.RefreshTimeout)
	defer cancel()
	nt, fail := refresh(rctx, s.cfg.Client, t, s.cfg.Now())
	if fail != nil {
		s.logf("mcp: refresh %s fail %s", s.cfg.Name, fail.reason)
		if fail.rejected {
			s.mu.Lock()
			s.markLoggedOutLocked(t.LoginAt)
			s.mu.Unlock()
			return "", s.loggedOutErr()
		}
		return "", &RefreshError{Name: s.cfg.Name, Reason: fail.reason}
	}

	t = nt
	s.mu.Lock()
	s.takeLocked(t)
	s.access = t.AccessToken
	s.mu.Unlock()
	if t.ExpiresAt.IsZero() {
		s.logf("mcp: refresh %s ok no-expiry", s.cfg.Name)
	} else {
		s.logf("mcp: refresh %s ok expires %s", s.cfg.Name, t.ExpiresAt.UTC().Format(time.RFC3339))
	}
	if err := s.cfg.Store.write(s.cfg.Name, t); err != nil {
		// The token works in this session. The next refresh reads the old
		// refresh token from the file. A server that rotates refresh
		// tokens rejects it, and the server counts as logged out.
		s.logf("mcp: write %s fail: %s", s.cfg.Name, s.scrub(unwrapPath(err).Error(), t))
	}
	return t.AccessToken, nil
}

// Reject reports an upstream 401 on token. It drops the token, so the next
// request reads the file again and refreshes. A 401 on the token after a
// 401, or a 401 without a refresh token, logs the server out. A token
// that is no longer in use is ignored.
func (s *Source) Reject(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loggedOut || token == "" || token != s.access {
		return
	}
	if s.rejected || s.tok.RefreshToken == "" {
		s.markLoggedOutLocked(s.tok.LoginAt)
		return
	}
	s.rejected = true
	s.access = ""
}

// Accept reports an upstream answer other than 401 on token. The next 401
// then counts as the first again.
func (s *Source) Accept(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token != "" && token == s.access {
		s.rejected = false
	}
}

func (s *Source) markLoggedOutLocked(loginAt time.Time) {
	s.loggedOut = true
	s.loggedOutAt = loginAt
	s.access = ""
	s.rejected = false
}

// takeLocked keeps the file content t and hands its secrets to the log
// scrubber. It does not change the token to hand out.
func (s *Source) takeLocked(t Token) {
	s.tok = t
	if s.cfg.OnSecret != nil {
		for _, x := range t.secrets() {
			if x != "" {
				s.cfg.OnSecret(x)
			}
		}
	}
}

// fresh tells whether a token with this expiry has at least Margin left.
// A token without expiry is used until the server rejects it.
func (s *Source) fresh(expiresAt time.Time) bool {
	return expiresAt.IsZero() || expiresAt.Sub(s.cfg.Now()) >= Margin
}

func (s *Source) loggedOutErr() error {
	return &LoggedOutError{Name: s.cfg.Name}
}

func (s *Source) logf(format string, args ...any) {
	if s.cfg.Log != nil {
		fmt.Fprintf(s.cfg.Log, format+"\n", args...)
	}
}

// scrub drops the secrets of t from text, as a second guard.
func (s *Source) scrub(text string, t Token) string {
	for _, x := range t.secrets() {
		if x != "" {
			text = strings.ReplaceAll(text, x, "[redacted]")
		}
	}
	return text
}
