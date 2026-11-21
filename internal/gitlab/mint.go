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
	"slices"
	"strconv"
	"strings"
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

// Config is the input to Open and Start.
type Config struct {
	// GitLab is the gitlab section of the config.
	GitLab *config.GitLab
	// Sets holds the project paths of each placeholder, keyed by the
	// placeholder, for example "@origin". The paths have no context root.
	// They are fixed at start.
	Sets map[string][]string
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
	// Log is the session log. Open adds the host token and every session
	// token to it, and every host token it reads again.
	Log *logscrub.Writer
	// Stderr gets one "stillsuit: warning:" line per warning of the
	// start. Nil discards. Warnings also go to Log. Warnings of a change
	// during the session go to the command instead, never here.
	Stderr io.Writer
	// TokenFile is the gitlab/token file in the session dir, see
	// TokenFile. A change during the session rewrites it in place or
	// deletes it. The start does not write it, that is up to the caller.
	TokenFile string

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

// Where a record stays after a failed revoke, for the result line.
const (
	keepNextStart  = "the record stays for the next start"
	keepNextChange = "the record stays for the next change or the stop step"
)

// logRevoke writes the result line of a revoke. On failure it returns
// the line as an error, with the secrets scrubbed.
func logRevoke(log *logscrub.Writer, what string, r record, ids []int64, err error) error {
	line := log.Scrub(revokeLine(what, keepNextStart, r, ids, err))
	fmt.Fprintln(log, line)
	if err != nil {
		return errors.New(line)
	}
	return nil
}

// revokeLine is the result line of a revoke. keep says where a record
// stays after a failure.
func revokeLine(what, keep string, r record, ids []int64, err error) string {
	switch {
	case err != nil:
		return fmt.Sprintf("gitlab: %s name=%s id=%s failed, %s: %v", what, r.Name, r.idText(), keep, err)
	case len(ids) == 0:
		return fmt.Sprintf("gitlab: %s name=%s id=none no active token found, the record stays until %s", what, r.Name, r.ExpiresAt)
	default:
		return fmt.Sprintf("gitlab: %s name=%s id=%s revoked", what, r.Name, joinIDs(ids))
	}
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
// matching rule. placeholders holds the paths of each placeholder. Each
// set is sorted by project id. unused is called for each rule, numbered
// from 1, that matches no project. quiet is true for a placeholder with
// an empty set, which gets no warning.
func matchProjects(rs []rules.Rule, placeholders map[string][]string, projects []project, unused func(n int, match string, quiet bool)) (map[string][]project, error) {
	sets := map[string][]project{}
	hit := make([]bool, len(rs))
	for _, p := range projects {
		i, ok := rules.Find(rs, placeholders, p.Path)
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
			unused(i+1, r.Match, unresolved(r.Match, placeholders))
		}
	}
	for _, s := range sets {
		slices.SortFunc(s, func(a, b project) int { return cmp.Compare(a.ID, b.ID) })
	}
	return sets, nil
}

// unresolved reports whether match is a placeholder with an empty set.
func unresolved(match string, placeholders map[string][]string) bool {
	return config.IsPlaceholder(match) && len(placeholders[match]) == 0
}

// anyResolved reports whether a rule can match a project: a plain rule,
// or a placeholder with a set.
func anyResolved(rs []rules.Rule, placeholders map[string][]string) bool {
	return slices.ContainsFunc(rs, func(r rules.Rule) bool { return !unresolved(r.Match, placeholders) })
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
// warnf gets each warning, logf each log line.
func applyDefaults(ds []DefaultGrant, rs []rules.Rule, placeholders map[string][]string, projects []project, sets map[string][]project, warnf, logf func(string)) ([]DefaultGrant, error) {
	var granted []DefaultGrant
	for _, d := range firstDefaults(ds) {
		if _, ok := rules.TokenPermissions(d.Level); !ok {
			return nil, fmt.Errorf("gitlab: default grant for %s has unknown level %q", clean(d.Path), d.Level)
		}
		i := projectIndex(projects, d.Path)
		if i < 0 {
			warnf(fmt.Sprintf("gitlab: default not in project list for %s (remote %s)", clean(d.Path), d.Remote))
			continue
		}
		p := projects[i]
		if _, ok := rules.Find(rs, placeholders, p.Path); ok {
			continue
		}
		sets[d.Level] = append(sets[d.Level], p)
		slices.SortFunc(sets[d.Level], func(a, b project) int { return cmp.Compare(a.ID, b.ID) })
		logf(fmt.Sprintf("gitlab: default %s for %s (remote %s)", d.Level, clean(d.Path), d.Remote))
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
	// A token with the user entry alone is never minted. Open and a change
	// return before the mint when no project matched.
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
