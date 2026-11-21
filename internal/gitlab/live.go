package gitlab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"stillsuit/internal/gitlab/rules"
	"stillsuit/internal/logscrub"
)

// Live is the GitLab state of a running session: the client with the
// host token, the rules, the default grants, the project list of the
// start or of the last kept add, the current token and the records of old
// tokens whose revoke failed. It is the gitlab kind of the control
// channel, see change.go. Close revokes every token of the session that
// has a record.
type Live struct {
	cfg Config
	c   *client

	// writeFile, removeFile and truncateFile change the token file. Tests
	// replace them.
	writeFile    func(path, token string) error
	removeFile   func(path string) error
	truncateFile func(path string) error

	mu    sync.Mutex
	rules []ListRule
	// projects is the project list of the start or of the last kept add.
	// A remove matches against it and does not list again.
	projects []project
	// cur is the record of the current token, nil when the session has
	// none. value is that token.
	cur   *record
	value string
	// old are the records of tokens of this session that are not revoked:
	// a failed revoke of an old token, or a new token of a failed change.
	// Every change and Close retry them first.
	old []record
	// n is the number of the last mint during the session. The first one
	// gets 2, so it starts at 1.
	n int
	// closed is set by Close. No change runs after it.
	closed bool

	closeOnce sync.Once
	closeErr  error
}

// TokenFile returns the path of the token file in the session dir
// sessionDir. Setup creates its dir.
func TokenFile(sessionDir string) string {
	return filepath.Join(sessionDir, "gitlab", "token")
}

// Open revokes the tokens of dead sessions, lists the projects the
// developer is a member of, matches them against the rules and the
// default grants and mints the session token. See docs/spec/gitlab.md.
//
// A non-nil Live, also one returned with an error, may have a token
// record, and the caller must call its Close in the stop step. A nil Live
// comes with an error only, and nothing was minted then. When no project
// matched, Open returns a Live with no token and no error. Value then
// returns "". The session token is in the record only after a successful
// start. Writing it to the session dir is up to the caller, which calls
// Close when that fails.
func Open(ctx context.Context, cfg Config) (*Live, error) {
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
	l := &Live{cfg: cfg, c: c, writeFile: writeTokenFile, removeFile: removeTokenFile, truncateFile: truncateTokenFile, n: 1}
	for _, r := range cfg.GitLab.Rules {
		l.rules = append(l.rules, ListRule{Match: r.Match, Permissions: r.Permissions, Source: SourceConfig})
	}

	cleanup(ctx, cfg, c)

	rs := ruleList(l.rules)
	var projects []project
	// A placeholder with an empty set cannot match, so it needs no list.
	active := anyResolved(rs, cfg.Sets) || hasDefault(cfg.Defaults)
	if active {
		if projects, err = listProjects(ctx, c); err != nil {
			return nil, withHint(err, host)
		}
	}
	l.projects = projects
	warnf := func(msg string) { warn(cfg, msg) }
	logf := func(line string) { fmt.Fprintln(cfg.Log, line) }
	sets, err := matchProjects(rs, cfg.Sets, projects, func(n int, match string, quiet bool) {
		if !quiet {
			warnf(fmt.Sprintf("gitlab: rule %d (%s) matches no project", n, clean(match)))
		}
	})
	if err != nil {
		return nil, err
	}
	granted, err := applyDefaults(cfg.Defaults, rs, cfg.Sets, projects, sets, warnf, logf)
	if err != nil {
		return nil, err
	}
	if cfg.OnDefaults != nil {
		cfg.OnDefaults(listDefaults(cfg.Defaults, projects))
	}
	if len(sets[rules.Read]) == 0 && len(sets[rules.Write]) == 0 {
		if active {
			warnf("gitlab: no project matches any rule or default grant, no token minted")
		}
		return l, nil
	}
	for _, g := range granted {
		fmt.Fprintf(cfg.Stderr, "stillsuit: default gitlab %s for %s (remote %s)\n", g.Level, clean(g.Path), g.Remote)
	}
	logProjects(sets, logf)

	rec := l.newRecord(0)
	if err := writeRecord(cfg.Home, rec); err != nil {
		return nil, fmt.Errorf("gitlab: %w", err)
	}
	l.cur = &rec
	tokID, value, err := mint(ctx, c, rec, sets)
	l.cur.ID = tokID
	if err != nil {
		return l, withHint(err, host)
	}
	cfg.Log.Add(value)
	l.value = value
	if err := writeRecord(cfg.Home, *l.cur); err != nil {
		return l, fmt.Errorf("gitlab: %w", err)
	}
	logf(mintLine(*l.cur, sets))
	return l, nil
}

// newRecord returns the pending record of a token. n is 0 for the token
// of the start and 2 or more for a later one.
func (l *Live) newRecord(n int) record {
	return record{
		Session:   l.cfg.SessionID,
		Host:      l.cfg.GitLab.Loaded(),
		Name:      tokenName(l.cfg.SessionID, n),
		ExpiresAt: l.cfg.now().UTC().AddDate(0, 0, tokenDays).Format(dateLayout),
		n:         n,
	}
}

// mintLine is the log line of a minted token.
func mintLine(r record, sets map[string][]project) string {
	return fmt.Sprintf("gitlab: token minted id=%d name=%s expires=%s read=%d write=%d",
		r.ID, r.Name, r.ExpiresAt, len(sets[rules.Read]), len(sets[rules.Write]))
}

// logProjects logs the project paths per set, one line each.
func logProjects(sets map[string][]project, logf func(string)) {
	for _, set := range []string{rules.Read, rules.Write} {
		for _, p := range sets[set] {
			logf(fmt.Sprintf("gitlab: %s %s", set, clean(p.Path)))
		}
	}
}

// ruleList returns the rules for matching.
func ruleList(rs []ListRule) []rules.Rule {
	out := make([]rules.Rule, len(rs))
	for i, r := range rs {
		out[i] = rules.Rule{Match: r.Match, Permissions: r.Permissions}
	}
	return out
}

// Value returns the current session token. It is empty when the session
// has none.
func (l *Live) Value() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.value
}

// rereadHostToken reads the host token from glab again, after a 401. The
// new token goes into the log scrubber.
func (l *Live) rereadHostToken(ctx context.Context) (string, error) {
	tok, err := HostToken(ctx, *l.cfg.GitLab, l.cfg.Home)
	if err != nil {
		return "", err
	}
	l.cfg.Log.Add(tok)
	return tok, nil
}

// Close revokes every token of the session that has a record: first the
// old tokens whose revoke failed during the session, then the current
// one. A record is deleted when its revoke succeeds. A 401 gets one new
// read of the host token from glab for the whole Close, and one retry. On
// failure the record stays for the next start. Close logs one line per
// record and returns one line per failure, with the token name, the id
// and the error. It does not print them. A cancelled ctx, for example by
// a signal, aborts the revoke and keeps the records. Only the first call
// does something. ctx must not derive from the ctx of Open, because Close
// must also work after an interrupted start.
func (l *Live) Close(ctx context.Context) error {
	l.closeOnce.Do(func() { l.closeErr = l.close(ctx) })
	return l.closeErr
}

func (l *Live) close(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	recs := l.old
	if l.cur != nil {
		recs = append(recs, *l.cur)
	}
	ctx = withReread(ctx, &reread{fn: l.rereadHostToken})
	var errs []error
	for _, r := range recs {
		ids, err := revokeRecord(ctx, l.c, r)
		if err == nil && len(ids) > 0 {
			err = removeRecord(l.cfg.Home, r.stem())
		}
		if err := logRevoke(l.cfg.Log, "revoke", r, ids, err); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// writeTokenFile writes token to path in place, mode 0600. A reader can
// see a half-written file, see docs/spec/gitlab.md.
func writeTokenFile(path, token string) error {
	if !validToken(token) {
		return errors.New("gitlab: session token is empty or has a space or a character outside printable ASCII")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write([]byte(token)); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// removeTokenFile deletes the token file. A file that is not there counts
// as deleted.
func removeTokenFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// truncateTokenFile empties the token file, when it cannot be deleted.
func truncateTokenFile(path string) error {
	return os.Truncate(path, 0)
}
