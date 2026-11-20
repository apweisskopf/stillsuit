package mcptoken

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"stillsuit/internal/mcptoken/fakeoauth"
)

const (
	testName     = "atlassian"
	testURL      = "https://mcp.example.com/v2/mcp"
	testResource = "https://mcp.example.com/v2/mcp"
)

var testStart = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

// syncBuffer is a bytes.Buffer that is safe for concurrent use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// env is a token store in a temp home with a fake authorization server
// and a clock that tests move.
type env struct {
	t     *testing.T
	fake  *fakeoauth.Server
	home  string
	store Store
	warn  *syncBuffer
	log   *syncBuffer

	mu  sync.Mutex
	now time.Time
	// secrets are all secrets the tests saw, to check that none leaks.
	secrets []string
	// scrubbed are the values the sources gave to OnSecret.
	scrubbed map[string]bool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	home := t.TempDir()
	e := &env{
		t:        t,
		fake:     fakeoauth.New(t),
		home:     home,
		warn:     &syncBuffer{},
		log:      &syncBuffer{},
		now:      testStart,
		scrubbed: map[string]bool{},
	}
	e.store = Store{Dir: Dir(home), Home: home, Warn: e.warn, LockWait: 2 * time.Second, LockPoll: 5 * time.Millisecond}
	return e
}

func (e *env) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
}

func (e *env) remember(xs ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, x := range xs {
		if x != "" {
			e.secrets = append(e.secrets, x)
		}
	}
}

// login writes a token file as a login would, with a token that expires
// in one hour.
func (e *env) login() Token {
	e.t.Helper()
	id, secret := e.fake.Register("http://127.0.0.1:1/callback")
	a, r := e.fake.Issue(id, testResource)
	t := Token{
		ServerURL:     testURL,
		Resource:      testResource,
		Issuer:        e.fake.URL(),
		TokenEndpoint: e.fake.TokenEndpoint(),
		ClientID:      id,
		ClientSecret:  secret,
		AuthMethod:    e.fake.AuthMethod(id),
		AccessToken:   a,
		RefreshToken:  r,
		ExpiresAt:     e.clock().Add(time.Hour),
		Scope:         "read write",
		LoginAt:       e.clock(),
	}
	e.save(t)
	return t
}

func (e *env) save(t Token) {
	e.t.Helper()
	e.remember(t.secrets()...)
	if err := e.store.Save(context.Background(), testName, t); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) read() Token {
	e.t.Helper()
	t, err := e.store.Read(testName, testURL)
	if err != nil {
		e.t.Fatal(err)
	}
	e.remember(t.secrets()...)
	return t
}

func (e *env) client() HTTPConfig {
	return HTTPConfig{Roots: e.fake.Roots()}
}

func (e *env) source() *Source {
	e.t.Helper()
	c, err := NewClient(e.client())
	if err != nil {
		e.t.Fatal(err)
	}
	return NewSource(SourceConfig{
		Name:   testName,
		URL:    testURL,
		Store:  e.store,
		Client: c,
		Log:    e.log,
		Now:    e.clock,
		OnSecret: func(x string) {
			e.mu.Lock()
			e.scrubbed[x] = true
			e.mu.Unlock()
		},
	})
}

// token calls Token and remembers the result.
func (e *env) token(s *Source) (string, error) {
	e.t.Helper()
	a, err := s.Token(context.Background())
	e.remember(a)
	return a, err
}

func (e *env) mustToken(s *Source) string {
	e.t.Helper()
	a, err := e.token(s)
	if err != nil {
		e.t.Fatalf("Token: %v", err)
	}
	return a
}

// checkNoLeak fails when a secret is in the log, the warnings or text.
func (e *env) checkNoLeak(texts ...string) {
	e.t.Helper()
	e.mu.Lock()
	secrets := append([]string(nil), e.secrets...)
	e.mu.Unlock()
	all := append([]string{e.log.String(), e.warn.String()}, texts...)
	for _, x := range secrets {
		for _, text := range all {
			if strings.Contains(text, x) {
				e.t.Errorf("secret %q leaked into %q", x, text)
			}
		}
	}
	for _, text := range all {
		for _, p := range []string{"fake-access-", "fake-refresh-", "fake-secret-", "fake-code-"} {
			if strings.Contains(text, p) {
				e.t.Errorf("a %s value leaked into %q", p, text)
			}
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
