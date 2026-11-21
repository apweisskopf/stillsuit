package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/gitlab/rules"
)

// changeBudget limits steps 2 to 5 of a change, below the 3 minute wait
// of the command. The retry of old records runs inside it too, so a
// change never outlives the wait. Tests replace it.
var changeBudget = 2*time.Minute + 30*time.Second

// retryLimit limits the retry of old records, for all records together.
// It runs inside the budget, so a slow retry leaves time for the change.
// Tests replace it.
var retryLimit = 20 * time.Second

// undoTimeout limits the revoke of a new token when a change fails. It
// has its own time, because the budget may have run out, and stays below
// the wait of the command. Tests replace it.
var undoTimeout = 20 * time.Second

// errBudget is the cause when changeBudget ends a change.
var errBudget = errors.New("change budget")

// Notes at the end of a failed remove, see docs/spec/gitlab.md.
const (
	noteNoToken  = "The session has no GitLab token until the next change"
	noteOldToken = "The token file still holds the old token"
)

// Reasons of a fail line, see docs/spec/control.md.
const (
	reasonGitLabAPI = "gitlab-api"
	reasonTokenFile = "token-file"
	reasonRevoke    = "revoke"
	reasonNoProject = "no-project"
	// reasonRecord is a token record that cannot be written.
	reasonRecord = "record"
	// reasonEnding is a change that the stop step cut off.
	reasonEnding = "ending"
)

// change is one add or remove in progress. Its log lines are held until
// the end, so the log shows the change first and then its mint and
// revoke lines, see docs/spec/control.md.
type change struct {
	l *Live
	// parent is cancelled by the stop step.
	parent context.Context
	// ctx is parent with the budget and the reread.
	ctx context.Context
	// undoBase is parent with the reread, for the undo of a new token.
	undoBase context.Context
	cancel   context.CancelFunc

	// head are the lines of the change itself, body the lines of its
	// steps.
	head, body []string
	warnings   []string
	// note ends the message of a failed change, if set.
	note string
}

func (l *Live) newChange(parent context.Context) *change {
	base := withReread(parent, &reread{fn: l.rereadHostToken})
	ctx, cancel := context.WithTimeoutCause(base, changeBudget, errBudget)
	return &change{l: l, parent: parent, ctx: ctx, undoBase: base, cancel: cancel}
}

// logf holds one log line of a step.
func (ch *change) logf(format string, args ...any) {
	ch.body = append(ch.body, ch.l.cfg.Log.Scrub(fmt.Sprintf(format, args...)))
}

// warn holds one warning. It goes to the command and to the log.
func (ch *change) warn(msg string) {
	msg = ch.l.cfg.Log.Scrub(msg)
	ch.body = append(ch.body, msg)
	ch.warnings = append(ch.warnings, msg)
}

// flush writes the held lines to the log, then the fail line if any.
func (ch *change) flush(fail string) {
	log := ch.l.cfg.Log
	for _, line := range slices.Concat(ch.head, ch.body) {
		fmt.Fprintln(log, line)
	}
	if fail != "" {
		fmt.Fprintln(log, fail)
	}
	ch.head, ch.body = nil, nil
}

// stopped reports whether the stop step cut the change off.
func (ch *change) stopped() bool { return ch.parent.Err() != nil }

// errText adds a note to err when the budget ended the change.
func (ch *change) errText(err error) string {
	msg := err.Error()
	if errors.Is(context.Cause(ch.ctx), errBudget) {
		msg = fmt.Sprintf("the change took longer than its time budget of %s: %s", changeBudget, msg)
	}
	return ch.l.cfg.Log.Scrub(msg)
}

// retryOld retries the revoke of the kept records. A failed retry keeps
// the record and gives one warning. It does not stop the change. A retry
// cut off by retryLimit counts as failed.
func (ch *change) retryOld() {
	l := ch.l
	if len(l.old) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ch.ctx, retryLimit)
	defer cancel()
	var keep []record
	for _, r := range l.old {
		if gone, _ := ch.revoke(ctx, r, false); !gone {
			keep = append(keep, r)
		}
	}
	l.old = keep
}

// revoke revokes the token of r and deletes the record. It reports
// whether the record is gone. A failure comes back as an error with the
// line. It also gives one warning, unless asError is set, where the
// caller reports the error and the line only goes to the log. A pending record with no active
// token of its name is kept without an error.
func (ch *change) revoke(ctx context.Context, r record, asError bool) (bool, error) {
	l := ch.l
	ids, err := revokeRecord(ctx, l.c, r)
	if err == nil && len(ids) > 0 {
		err = removeRecord(l.cfg.Home, r.stem())
	}
	line := revokeLine("revoke", keepNextChange, r, ids, err)
	if err != nil {
		if asError {
			ch.logf("%s", line)
			return false, errors.New(ch.l.cfg.Log.Scrub(line))
		}
		ch.warn(line)
		return false, errors.New(ch.warnings[len(ch.warnings)-1])
	}
	ch.logf("%s", line)
	return len(ids) > 0, nil
}

// undo revokes a new token that was minted or may have been minted, as at
// exit. It has its own time, since the budget may be used up. A token
// whose revoke fails, or that the stop step cut off, keeps its record for
// the next change or the stop step.
func (ch *change) undo(r record) {
	if ch.stopped() {
		ch.logf("gitlab: revoke name=%s id=%s left to the stop step", r.Name, r.idText())
		ch.l.old = append(ch.l.old, r)
		return
	}
	ctx, cancel := context.WithTimeout(ch.undoBase, undoTimeout)
	defer cancel()
	if gone, _ := ch.revoke(ctx, r, false); !gone {
		ch.l.old = append(ch.l.old, r)
	}
}

// match sorts the projects into the permission sets by the rules, the
// placeholder sets and the default grants of the start. Each rule that
// matches no project gets a warning, except the rule with the number skip
// and a placeholder with an empty set. It returns which rules, numbered
// from 1, matched.
func (ch *change) match(rs []ListRule, projects []project, skip int) (map[string][]project, []bool, error) {
	hit := make([]bool, len(rs)+1)
	for i := range hit {
		hit[i] = true
	}
	list := ruleList(rs)
	sets, err := matchProjects(list, ch.l.cfg.Sets, projects, func(n int, match string, quiet bool) {
		hit[n] = false
		if n != skip && !quiet {
			ch.warn(fmt.Sprintf("gitlab: rule %d (%s) matches no project", n, clean(match)))
		}
	})
	if err != nil {
		return nil, nil, err
	}
	if _, err := applyDefaults(ch.l.cfg.Defaults, list, ch.l.cfg.Sets, projects, sets, ch.warn, func(line string) { ch.logf("%s", line) }); err != nil {
		return nil, nil, err
	}
	return sets, hit, nil
}

// errMint wraps a failed mint step with its reason.
type errMint struct {
	reason string
	err    error
}

func (e *errMint) Error() string { return e.err.Error() }
func (e *errMint) Unwrap() error { return e.err }

// mintNew writes the pending record of the next token, mints it and
// writes its record with the id. The number goes up for every attempt,
// so it is never used twice. On failure a token that was minted or may
// have been minted is revoked as at exit.
func (ch *change) mintNew(sets map[string][]project) (record, string, error) {
	l := ch.l
	l.n++
	rec := l.newRecord(l.n)
	if err := writeRecord(l.cfg.Home, rec); err != nil {
		return record{}, "", &errMint{reasonRecord, fmt.Errorf("gitlab: %w", err)}
	}
	id, value, err := mint(ch.ctx, l.c, rec, sets)
	rec.ID = id
	reason := reasonGitLabAPI
	if err == nil {
		l.cfg.Log.Add(value)
		if err = writeRecord(l.cfg.Home, rec); err != nil {
			err = fmt.Errorf("gitlab: %w", err)
			reason = reasonRecord
		}
	}
	if err != nil {
		ch.undo(rec)
		return record{}, "", &errMint{reason, err}
	}
	logProjects(sets, func(line string) { ch.logf("%s", line) })
	ch.logf("%s", mintLine(rec, sets))
	return rec, value, nil
}

// failed ends a failed change: it writes the log lines with the fail
// line and returns the error for the command, with the note and the
// warnings of the change. A change that the stop step cut off returns an
// error that wraps the cause, so the command learns that the session is
// ending. Its warnings stay in the log.
func (ch *change) failed(words, reason string, parts ...string) error {
	if ch.stopped() {
		reason = reasonEnding
	}
	ch.flush(fmt.Sprintf("control: fail %s reason=%s", words, reason))
	var kept []string
	if ch.note != "" {
		parts = append(parts, ch.note)
	}
	for _, p := range parts {
		if p = strings.TrimRight(strings.TrimSpace(p), "."); p != "" {
			kept = append(kept, p)
		}
	}
	msg := strings.Join(kept, ". ")
	if ch.stopped() {
		return fmt.Errorf("%s: %w", msg, ch.parent.Err())
	}
	return &control.Error{Code: control.CodeFailed, Message: msg, Warnings: ch.warnings}
}

// failWords is "add gitlab <match>" for a fail line.
func failWords(op string, matches ...string) string {
	w := op + " gitlab"
	for _, m := range matches {
		w += " " + clean(m)
	}
	return w
}

// ruleWord is n=match:permissions. Both values passed the config checks,
// so they hold no space or line break.
func ruleWord(n int, r ListRule) string {
	return strconv.Itoa(n) + "=" + clean(r.Match) + ":" + clean(r.Permissions)
}

// rulesLine is the gitlab rules line of the control log.
func rulesLine(rs []ListRule) string {
	var b strings.Builder
	b.WriteString("control: gitlab rules")
	if len(rs) == 0 {
		b.WriteString(" none")
	}
	for i, r := range rs {
		b.WriteString(" " + ruleWord(i+1, r))
	}
	return b.String()
}

// logf writes one control line to the log.
func (l *Live) logf(format string, args ...any) {
	fmt.Fprintln(l.cfg.Log, l.cfg.Log.Scrub(fmt.Sprintf("control: "+format, args...)))
}

// ended returns the error of a change that comes after Close.
func ended(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return &control.Error{Code: control.CodeEnding, Message: control.ErrEnding.Error()}
}

// Add adds one rule and swaps the token, see docs/spec/gitlab.md. The
// session lists the projects again. A failure undoes the change, the
// rules and the old token stay. A failed revoke of the old token keeps
// the change and gives a warning.
func (l *Live) Add(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var a AddArgs
	if err := decodeArgs(raw, &a); err != nil {
		l.logf("fail add gitlab reason=bad-request")
		return nil, control.UsageError("bad add gitlab request")
	}
	if err := config.CheckGitLabRule(a.Match, a.Permissions); err != nil {
		l.logf("fail add gitlab %s reason=bad-rule", clean(a.Match))
		return nil, control.UsageError("%v", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, ended(ctx)
	}
	nr := ListRule{Match: a.Match, Permissions: a.Permissions, Source: SourceAdded}
	var res AddResult
	var next []ListRule
	if !a.Last {
		next = append(next, nr)
	}
	for _, r := range l.rules {
		if strings.EqualFold(r.Match, a.Match) {
			res.Replaced = append(res.Replaced, r)
			continue
		}
		next = append(next, r)
	}
	if a.Last {
		next = append(next, nr)
	}
	res.Rule = nr
	res.Number = 1
	if a.Last {
		res.Number = len(next)
	}
	words := failWords("add", a.Match)

	ch := l.newChange(ctx)
	defer ch.cancel()
	ch.retryOld()

	// Step 2: list the projects again and match them.
	projects, err := listProjects(ch.ctx, l.c)
	if err != nil {
		return nil, ch.failed(words, reasonGitLabAPI, ch.errText(withHint(err, l.cfg.GitLab.Host)))
	}
	sets, hit, err := ch.match(next, projects, res.Number)
	if err != nil {
		return nil, ch.failed(words, reasonGitLabAPI, err.Error())
	}
	if !hit[res.Number] {
		return nil, ch.failed(words, reasonNoProject, fmt.Sprintf("the rule %s matches no project that an earlier rule does not take", clean(a.Match)))
	}

	// Step 3: mint the new token.
	rec, value, err := ch.mintNew(sets)
	if err != nil {
		var me *errMint
		errors.As(err, &me)
		return nil, ch.failed(words, me.reason, ch.errText(withHint(err, l.cfg.GitLab.Host)))
	}

	// Step 4: write the new token in place. On failure write the old one
	// back, or delete the file, so no reader gets a cut token.
	if err := l.writeFile(l.cfg.TokenFile, value); err != nil {
		parts := []string{fmt.Sprintf("gitlab: write the token file: %v", err)}
		gone := l.cur == nil
		if l.cur != nil {
			if werr := l.writeFile(l.cfg.TokenFile, l.value); werr != nil {
				parts = append(parts, fmt.Sprintf("writing the old token back failed too: %v", werr))
				gone = true
			}
		}
		if gone {
			if rerr := l.removeFile(l.cfg.TokenFile); rerr != nil {
				parts = append(parts, fmt.Sprintf("deleting the token file failed: %v", rerr))
			}
			if l.cur != nil {
				parts = append(parts, "the session has no GitLab token in the container until the next change")
			}
		}
		ch.undo(rec)
		return nil, ch.failed(words, reasonTokenFile, parts...)
	}

	// The change is kept.
	oldRec := l.cur
	l.rules, l.projects = next, projects
	l.cur, l.value = &rec, value
	ch.head = append(ch.head, "control: add gitlab "+ruleWord(res.Number, nr), rulesLine(next))

	// Step 5: revoke the old token. A failure keeps the change.
	if oldRec != nil {
		if gone, _ := ch.revoke(ch.ctx, *oldRec, false); !gone {
			l.old = append(l.old, *oldRec)
		}
	}
	ch.flush("")
	res.Read, res.Write = len(sets[rules.Read]), len(sets[rules.Write])
	res.Warnings = ch.warnings
	return json.Marshal(res)
}

// Remove removes rules and swaps the token, see docs/spec/gitlab.md. It
// fails closed: the token file goes and the old token is revoked first.
// The rules stay as changed also when a later step fails, and the session
// then has no token until the next change.
func (l *Live) Remove(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var a RemoveArgs
	if err := decodeArgs(raw, &a); err != nil || len(a.Matches) == 0 {
		l.logf("fail remove gitlab reason=bad-request")
		return nil, control.UsageError("bad remove gitlab request")
	}
	for _, m := range a.Matches {
		if err := config.CheckGitLabMatch(m); err != nil {
			l.logf("fail remove gitlab reason=bad-match")
			return nil, control.UsageError("%v", err)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, ended(ctx)
	}
	for _, m := range a.Matches {
		if !slices.ContainsFunc(l.rules, func(r ListRule) bool { return strings.EqualFold(r.Match, m) }) {
			l.logf("fail remove gitlab %s reason=not-found", clean(m))
			return nil, control.UsageError("the session has no gitlab rule %s", m)
		}
	}
	var res RemoveResult
	var next []ListRule
	for _, r := range l.rules {
		if slices.ContainsFunc(a.Matches, func(m string) bool { return strings.EqualFold(r.Match, m) }) {
			res.Removed = append(res.Removed, r)
			continue
		}
		next = append(next, r)
	}
	words := failWords("remove", a.Matches...)

	ch := l.newChange(ctx)
	defer ch.cancel()
	ch.note = noteNoToken
	ch.retryOld()

	// Step 1: the change is kept from here on.
	l.rules = next
	ch.head = append(ch.head, "control: "+words, rulesLine(next))

	// Step 2: delete the token file, then revoke the old token. A failed
	// delete still revokes, then tries the delete again and fails.
	derr := l.removeFile(l.cfg.TokenFile)
	oldRec := l.cur
	l.cur, l.value = nil, ""
	var rerr error
	if oldRec != nil {
		var gone bool
		if gone, rerr = ch.revoke(ch.ctx, *oldRec, true); !gone {
			l.old = append(l.old, *oldRec)
		}
	}
	// After a failed second delete, empty the file, so it holds no valid
	// token.
	if derr != nil {
		if err := l.removeFile(l.cfg.TokenFile); err == nil {
			derr = fmt.Errorf("gitlab: delete the token file: %w, the second try worked", derr)
		} else if terr := l.truncateFile(l.cfg.TokenFile); terr == nil {
			derr = fmt.Errorf("gitlab: delete the token file: %w, emptied it instead", err)
		} else {
			derr = fmt.Errorf("gitlab: delete the token file: %w, emptying it failed too: %v", err, terr)
			ch.note = noteOldToken
		}
	}
	switch {
	case rerr != nil && derr != nil:
		return nil, ch.failed(words, reasonRevoke, ch.errText(rerr), derr.Error())
	case rerr != nil:
		return nil, ch.failed(words, reasonRevoke, ch.errText(rerr))
	case derr != nil:
		return nil, ch.failed(words, reasonTokenFile, derr.Error())
	}

	// Step 3: match the known projects against the rules that are left.
	sets, _, err := ch.match(next, l.projects, 0)
	if err != nil {
		return nil, ch.failed(words, reasonGitLabAPI, err.Error())
	}
	if len(sets[rules.Read]) == 0 && len(sets[rules.Write]) == 0 {
		ch.logf("gitlab: no project matches any rule or default grant, no token minted")
		ch.flush("")
		res.NoProject = true
		res.Warnings = ch.warnings
		return json.Marshal(res)
	}

	// Step 4: mint the new token.
	rec, value, err := ch.mintNew(sets)
	if err != nil {
		var me *errMint
		errors.As(err, &me)
		return nil, ch.failed(words, me.reason, ch.errText(withHint(err, l.cfg.GitLab.Host)))
	}

	// Step 5: write the new token.
	if err := l.writeFile(l.cfg.TokenFile, value); err != nil {
		parts := []string{fmt.Sprintf("gitlab: write the token file: %v", err)}
		if rerr := l.removeFile(l.cfg.TokenFile); rerr != nil {
			parts = append(parts, fmt.Sprintf("deleting the token file failed: %v", rerr))
		}
		ch.undo(rec)
		return nil, ch.failed(words, reasonTokenFile, parts...)
	}
	l.cur, l.value = &rec, value
	ch.flush("")
	res.Read, res.Write = len(sets[rules.Read]), len(sets[rules.Write])
	res.Warnings = ch.warnings
	return json.Marshal(res)
}

// List returns the rules and the default lines.
func (l *Live) List() (json.RawMessage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := ListItems{Section: true, Rules: slices.Clone(l.rules), Defaults: listDefaults(l.cfg.Defaults, l.projects)}
	if out.Rules == nil {
		out.Rules = []ListRule{}
	}
	return json.Marshal(out)
}

// Count is the number of rules.
func (l *Live) Count() (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.rules), true
}

// DefaultCount is the number of default lines for ps.
func (l *Live) DefaultCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(listDefaults(l.cfg.Defaults, l.projects))
}

// decodeArgs decodes a payload strictly: one JSON object, no unknown
// fields.
func decodeArgs(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return errors.New("no payload")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}
