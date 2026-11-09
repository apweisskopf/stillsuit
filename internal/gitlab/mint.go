package gitlab

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/gitlab/rules"
	"stillsuit/internal/logscrub"
)

const (
	// perPage is the page size of the project list.
	perPage = 100
	// maxPages caps the project list at 10,000 projects.
	maxPages = 100
	// tokenDays is the lifetime of the session token in days, counted
	// from today in UTC. GitLab ends a token at midnight UTC at the start
	// of its expiry date, so it lives 24 to 48 hours.
	tokenDays = 2
	// tokenDescription is the description of every session token.
	tokenDescription = "stillsuit session token. Revoked when the session ends."
)

// listTimeout limits the whole project list. Tests replace it.
var listTimeout = 2 * time.Minute

// errListTimeout is the cause when listTimeout ends the project list.
var errListTimeout = errors.New("project list timeout")

// Config is the input to Start.
type Config struct {
	// GitLab is the gitlab section of the config.
	GitLab *config.GitLab
	// Defaults are the default grants for the current repo. They apply to
	// a project that no rule matches. The caller builds them from the
	// remotes of the current dir. Empty when there is none.
	Defaults []DefaultGrant
	// HostToken is the token from HostToken, read in the preflight. Kept
	// in memory only.
	HostToken string
	// SessionID is the random part of the session dir name. It names the
	// token and its record.
	SessionID string
	// Home is the host home dir. The token records live under it, and
	// glab runs in it.
	Home string
	// ExtraCAFile is the optional proxy_ca_file. Its certificates add to
	// the system roots.
	ExtraCAFile string
	// Log is the session log. Start adds the host token and the session
	// token to it, and Close adds a host token it reads again.
	Log *logscrub.Writer
	// Stderr gets one "stillsuit: warning:" line per warning. Nil
	// discards. Warnings also go to Log.
	Stderr io.Writer

	// OnDefaults, when set, gets the default grants whose project is in
	// the project list, also when no token is minted. It runs before the
	// mint. See NewKind.
	OnDefaults func([]ListDefault)

	// Test hooks.
	//
	// dialOverride maps "<host>:443" to the address that is dialed
	// instead. The URL, SNI and the certificate check keep the host.
	dialOverride map[string]string
	// proxy replaces the HTTPS_PROXY and NO_PROXY lookup.
	proxy func(*url.URL) (*url.URL, error)
	// roots replaces the system roots.
	roots *x509.CertPool
	// now replaces time.Now.
	now func() time.Time
}

// DefaultGrant is the default grant of one project of the current repo.
type DefaultGrant struct {
	// Path is the project path without the context root. It is compared
	// without case.
	Path string
	// Level is rules.Read, rules.Write or "no". "no" grants nothing.
	Level string
	// Remote is the remote name for messages. The caller has escaped it
	// and cut it to length. It is printed as it is.
	Remote string
}

// Token is the session token of one session. Close revokes it.
type Token struct {
	cfg   Config
	c     *client
	rec   record
	value string

	closeOnce sync.Once
	closeErr  error
}

// Value returns the session token. It is empty when the mint failed.
func (t *Token) Value() string { return t.value }

// Name returns the token name, stillsuit-<session id>.
func (t *Token) Name() string { return t.rec.Name }

// Start revokes the tokens of dead sessions, lists the projects the
// developer is a member of, matches them against the rules and the
// default grants and mints the session token. See docs/spec/gitlab.md.
//
// It returns a nil Token and no error when no project matched. Nothing is
// minted then. A non-nil Token, also one returned with an error, has a
// token record, and the caller must call its Close in the stop step. The
// session token is in the record only after a successful start. Writing
// it to the session dir is up to the caller, which calls Close when that
// fails.
func Start(ctx context.Context, cfg Config) (*Token, error) {
	if cfg.GitLab == nil {
		return nil, errors.New("gitlab: no gitlab section")
	}
	id := cfg.SessionID
	if id == "" || id != filepath.Base(id) || id == "." || id == ".." {
		return nil, fmt.Errorf("gitlab: bad session id %q", id)
	}
	if cfg.Log == nil {
		cfg.Log = logscrub.NewWriter(io.Discard)
	}
	if cfg.Stderr == nil {
		cfg.Stderr = io.Discard
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	cfg.Log.Add(cfg.HostToken)
	host := cfg.GitLab.Host
	c, err := newClient(clientOptions{
		host:         host,
		root:         cfg.GitLab.Root,
		token:        cfg.HostToken,
		extraCAFile:  cfg.ExtraCAFile,
		dialOverride: cfg.dialOverride,
		proxy:        cfg.proxy,
		roots:        cfg.roots,
	})
	if err != nil {
		return nil, err
	}

	cleanup(ctx, cfg, c)

	rs := make([]rules.Rule, len(cfg.GitLab.Rules))
	for i, r := range cfg.GitLab.Rules {
		rs[i] = rules.Rule{Match: r.Match, Permissions: r.Permissions}
	}
	var projects []project
	if len(rs) > 0 || hasDefault(cfg.Defaults) {
		if projects, err = listProjects(ctx, c); err != nil {
			return nil, withHint(err, host)
		}
	}
	sets, err := matchProjects(rs, projects, func(n int, match string) {
		warn(cfg, fmt.Sprintf("gitlab: rule %d (%s) matches no project", n, clean(match)))
	})
	if err != nil {
		return nil, err
	}
	granted, err := applyDefaults(cfg, rs, projects, sets)
	if err != nil {
		return nil, err
	}
	if cfg.OnDefaults != nil {
		cfg.OnDefaults(listDefaults(cfg.Defaults, projects))
	}
	if len(sets[rules.Read]) == 0 && len(sets[rules.Write]) == 0 {
		if len(rs) > 0 || hasDefault(cfg.Defaults) {
			warn(cfg, "gitlab: no project matches any rule or default grant, no token minted")
		}
		return nil, nil
	}
	for _, g := range granted {
		fmt.Fprintf(cfg.Stderr, "stillsuit: default gitlab %s for %s (remote %s)\n", g.Level, clean(g.Path), g.Remote)
	}
	for _, set := range []string{rules.Read, rules.Write} {
		for _, p := range sets[set] {
			fmt.Fprintf(cfg.Log, "gitlab: %s %s\n", set, clean(p.Path))
		}
	}

	rec := record{
		Session:   id,
		Host:      cfg.GitLab.Loaded(),
		Name:      tokenName(id, 0),
		ExpiresAt: cfg.now().UTC().AddDate(0, 0, tokenDays).Format(dateLayout),
	}
	if err := writeRecord(cfg.Home, rec); err != nil {
		return nil, fmt.Errorf("gitlab: %w", err)
	}
	t := &Token{cfg: cfg, c: c, rec: rec}
	tokID, value, err := mint(ctx, c, rec, sets)
	t.rec.ID = tokID
	if err != nil {
		return t, withHint(err, host)
	}
	cfg.Log.Add(value)
	t.value = value
	if err := writeRecord(cfg.Home, t.rec); err != nil {
		return t, fmt.Errorf("gitlab: %w", err)
	}
	fmt.Fprintf(cfg.Log, "gitlab: token minted id=%d name=%s expires=%s read=%d write=%d\n",
		tokID, rec.Name, rec.ExpiresAt, len(sets[rules.Read]), len(sets[rules.Write]))
	return t, nil
}

// Close revokes the session token with the host token and deletes the
// record. A 401 gets one new read of the host token from glab and one
// retry. On failure the record stays for the next start. Close logs one
// line with the result and returns the failure as one line with the token
// name, the id and the error. It does not print it. A cancelled ctx, for
// example by a signal, aborts the revoke and keeps the record. Only the
// first call does something. ctx must not derive from the ctx of Start,
// because Close must also work after an interrupted start.
func (t *Token) Close(ctx context.Context) error {
	t.closeOnce.Do(func() { t.closeErr = t.revoke(ctx) })
	return t.closeErr
}

func (t *Token) revoke(ctx context.Context) error {
	ids, err := revokeRecord(ctx, t.c, t.rec)
	if hasStatus(err, http.StatusUnauthorized) {
		// The host token may have expired during the session, for
		// example an OAuth token of glab. glab config get does not
		// refresh it, but other glab commands may have done so.
		tok, gerr := HostToken(ctx, *t.cfg.GitLab, t.cfg.Home)
		if gerr != nil {
			err = fmt.Errorf("%w, and reading the host token again failed: %w", err, gerr)
		} else {
			t.cfg.Log.Add(tok)
			t.c.setToken(tok)
			ids, err = revokeRecord(ctx, t.c, t.rec)
		}
	}
	if err == nil && len(ids) > 0 {
		err = removeRecord(t.cfg.Home, t.rec.stem())
	}
	return logRevoke(t.cfg.Log, "revoke", t.rec, ids, err)
}

// logRevoke writes the result line of a revoke. On failure it returns
// the line as an error, with the secrets scrubbed.
func logRevoke(log *logscrub.Writer, what string, r record, ids []int64, err error) error {
	var line string
	switch {
	case err != nil:
		line = fmt.Sprintf("gitlab: %s name=%s id=%s failed, the record stays for the next start: %v", what, r.Name, r.idText(), err)
	case len(ids) == 0:
		line = fmt.Sprintf("gitlab: %s name=%s id=none no active token found, the record stays until %s", what, r.Name, r.ExpiresAt)
	default:
		line = fmt.Sprintf("gitlab: %s name=%s id=%s revoked", what, r.Name, joinIDs(ids))
	}
	line = log.Scrub(line)
	fmt.Fprintln(log, line)
	if err != nil {
		return errors.New(line)
	}
	return nil
}

func joinIDs(ids []int64) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(s, ",")
}

// warn writes one warning line to stderr and to the log.
func warn(cfg Config, msg string) {
	msg = cfg.Log.Scrub(msg)
	fmt.Fprintf(cfg.Stderr, "stillsuit: warning: %s\n", msg)
	fmt.Fprintln(cfg.Log, msg)
}

// withHint adds a hint to a rejected host token.
func withHint(err error, host string) error {
	switch {
	case hasStatus(err, http.StatusUnauthorized):
		return fmt.Errorf("%w. The host token was rejected. Run glab auth status --hostname %s, which refreshes it, and try again", err, host)
	case hasStatus(err, http.StatusForbidden):
		return fmt.Errorf("%w. The host token needs the api scope", err)
	}
	return err
}

// project is one entry of the project list.
type project struct {
	ID   int64  `json:"id"`
	Path string `json:"path_with_namespace"`
}

// listProjects lists the projects the developer is a member of, also
// through a group. stillsuit builds every page URL itself with id_after
// and never follows a URL from an answer header.
func listProjects(ctx context.Context, c *client) ([]project, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, listTimeout, errListTimeout)
	defer cancel()
	path := c.api("/projects")
	var all []project
	var after int64
	for page := 0; ; page++ {
		q := url.Values{}
		q.Set("membership", "true")
		q.Set("simple", "true")
		q.Set("order_by", "id")
		q.Set("sort", "asc")
		q.Set("per_page", strconv.Itoa(perPage))
		if page > 0 {
			q.Set("id_after", strconv.FormatInt(after, 10))
		}
		b, err := c.call(ctx, http.MethodGet, path, q, nil, http.StatusOK)
		if err != nil {
			if errors.Is(context.Cause(ctx), errListTimeout) {
				return nil, fmt.Errorf("gitlab: GET %s: the project list took longer than %s", path, listTimeout)
			}
			// The first project page is the first call that must succeed.
			// A 404 or a redirect there mostly means GitLab is under
			// another context root.
			if page == 0 && (hasStatus(err, http.StatusNotFound) || isRedirect(err)) {
				return nil, fmt.Errorf("%w. Check the context root in gitlab.host, GitLab may not be at %s", err, c.base)
			}
			return nil, err
		}
		var items []project
		if err := json.Unmarshal(b, &items); err != nil {
			return nil, fmt.Errorf("gitlab: GET %s: parse: %w", path, err)
		}
		// Ids must rise, starting above id_after. Anything else could
		// repeat or never end.
		next := after
		for _, p := range items {
			if p.ID <= next {
				return nil, fmt.Errorf("gitlab: GET %s: project id %d is not above id_after %d", path, p.ID, after)
			}
			if p.Path == "" {
				return nil, fmt.Errorf("gitlab: GET %s: project id %d has no path_with_namespace", path, p.ID)
			}
			next = p.ID
		}
		// The page after maxPages full pages is fetched only to check
		// that the list ends there.
		if page == maxPages {
			if len(items) > 0 {
				return nil, fmt.Errorf("gitlab: GET %s: more than %d pages (%d projects)", path, maxPages, maxPages*perPage)
			}
			return all, nil
		}
		all = append(all, items...)
		if len(items) < perPage {
			return all, nil
		}
		after = next
	}
}

// matchProjects sorts the projects into the permission sets by the first
// matching rule. Each set is sorted by project id. unused is called for
// each rule, numbered from 1, that matches no project.
func matchProjects(rs []rules.Rule, projects []project, unused func(n int, match string)) (map[string][]project, error) {
	sets := map[string][]project{}
	hit := make([]bool, len(rs))
	for _, p := range projects {
		i, ok := rules.Find(rs, p.Path)
		if !ok {
			continue
		}
		r := rs[i]
		if _, ok := rules.TokenPermissions(r.Permissions); !ok {
			return nil, fmt.Errorf("gitlab: rule %d has unknown permissions %q", i+1, r.Permissions)
		}
		sets[r.Permissions] = append(sets[r.Permissions], p)
		hit[i] = true
	}
	for i, r := range rs {
		if !hit[i] {
			unused(i+1, r.Match)
		}
	}
	for _, s := range sets {
		slices.SortFunc(s, func(a, b project) int { return cmp.Compare(a.ID, b.ID) })
	}
	return sets, nil
}

// hasDefault reports whether a default grant gives read or write.
func hasDefault(ds []DefaultGrant) bool {
	for _, d := range ds {
		if d.Level != "no" {
			return true
		}
	}
	return false
}

// firstDefaults returns the defaults with a level other than no. The first
// default of a project wins. Later ones are ignored.
func firstDefaults(ds []DefaultGrant) []DefaultGrant {
	var out []DefaultGrant
	var seen []string
	for _, d := range ds {
		if d.Level == "no" {
			continue
		}
		if slices.ContainsFunc(seen, func(s string) bool { return strings.EqualFold(s, d.Path) }) {
			continue
		}
		seen = append(seen, d.Path)
		out = append(out, d)
	}
	return out
}

// projectIndex is the index of the project with this path, or -1.
func projectIndex(projects []project, path string) int {
	return slices.IndexFunc(projects, func(p project) bool { return strings.EqualFold(p.Path, path) })
}

// applyDefaults adds the projects of the default grants that no rule
// matches to sets, keeping each set sorted by project id. A default that
// names no project of the list gets a warning. It returns the defaults
// that were applied. Each gets one log line.
func applyDefaults(cfg Config, rs []rules.Rule, projects []project, sets map[string][]project) ([]DefaultGrant, error) {
	var granted []DefaultGrant
	for _, d := range firstDefaults(cfg.Defaults) {
		if _, ok := rules.TokenPermissions(d.Level); !ok {
			return nil, fmt.Errorf("gitlab: default grant for %s has unknown level %q", clean(d.Path), d.Level)
		}
		i := projectIndex(projects, d.Path)
		if i < 0 {
			warn(cfg, fmt.Sprintf("gitlab: default not in project list for %s (remote %s)", clean(d.Path), d.Remote))
			continue
		}
		p := projects[i]
		if _, ok := rules.Find(rs, p.Path); ok {
			continue
		}
		sets[d.Level] = append(sets[d.Level], p)
		slices.SortFunc(sets[d.Level], func(a, b project) int { return cmp.Compare(a.ID, b.ID) })
		fmt.Fprintf(cfg.Log, "gitlab: default %s for %s (remote %s)\n", d.Level, clean(d.Path), d.Remote)
		granted = append(granted, d)
	}
	return granted, nil
}

// scope is one entry of granular_scopes in the mint request. The user
// entry has no project_ids key. A project entry always has projects, so
// omitempty drops the key for the user entry only.
type scope struct {
	Access      string   `json:"access"`
	ProjectIDs  []int64  `json:"project_ids,omitempty"`
	Permissions []string `json:"permissions"`
}

// mintRequest is the body of the mint request.
type mintRequest struct {
	Name           string  `json:"name"`
	Description    string  `json:"description"`
	ExpiresAt      string  `json:"expires_at"`
	GranularScopes []scope `json:"granular_scopes"`
}

// mint creates the session token. It returns the token id whenever the
// answer has one, also with an error, so the caller can revoke by id.
func mint(ctx context.Context, c *client, r record, sets map[string][]project) (int64, string, error) {
	body := mintRequest{Name: r.Name, Description: tokenDescription, ExpiresAt: r.ExpiresAt}
	for _, set := range []string{rules.Read, rules.Write} {
		ps := sets[set]
		if len(ps) == 0 {
			continue
		}
		perms, _ := rules.TokenPermissions(set)
		ids := make([]int64, len(ps))
		for i, p := range ps {
			ids[i] = p.ID
		}
		body.GranularScopes = append(body.GranularScopes, scope{
			Access:      "selected_memberships",
			ProjectIDs:  ids,
			Permissions: perms,
		})
	}
	// A token with the user entry alone is never minted. Start returns
	// before the mint when no project matched.
	if len(body.GranularScopes) == 0 {
		return 0, "", errors.New("gitlab: no project to mint a token for")
	}
	body.GranularScopes = append(body.GranularScopes, scope{
		Access:      "user",
		Permissions: rules.UserPermissions(),
	})
	path := c.api("/user/personal_access_tokens")
	b, err := c.call(ctx, http.MethodPost, path, nil, body, http.StatusCreated, http.StatusOK)
	if err != nil {
		return 0, "", err
	}
	var resp struct {
		ID    int64  `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(b, &resp); err != nil {
		return 0, "", fmt.Errorf("gitlab: POST %s: parse: %w", path, err)
	}
	id := max(resp.ID, 0)
	if id == 0 {
		return 0, "", fmt.Errorf("gitlab: POST %s: answer has no token id", path)
	}
	if !validToken(resp.Token) {
		return id, "", fmt.Errorf("gitlab: POST %s: answer has no usable token", path)
	}
	return id, resp.Token, nil
}
