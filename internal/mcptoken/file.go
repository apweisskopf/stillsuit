// Package mcptoken keeps the OAuth tokens of the remote MCP servers on the
// host. It reads and writes the token file of each server, takes the
// refresh lock and refreshes the access token. It also builds the HTTP
// client for the server and its authorization server. See
// docs/spec/mcp.md.
package mcptoken

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"stillsuit/internal/filelock"
	"stillsuit/internal/session"
)

// fileVersion is the version of the token file format.
const fileVersion = 1

// DefaultLockWait is how long a refresh or a login waits for the lock.
const DefaultLockWait = 60 * time.Second

// defaultLockPoll is the pause between two tries to take the lock.
const defaultLockPoll = 50 * time.Millisecond

// ErrNoLogin means there is no usable login for a server. A *NoLoginError
// wraps it.
var ErrNoLogin = errors.New("no login")

// ErrLockTimeout means the lock wait ran out.
var ErrLockTimeout = filelock.ErrTimeout

// flock is the lock call of filelock. nil means syscall.Flock. Tests
// replace it.
var flock func(fd, how int) error

// The values of token_endpoint_auth_method that refresh supports.
const (
	AuthBasic = "client_secret_basic"
	AuthPost  = "client_secret_post"
	AuthNone  = "none"
)

// Token is the content of a token file.
type Token struct {
	// ServerURL is the url of the config entry at login.
	ServerURL string
	// Resource is the resource from the resource metadata.
	Resource string
	// Issuer is the authorization server.
	Issuer string
	// TokenEndpoint is where refresh goes. It is an https URL.
	TokenEndpoint string
	// ClientID and ClientSecret are from the registration. The secret is
	// empty when there is none.
	ClientID     string
	ClientSecret string
	// AuthMethod is the token_endpoint_auth_method of the registration:
	// AuthBasic, AuthPost or AuthNone.
	AuthMethod string
	// AccessToken is the current access token.
	AccessToken string
	// RefreshToken is the current refresh token, empty when none.
	RefreshToken string
	// ExpiresAt is zero when the server gave no lifetime.
	ExpiresAt time.Time
	// Scope is the scope of the token response as given. stillsuit does
	// not use it.
	Scope string
	// LoginAt is the time of the login.
	LoginAt time.Time
}

// secrets are the values of t that must never reach a log or an error.
func (t Token) secrets() []string {
	return []string{t.AccessToken, t.RefreshToken, t.ClientSecret}
}

// fileJSON is the JSON shape of the token file.
type fileJSON struct {
	Version       *int   `json:"version"`
	ServerURL     string `json:"server_url"`
	Resource      string `json:"resource"`
	Issuer        string `json:"issuer"`
	TokenEndpoint string `json:"token_endpoint"`
	ClientID      string `json:"client_id"`
	ClientSecret  string `json:"client_secret"`
	AuthMethod    string `json:"token_endpoint_auth_method"`
	AccessToken   string `json:"access_token"`
	RefreshToken  string `json:"refresh_token"`
	ExpiresAt     string `json:"expires_at"`
	Scope         string `json:"scope"`
	LoginAt       string `json:"login_at"`
}

// Store is the dir of the token files, ~/.local/state/stillsuit/mcp.
type Store struct {
	// Dir holds <name>.json and <name>.lock.
	Dir string
	// Home is the home dir. Messages name the files with "~" for it.
	Home string
	// Warn gets the warnings about a loose mode and a bad file. nil
	// drops them.
	Warn io.Writer
	// LockWait is the longest wait for the lock. Zero means
	// DefaultLockWait.
	LockWait time.Duration
	// LockPoll is the pause between two tries. Zero means 50ms.
	LockPoll time.Duration
}

// Dir returns the dir of the token files under the home dir.
func Dir(home string) string {
	return filepath.Join(session.StateDir(home), "mcp")
}

// NewStore returns the store in the state dir under home.
func NewStore(home string, warn io.Writer) Store {
	return Store{Dir: Dir(home), Home: home, Warn: warn}
}

// Path returns the token file of the server name.
func (s Store) Path(name string) string {
	return filepath.Join(s.Dir, name+".json")
}

// LockPath returns the lock file of the server name.
func (s Store) LockPath(name string) string {
	return filepath.Join(s.Dir, name+".lock")
}

// NoLoginError means the token file of a server cannot be used. It wraps
// ErrNoLogin.
type NoLoginError struct {
	msg string
}

func (e *NoLoginError) Error() string { return e.msg }
func (e *NoLoginError) Unwrap() error { return ErrNoLogin }

// Read reads the token file of the server name. serverURL is the url of
// the config entry. A missing file, a symlink, a file that cannot be read
// or parsed, another version or another server_url return a
// *NoLoginError. A bad file also gets a warning that names it. Read first
// tightens a loose file or dir mode, with a warning.
func (s Store) Read(name, serverURL string) (Token, error) {
	path := s.Path(name)
	s.fixModes(path)
	file := s.Tilde(path)
	login := fmt.Sprintf("run `stillsuit login mcp %s`", name)
	b, err := readFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Token{}, &NoLoginError{msg: fmt.Sprintf("mcp server %s: no login, %s", name, login)}
	}
	if err == nil {
		var t Token
		t, err = parse(b)
		if err == nil {
			if t.ServerURL != serverURL {
				return Token{}, &NoLoginError{msg: fmt.Sprintf("mcp server %s: the login in %s is for another url, %s again", name, file, login)}
			}
			return t, nil
		}
	} else {
		err = unwrapPath(err)
	}
	msg := fmt.Sprintf("mcp server %s: the token file %s cannot be used: %v. To log in again, %s", name, file, err, login)
	s.warn("warning: " + msg)
	return Token{}, &NoLoginError{msg: msg}
}

// parse reads a token file. Its errors never hold a value of the file.
func parse(b []byte) (Token, error) {
	var f fileJSON
	if err := json.Unmarshal(b, &f); err != nil {
		var se *json.SyntaxError
		var te *json.UnmarshalTypeError
		switch {
		case errors.As(err, &se):
			return Token{}, errors.New("it is not valid JSON")
		case errors.As(err, &te) && te.Field != "":
			return Token{}, fmt.Errorf("%s has the wrong type", te.Field)
		}
		return Token{}, errors.New("it is not a JSON object")
	}
	if f.Version == nil {
		return Token{}, errors.New("it has no version")
	}
	if *f.Version != fileVersion {
		return Token{}, fmt.Errorf("it has version %d, want %d", *f.Version, fileVersion)
	}
	for _, r := range []struct{ key, val string }{
		{"server_url", f.ServerURL},
		{"token_endpoint", f.TokenEndpoint},
		{"client_id", f.ClientID},
		{"token_endpoint_auth_method", f.AuthMethod},
		{"access_token", f.AccessToken},
		{"login_at", f.LoginAt},
	} {
		if r.val == "" {
			return Token{}, fmt.Errorf("it has no %s", r.key)
		}
	}
	if u, err := url.Parse(f.TokenEndpoint); err != nil || u.Scheme != "https" || u.Host == "" {
		return Token{}, errors.New("its token_endpoint is not an https URL")
	}
	switch f.AuthMethod {
	case AuthBasic, AuthPost:
		if f.ClientSecret == "" {
			return Token{}, fmt.Errorf("its token_endpoint_auth_method is %s, but it has no client_secret", f.AuthMethod)
		}
	case AuthNone:
		if f.ClientSecret != "" {
			return Token{}, errors.New("its token_endpoint_auth_method is none, but it has a client_secret")
		}
	default:
		// The value comes from the server. It is not a secret, but it can
		// be long or odd, so the message does not quote it.
		return Token{}, errors.New("its token_endpoint_auth_method is not one of client_secret_basic, client_secret_post and none")
	}
	t := Token{
		ServerURL:     f.ServerURL,
		Resource:      f.Resource,
		Issuer:        f.Issuer,
		TokenEndpoint: f.TokenEndpoint,
		ClientID:      f.ClientID,
		ClientSecret:  f.ClientSecret,
		AuthMethod:    f.AuthMethod,
		AccessToken:   f.AccessToken,
		RefreshToken:  f.RefreshToken,
		Scope:         f.Scope,
	}
	var err error
	if t.LoginAt, err = time.Parse(time.RFC3339, f.LoginAt); err != nil {
		return Token{}, errors.New("its login_at is not an RFC 3339 time")
	}
	if f.ExpiresAt != "" {
		if t.ExpiresAt, err = time.Parse(time.RFC3339, f.ExpiresAt); err != nil {
			return Token{}, errors.New("its expires_at is not an RFC 3339 time")
		}
	}
	return t, nil
}

func format(t Token) ([]byte, error) {
	v := fileVersion
	f := fileJSON{
		Version:       &v,
		ServerURL:     t.ServerURL,
		Resource:      t.Resource,
		Issuer:        t.Issuer,
		TokenEndpoint: t.TokenEndpoint,
		ClientID:      t.ClientID,
		ClientSecret:  t.ClientSecret,
		AuthMethod:    t.AuthMethod,
		AccessToken:   t.AccessToken,
		RefreshToken:  t.RefreshToken,
		Scope:         t.Scope,
		LoginAt:       t.LoginAt.UTC().Format(time.RFC3339),
	}
	if !t.ExpiresAt.IsZero() {
		f.ExpiresAt = t.ExpiresAt.UTC().Format(time.RFC3339)
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Save writes the token file of a login. It takes the lock only for the
// write.
func (s Store) Save(ctx context.Context, name string, t Token) error {
	lock, err := s.lock(ctx, name)
	if err != nil {
		return err
	}
	defer unlock(lock)
	return s.write(name, t)
}

// write writes the token file through a temp file in the same dir and a
// rename. A reader never sees half a file. The temp file has mode 0600
// from the start. The caller holds the lock.
func (s Store) write(name string, t Token) error {
	b, err := format(t)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("mcp token file: %w", err)
	}
	f, err := os.CreateTemp(s.Dir, name+".json-*.tmp")
	if err != nil {
		return fmt.Errorf("mcp token file: %w", err)
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil || serr != nil || cerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("mcp token file: writing %s: %w", s.Tilde(tmp), errors.Join(werr, serr, cerr))
	}
	if err := os.Rename(tmp, s.Path(name)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("mcp token file: %w", err)
	}
	return nil
}

// lock creates the lock file of the server and takes an exclusive lock on
// it. It waits up to LockWait. It refuses a lock file that is a symlink and
// tightens a loose mode of the lock file to 0600. A nil file and no error
// means the file system has no working locks, and the caller goes on
// without the lock.
func (s Store) lock(ctx context.Context, name string) (*os.File, error) {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("mcp token file: %w", err)
	}
	path := s.LockPath(name)
	wait, poll := s.LockWait, s.LockPoll
	if wait == 0 {
		wait = DefaultLockWait
	}
	if poll == 0 {
		poll = defaultLockPoll
	}
	f, err := filelock.Lock(ctx, path, filelock.Options{Wait: wait, Poll: poll, Flock: flock})
	if errors.Is(err, ErrLockTimeout) {
		return nil, fmt.Errorf("mcp server %s: waited %s for the lock %s: %w", name, wait, s.Tilde(path), err)
	}
	if err != nil {
		return nil, fmt.Errorf("mcp server %s: lock %s: %w", name, s.Tilde(path), unwrapPath(err))
	}
	return f, nil
}

func unlock(f *os.File) {
	if f != nil {
		f.Close()
	}
}

// errSymlink means the token file is a symlink.
var errSymlink = errors.New("it is a symlink")

// fixModes tightens the token file to 0600 and its dir to 0700 if they are
// looser, and warns. Errors are ignored, the read that follows reports them.
// It never follows a symlink. A token file that is a symlink is refused by
// the read, a dir that is a symlink stays as it is.
func (s Store) fixModes(path string) {
	for _, f := range []struct {
		path string
		mode os.FileMode
	}{{path, 0o600}, {s.Dir, 0o700}} {
		fi, err := os.Lstat(f.path)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || fi.Mode().Perm()&^f.mode == 0 {
			continue
		}
		if os.Chmod(f.path, f.mode) == nil {
			s.warn(fmt.Sprintf("warning: %s had mode %04o, changed to %04o", s.Tilde(f.path), fi.Mode().Perm(), f.mode))
		}
	}
}

func (s Store) warn(line string) {
	if s.Warn != nil {
		fmt.Fprintln(s.Warn, line)
	}
}

// Tilde writes path with "~" for the home dir.
func (s Store) Tilde(path string) string {
	if s.Home == "" {
		return path
	}
	home := strings.TrimSuffix(s.Home, string(filepath.Separator))
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}
	return path
}

// unwrapPath drops the path from an *os.PathError, as messages name the
// file with "~" themselves.
func unwrapPath(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
