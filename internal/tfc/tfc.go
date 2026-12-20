// Package tfc holds the TFC team tokens of a session on the
// host: it reads the personal token, mints a team token per team, writes
// the files for the container and deletes the tokens. See
// docs/spec/tfc.md.
package tfc

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"stillsuit/internal/hostclient"
)

const (
	host     = "app.terraform.io"
	apiPath  = "/api/v2"
	lifetime = 12 * time.Hour
)

// Tests replace them.
var (
	// apiHost is the host the calls go to.
	apiHost = host
	// callTimeout limits one API call.
	callTimeout = 30 * time.Second
	// deleteBudget limits all deletes of DeleteAll together.
	deleteBudget = 30 * time.Second
	// now is the clock of the mint.
	now = time.Now
)

var errNoLogin = errors.New("tfc: no TFC login on this host. Run terraform login")

// errNotInSession is the end of the error of a remove of an unknown team.
var errNotInSession = errors.New("not in this session")

// Team is a team of an organization.
type Team struct{ Org, Name string }

func (t Team) String() string { return t.Org + "/" + t.Name }

// Config are the inputs of New.
type Config struct {
	// Home is the host home dir. The personal token is in
	// .terraform.d/credentials.tfrc.json under it.
	Home string
	// Dir is the tfc dir in the session dir. New creates it.
	Dir string
	// SessionID goes into the token description.
	SessionID string
	// ExtraCAFile is the optional proxy_ca_file.
	ExtraCAFile string
	// Log is the session log.
	Log io.Writer
	// OnSecret gets the personal token and every team token, for the log
	// scrubber.
	OnSecret func(string)
	// ParseTeam checks the team value of a command and returns the team.
	// The caller owns the name rule, tfc does not import internal/config.
	ParseTeam func(string) (Team, error)

	// Test hook, see hostclient.Options.
	roots *x509.CertPool
}

// minted is a team token of the session. Only its ID stays in memory.
type minted struct {
	id      string
	expires time.Time
}

// Session holds the personal token and the team tokens of a session. It
// is safe for concurrent use.
type Session struct {
	cfg  Config
	http *http.Client

	mu    sync.Mutex
	token string
	user  string
	teams map[Team]minted
}

// New creates the tfc dir with mode 0700 and the default file. It reads
// no token.
func New(cfg Config) (*Session, error) {
	hc, err := hostclient.New(hostclient.Options{Host: apiHost, ExtraCAFile: cfg.ExtraCAFile, Roots: cfg.roots})
	if err != nil {
		return nil, fmt.Errorf("tfc: %w", err)
	}
	if err := os.Mkdir(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("tfc: %w", err)
	}
	s := &Session{cfg: cfg, http: hc, teams: map[Team]minted{}}
	if err := s.writeDefault(); err != nil {
		return nil, fmt.Errorf("tfc: %w", err)
	}
	return s, nil
}

// Add reads the personal token again and mints a token for t. It returns
// the expiry of the token.
func (s *Session) Add(ctx context.Context, t Team) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.teams[t]; ok {
		return time.Time{}, fmt.Errorf("tfc: team %s is already in this session. Run stillsuit remove tfc %s first", t, t)
	}
	if err := s.login(ctx); err != nil {
		return time.Time{}, err
	}
	m, err := s.add(ctx, t)
	return m.expires, err
}

// List returns the teams of the session, sorted by name. Never a token or
// a token ID.
func (s *Session) List() []ListItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []ListItem{}
	for t, m := range s.teams {
		out = append(out, ListItem{t.String(), m.expires, len(s.teams) == 1})
	}
	slices.SortFunc(out, func(a, b ListItem) int { return strings.Compare(a.Team, b.Team) })
	return out
}

// Remove takes t out of the session, deletes its file, rewrites the
// default file and deletes its token.
func (s *Session) Remove(ctx context.Context, t Team) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.teams[t]
	if !ok {
		return fmt.Errorf("tfc: team %s is %w", t, errNotInSession)
	}
	return s.drop(ctx, t, m)
}

// DeleteAll deletes every team token of the session within deleteBudget.
// Each failure is one line on stderr.
func (s *Session) DeleteAll(ctx context.Context, stderr io.Writer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, deleteBudget)
	defer cancel()
	for t, m := range s.teams {
		if err := s.delete(ctx, t, m); err != nil {
			fmt.Fprintf(stderr, "stillsuit: %v\n", err)
		}
		delete(s.teams, t)
	}
}

// login reads the personal token and checks it. It keeps the token in
// memory only when the check passes.
func (s *Session) login(ctx context.Context) error {
	tok, err := readToken(s.cfg.Home)
	if err != nil {
		return err
	}
	s.cfg.OnSecret(tok)
	var acc struct {
		Data struct {
			Attributes struct {
				Username string `json:"username"`
				Service  bool   `json:"is-service-account"`
			} `json:"attributes"`
		} `json:"data"`
	}
	status, err := s.call(ctx, tok, http.MethodGet, "/account/details", nil, nil, &acc, http.StatusOK)
	switch {
	case status == http.StatusUnauthorized:
		return errors.New("tfc: TFC rejected your login (401). Run terraform login")
	case err != nil:
		return fmt.Errorf("tfc: %w", err)
	case acc.Data.Attributes.Service:
		return errors.New("tfc: the token for app.terraform.io in credentials.tfrc.json is not a user token. Run terraform login")
	}
	s.token, s.user = tok, acc.Data.Attributes.Username
	return nil
}

// readToken reads the token for app.terraform.io that terraform login
// writes. Every failure is errNoLogin, which holds neither the token nor
// the parse error.
func readToken(home string) (string, error) {
	b, err := os.ReadFile(filepath.Join(home, ".terraform.d", "credentials.tfrc.json"))
	if err != nil {
		return "", errNoLogin
	}
	var v struct {
		Credentials map[string]struct {
			Token string `json:"token"`
		} `json:"credentials"`
	}
	if json.Unmarshal(b, &v) != nil {
		return "", errNoLogin
	}
	tok := v.Credentials[host].Token
	// Printable ASCII without spaces, the rule of the GitLab host token.
	if tok == "" || strings.ContainsFunc(tok, func(r rune) bool { return r < 0x21 || r > 0x7e }) {
		return "", errNoLogin
	}
	return tok, nil
}

// add looks up t, mints its token and writes the files. When a write
// fails, it runs the remove path.
func (s *Session) add(ctx context.Context, t Team) (minted, error) {
	var found struct {
		Data []struct {
			ID         string `json:"id"`
			Attributes struct {
				Name string `json:"name"`
			} `json:"attributes"`
		} `json:"data"`
	}
	status, err := s.call(ctx, s.token, http.MethodGet, "/organizations/"+t.Org+"/teams",
		url.Values{"filter[names]": {t.Name}}, nil, &found, http.StatusOK)
	switch {
	case status == http.StatusNotFound:
		return minted{}, fmt.Errorf("tfc: organization %s not found, or you cannot see it", t.Org)
	case err != nil:
		return minted{}, fmt.Errorf("tfc: team %s: %w", t, err)
	}
	id := ""
	for _, d := range found.Data {
		if d.Attributes.Name == t.Name {
			id = d.ID
			break
		}
	}
	if id == "" {
		return minted{}, fmt.Errorf("tfc: team %s not found. Check the name and that you are a member", t)
	}

	desc := fmt.Sprintf("stillsuit %s %s", s.user, s.cfg.SessionID)
	attrs := map[string]string{
		"description": desc,
		"expired-at":  now().UTC().Add(lifetime).Format(time.RFC3339),
	}
	// A map of strings always marshals.
	body, _ := json.Marshal(map[string]any{"data": map[string]any{"type": "authentication-tokens", "attributes": attrs}})
	var res struct {
		Data struct {
			ID         string `json:"id"`
			Attributes struct {
				Token     string    `json:"token"`
				ExpiredAt time.Time `json:"expired-at"`
			} `json:"attributes"`
		} `json:"data"`
	}
	status, err = s.call(ctx, s.token, http.MethodPost, "/teams/"+id+"/authentication-tokens",
		nil, body, &res, http.StatusOK, http.StatusCreated)
	switch {
	case status == http.StatusForbidden || status == http.StatusNotFound:
		return minted{}, fmt.Errorf(`tfc: you may not create tokens for team %s (%d). You must be a member, and the team needs "Allow member token management"`, t, status)
	case err != nil:
		return minted{}, fmt.Errorf("tfc: team %s: %w", t, err)
	}
	tok := res.Data.Attributes.Token
	s.cfg.OnSecret(tok)
	m := minted{id: res.Data.ID, expires: res.Data.Attributes.ExpiredAt}
	s.teams[t] = m
	fmt.Fprintf(s.cfg.Log, "tfc: token minted team=%s id=%s description=%q expires=%s\n",
		t, m.id, desc, m.expires.UTC().Format(time.RFC3339))

	// A map of strings always marshals.
	b, _ := json.Marshal(map[string]any{"credentials": map[string]any{host: map[string]string{"token": tok}}})
	err = os.WriteFile(s.teamFile(t), append(b, '\n'), 0o600)
	if err == nil {
		err = s.writeDefault()
	}
	if err != nil {
		return minted{}, errors.Join(fmt.Errorf("tfc: team %s: %w", t, err), s.drop(ctx, t, m))
	}
	return m, nil
}

// drop takes t out, deletes its file, rewrites the default file and
// always tries the token delete.
func (s *Session) drop(ctx context.Context, t Team, m minted) error {
	delete(s.teams, t)
	var errs []error
	if err := os.Remove(s.teamFile(t)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Errorf("tfc: team %s: %w", t, err))
	}
	if err := s.writeDefault(); err != nil {
		errs = append(errs, fmt.Errorf("tfc: team %s: %w", t, err))
	}
	return errors.Join(append(errs, s.delete(ctx, t, m))...)
}

// delete deletes the token m of t. A 404 counts as deleted.
func (s *Session) delete(ctx context.Context, t Team, m minted) error {
	_, err := s.call(ctx, s.token, http.MethodDelete, "/authentication-tokens/"+m.id,
		nil, nil, nil, http.StatusNoContent, http.StatusNotFound)
	if err != nil {
		fmt.Fprintf(s.cfg.Log, "tfc: token delete failed team=%s id=%s err=%v\n", t, m.id, err)
		return fmt.Errorf("tfc: team %s: delete of token %s failed, it stays valid until %s: %w", t, m.id, Clock(m.expires), err)
	}
	fmt.Fprintf(s.cfg.Log, "tfc: token deleted team=%s id=%s\n", t, m.id)
	return nil
}

func (s *Session) teamFile(t Team) string {
	return filepath.Join(s.cfg.Dir, t.Org+"."+t.Name+".tfrc.json")
}

// writeDefault writes default.tfrc.json in place: a copy of the team file
// when the session has exactly one team, {} otherwise.
func (s *Session) writeDefault() error {
	data := []byte("{}\n")
	if len(s.teams) == 1 {
		for t := range s.teams {
			var err error
			if data, err = os.ReadFile(s.teamFile(t)); err != nil {
				return err
			}
		}
	}
	return os.WriteFile(filepath.Join(s.cfg.Dir, "default.tfrc.json"), data, 0o600)
}

// Clock is the local time of day of t, for messages.
func Clock(t time.Time) string { return t.Local().Format("15:04") }

// call sends one request with the token tok and decodes the answer into
// out. in is the JSON body, nil for none. It returns the status of the
// answer, 0 when there is none. A status not in want is an error.
func (s *Session) call(ctx context.Context, tok, method, path string, q url.Values, in []byte, out any, want ...int) (int, error) {
	path = apiPath + path
	var body io.Reader
	if in != nil {
		body = bytes.NewReader(in)
	}
	u := url.URL{Scheme: "https", Host: apiHost, Path: path, RawQuery: q.Encode()}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return 0, fmt.Errorf("%s %s: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if in != nil {
		req.Header.Set("Content-Type", "application/vnd.api+json")
	}
	status, b, err := hostclient.Do(s.http, req, callTimeout)
	if err != nil {
		return 0, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if !slices.Contains(want, status) {
		msg := fmt.Sprintf("%s %s: %d %s", method, path, status, http.StatusText(status))
		if m := message(b, tok); m != "" {
			msg += ": " + m
		}
		return status, errors.New(msg)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return status, fmt.Errorf("%s %s: bad answer: %w", method, path, err)
		}
	}
	return status, nil
}

// message returns the detail, or else the title, of the first error in
// a TFC error body. It drops tok and cuts the text at 200
// bytes.
func message(b []byte, tok string) string {
	var v struct {
		Errors []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		} `json:"errors"`
	}
	if json.Unmarshal(b, &v) != nil || len(v.Errors) == 0 {
		return ""
	}
	m := v.Errors[0].Detail
	if m == "" {
		m = v.Errors[0].Title
	}
	m = strings.ReplaceAll(m, tok, "[token]")
	if len(m) > 200 {
		m = m[:200]
	}
	return m
}

// ContainerDir is the mount point of the tfc dir in the container.
const ContainerDir = "/etc/stillsuit/tfc"
