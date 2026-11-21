package ghproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/ghproxy/rules"
)

// Sources of a rule in the session list.
const (
	// SourceConfig is a rule from the github section of the config.
	SourceConfig = "config"
	// SourceAdded is a rule added with stillsuit add github.
	SourceAdded = "added"
)

// AddArgs is the payload of add github.
type AddArgs struct {
	Match       string `json:"match"`
	Permissions string `json:"permissions"`
	// Last puts the rule at the end of the list instead of the front.
	Last bool `json:"last,omitempty"`
}

// AddResult is the answer to add github.
type AddResult struct {
	// Number is the number of the new rule, counted from 1.
	Number int `json:"number"`
	// Rule is the new rule.
	Rule ListRule `json:"rule"`
	// Replaced are the rules with the same match that the add removed.
	Replaced []ListRule `json:"replaced,omitempty"`
	// Started is true when the session had no github section before.
	Started bool `json:"started,omitempty"`
}

// RemoveArgs is the payload of remove github.
type RemoveArgs struct {
	Matches []string `json:"matches"`
}

// RemoveResult is the answer to remove github.
type RemoveResult struct {
	// Removed are the rules that the remove took, in list order.
	Removed []ListRule `json:"removed"`
	// Left is the number of rules after the remove.
	Left int `json:"left"`
	// Defaults is the number of active default grants, which a remove
	// never takes.
	Defaults int `json:"defaults,omitempty"`
}

// ListItems is the list of github. Rules are in order, so rule n is
// Rules[n-1].
type ListItems struct {
	// Section is false when the session has no github section and no rule
	// was added.
	Section bool       `json:"section"`
	Rules   []ListRule `json:"rules"`
	// Defaults are the active default grants for the current repo. They
	// have no number.
	Defaults []ListDefault `json:"defaults,omitempty"`
}

// ListDefault is one active default grant.
type ListDefault struct {
	Repo        string `json:"repo"`
	Permissions string `json:"permissions"`
	// Remote is the remote name, already escaped.
	Remote string `json:"remote"`
}

// ListRule is one rule of the session list.
type ListRule struct {
	Match       string `json:"match"`
	Permissions string `json:"permissions"`
	// Source is SourceConfig or SourceAdded.
	Source string `json:"source"`
}

// ruleSet is one state of the session rules. It never changes once it is
// stored, so a request can keep it for its whole run. cfg.Defaults holds
// the default grants of the current repo, cfg.Sets the placeholder sets.
// They are fixed at start, and every change carries them over.
type ruleSet struct {
	cfg rules.Config
	// src holds the source of each rule, same length as cfg.Rules.
	src []string
}

// liveRules holds the current rules. Requests load them without a lock,
// changes take mu.
type liveRules struct {
	mu  sync.Mutex
	cur atomic.Pointer[ruleSet]
}

func newLiveRules(start rules.Config) *liveRules {
	rs := &ruleSet{cfg: rules.Config{HasSection: start.HasSection, Defaults: slices.Clone(start.Defaults), Sets: start.Sets}}
	for _, r := range start.Rules {
		rs.cfg.Rules = append(rs.cfg.Rules, r)
		rs.src = append(rs.src, SourceConfig)
	}
	l := &liveRules{}
	l.cur.Store(rs)
	return l
}

func (l *liveRules) load() *ruleSet { return l.cur.Load() }

// Kind returns the session side of the github kind for the control
// channel. It changes the rules that this proxy checks.
func (p *Proxy) Kind() control.Kind { return &githubKind{p: p} }

type githubKind struct{ p *Proxy }

func (k *githubKind) logf(format string, args ...any) {
	k.p.log.printf("control: "+format, args...)
}

// logRules writes the whole list. Later rule numbers refer to it.
func (k *githubKind) logRules(rs *ruleSet) {
	var b strings.Builder
	b.WriteString("github rules")
	if len(rs.cfg.Rules) == 0 {
		b.WriteString(" none")
	}
	for i, r := range rs.cfg.Rules {
		b.WriteString(" " + ruleWord(i+1, r))
	}
	k.logf("%s", b.String())
}

// ruleWord is n=match:permission. Both values passed the config checks, so
// they hold no space or line break.
func ruleWord(n int, r rules.Rule) string {
	return strconv.Itoa(n) + "=" + clean(r.Match) + ":" + clean(string(r.Permission))
}

func (k *githubKind) Add(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var a AddArgs
	if err := decodeArgs(raw, &a); err != nil {
		k.logf("fail add github reason=bad-request")
		return nil, control.UsageError("bad add github request")
	}
	if err := config.CheckGitHubRule(a.Match, a.Permissions); err != nil {
		k.logf("fail add github %s reason=bad-rule", clean(a.Match))
		return nil, control.UsageError("%v", err)
	}
	l := k.p.rules
	l.mu.Lock()
	defer l.mu.Unlock()
	old := l.load()
	nr := rules.Rule{Match: a.Match, Permission: rules.Permission(a.Permissions)}
	next := &ruleSet{cfg: rules.Config{HasSection: true, Defaults: old.cfg.Defaults, Sets: old.cfg.Sets}}
	var res AddResult
	res.Started = !old.cfg.HasSection
	if !a.Last {
		next.add(nr, SourceAdded)
	}
	for i, r := range old.cfg.Rules {
		if strings.EqualFold(r.Match, a.Match) {
			res.Replaced = append(res.Replaced, listRule(r, old.src[i]))
			continue
		}
		next.add(r, old.src[i])
	}
	if a.Last {
		next.add(nr, SourceAdded)
	}
	res.Rule = listRule(nr, SourceAdded)
	res.Number = 1
	if a.Last {
		res.Number = len(next.cfg.Rules)
	}
	l.cur.Store(next)
	k.logf("add github %s", ruleWord(res.Number, nr))
	k.logRules(next)
	return json.Marshal(res)
}

func (k *githubKind) Remove(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var a RemoveArgs
	if err := decodeArgs(raw, &a); err != nil || len(a.Matches) == 0 {
		k.logf("fail remove github reason=bad-request")
		return nil, control.UsageError("bad remove github request")
	}
	for _, m := range a.Matches {
		if err := config.CheckGitHubMatch(m); err != nil {
			k.logf("fail remove github reason=bad-match")
			return nil, control.UsageError("%v", err)
		}
	}
	l := k.p.rules
	l.mu.Lock()
	defer l.mu.Unlock()
	old := l.load()
	taken := func(r rules.Rule) bool {
		for _, m := range a.Matches {
			if strings.EqualFold(r.Match, m) {
				return true
			}
		}
		return false
	}
	for _, m := range a.Matches {
		found := false
		for _, r := range old.cfg.Rules {
			if strings.EqualFold(r.Match, m) {
				found = true
				break
			}
		}
		if !found {
			k.logf("fail remove github %s reason=not-found", clean(m))
			return nil, control.UsageError("the session has no github rule %s", m)
		}
	}
	next := &ruleSet{cfg: rules.Config{HasSection: true, Defaults: old.cfg.Defaults, Sets: old.cfg.Sets}}
	var res RemoveResult
	for i, r := range old.cfg.Rules {
		if taken(r) {
			res.Removed = append(res.Removed, listRule(r, old.src[i]))
			continue
		}
		next.add(r, old.src[i])
	}
	res.Left = len(next.cfg.Rules)
	res.Defaults = len(next.defaults())
	l.cur.Store(next)
	var words []string
	for _, m := range a.Matches {
		words = append(words, clean(m))
	}
	k.logf("remove github %s", strings.Join(words, " "))
	k.logRules(next)
	return json.Marshal(res)
}

func (k *githubKind) List() (json.RawMessage, error) {
	rs := k.p.rules.load()
	out := ListItems{Section: rs.cfg.HasSection, Rules: []ListRule{}}
	for i, r := range rs.cfg.Rules {
		out.Rules = append(out.Rules, listRule(r, rs.src[i]))
	}
	out.Defaults = rs.defaults()
	return json.Marshal(out)
}

func (k *githubKind) Count() (int, bool) {
	rs := k.p.rules.load()
	return len(rs.cfg.Rules), rs.cfg.HasSection
}

// DefaultCount is the number of active default grants for ps.
func (k *githubKind) DefaultCount() int { return len(k.p.rules.load().defaults()) }

// defaults lists the default grants that grant something. A level of no
// grants nothing and is not shown.
func (rs *ruleSet) defaults() []ListDefault {
	var out []ListDefault
	for _, d := range rs.cfg.Defaults {
		if d.Permission != rules.PermRead && d.Permission != rules.PermWrite {
			continue
		}
		out = append(out, ListDefault{Repo: clean(d.Repo), Permissions: string(d.Permission), Remote: rules.ToPrintable(d.Remote)})
	}
	return out
}

func (rs *ruleSet) add(r rules.Rule, src string) {
	rs.cfg.Rules = append(rs.cfg.Rules, r)
	rs.src = append(rs.src, src)
}

func listRule(r rules.Rule, src string) ListRule {
	return ListRule{Match: r.Match, Permissions: string(r.Permission), Source: src}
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
		return fmt.Errorf("trailing data")
	}
	return nil
}
