package app

// The egress kind of the control channel: add egress, remove egress and
// list egress change and show the egress list of a running session. The
// automatic entries follow the ssh and tfc kinds. See
// docs/spec/egress.md#changes-during-a-session.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/sshagent"
)

// EgressArgs is the payload of add egress and remove egress.
type EgressArgs struct {
	// Entries are host or host:port, as written.
	Entries []string `json:"entries"`
}

// EgressResult is the result of add egress and remove egress.
type EgressResult struct {
	// Done are the entries added or removed. An add keeps the order given,
	// a remove the order of the list.
	Done []string `json:"done"`
	// Already are the entries of an add that the session already has.
	Already []string `json:"already,omitempty"`
	// Services are the services of each automatic entry after the change. An
	// entry in Done of a remove that is here stays open for them.
	Services map[string]string `json:"services,omitempty"`
}

// EgressItem is one entry of the list.
type EgressItem struct {
	Entry string `json:"entry"`
	// Source is "config" or "added", or SourceAuto for an entry that is not
	// on the list.
	Source string `json:"source"`
	// Services are the services that need the entry, joined with a comma.
	Services string `json:"services,omitempty"`
}

// SourceAuto is the source of an entry that is only automatic.
const SourceAuto = "auto"

// EgressList is the list payload of the kind. DenyLog is empty in a session
// with open egress.
type EgressList struct {
	Entries []EgressItem `json:"entries"`
	DenyLog string       `json:"deny_log,omitempty"`
}

type egressKindConfig struct {
	// List is the list of the start.
	List []config.EgressEntry
	// Auto are the automatic entries of the start.
	Auto autoEntries
	// Apply writes the policy for a new list and signals the holder. Nil
	// means no filter runs, egress is open.
	Apply func(ctx context.Context, list []config.EgressEntry) error
	// DenyLog is the dir of the deny log.
	DenyLog string
	Log     io.Writer
}

// egressKind is the session side of the egress kind. It implements
// control.Kind.
type egressKind struct {
	cfg egressKindConfig
	// current works out the automatic entries as the services are now. They
	// are those of the start until follow is called.
	current func() (autoEntries, error)

	mu      sync.Mutex
	entries []config.EgressEntry
	// added[i] is true for an entry added in the session.
	added []bool
	auto  autoEntries
}

var _ control.Kind = (*egressKind)(nil)

func newEgressKind(cfg egressKindConfig) *egressKind {
	k := &egressKind{cfg: cfg, entries: cfg.List, auto: cfg.Auto}
	k.added = make([]bool, len(cfg.List))
	k.current = func() (autoEntries, error) { return cfg.Auto, nil }
	return k
}

// parseEgressArgs parses the payload. A bad entry is a usage error. The value
// is not logged, it comes from outside the session.
func parseEgressArgs(args json.RawMessage, op string) ([]config.EgressEntry, error) {
	var a EgressArgs
	if err := json.Unmarshal(args, &a); err != nil || len(a.Entries) == 0 {
		return nil, control.UsageError("%s egress needs HOST or HOST:PORT", op)
	}
	var out []config.EgressEntry
	for _, s := range a.Entries {
		e, err := config.ParseEgressEntry(s)
		if err != nil {
			return nil, control.UsageError("egress entry %q: %v", s, err)
		}
		out = append(out, e)
	}
	return out, nil
}

func findEgress(list []config.EgressEntry, e config.EgressEntry) int {
	return slices.IndexFunc(list, func(o config.EgressEntry) bool { return o.Key() == e.Key() })
}

// apply works out the automatic entries, writes the policy with the list and
// makes both current. On an error both stay as they were.
func (k *egressKind) apply(ctx context.Context, entries []config.EgressEntry, added []bool) error {
	auto, err := k.current()
	if err != nil {
		return err
	}
	if err := k.cfg.Apply(ctx, withAuto(entries, auto.list)); err != nil {
		return err
	}
	if w := egressWords(auto.list); w != egressWords(k.auto.list) {
		fmt.Fprintf(k.cfg.Log, "egress: auto %s\n", w)
	}
	k.entries, k.added, k.auto = entries, added, auto
	return nil
}

// follow makes the automatic entries follow the ssh and tfc kinds. It returns
// the kinds to register in their place.
func (k *egressKind) follow(gl *config.GitLab, ssh, tfc control.Kind) (control.Kind, control.Kind) {
	k.current = func() (autoEntries, error) {
		var items []sshagent.KindItem
		var teams []json.RawMessage
		rawSSH, sshErr := ssh.List()
		rawTFC, tfcErr := tfc.List()
		if err := errors.Join(sshErr, tfcErr, json.Unmarshal(rawSSH, &items), json.Unmarshal(rawTFC, &teams)); err != nil {
			return autoEntries{}, err
		}
		var hosts []config.SSHHost
		for _, it := range items {
			h, err := config.ParseSSHHost(it.Entry)
			if err != nil {
				return autoEntries{}, err
			}
			hosts = append(hosts, h)
		}
		return autoEgress(gl, hosts, len(teams) > 0), nil
	}
	return &followedKind{ssh, control.KindSSH, k}, &followedKind{tfc, control.KindTFC, k}
}

// followedKind is the ssh or tfc kind of a session with automatic entries.
// It writes the policy after every add and remove.
type followedKind struct {
	control.Kind
	name   string
	egress *egressKind
}

func (f *followedKind) Add(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	res, err := f.Kind.Add(ctx, args)
	return f.sync(ctx, control.OpAdd, res, err)
}

func (f *followedKind) Remove(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	res, err := f.Kind.Remove(ctx, args)
	return f.sync(ctx, control.OpRemove, res, err)
}

// sync writes the policy after a change that returned res and err. It runs
// also after a failed change, because a failed remove tfc still takes the
// team out. A failed write does not undo the change. An ending session
// answers what the kind returned.
func (f *followedKind) sync(ctx context.Context, op string, res json.RawMessage, err error) (json.RawMessage, error) {
	if ctx.Err() != nil {
		return res, err
	}
	k := f.egress
	k.mu.Lock()
	defer k.mu.Unlock()
	werr := k.apply(ctx, k.entries, k.added)
	if werr == nil || ctx.Err() != nil {
		return res, err
	}
	fmt.Fprintf(k.cfg.Log, "control: fail %s %s reason=egress\n", op, f.name)
	if err == nil {
		return nil, control.FailedError("the %s change stands, but its egress entries are not up to date: %v. Any add or remove of ssh or tfc tries again", f.name, werr)
	}
	// The code stays that of the kind.
	ce := &control.Error{Code: control.CodeFailed, Message: err.Error()}
	errors.As(err, &ce)
	return nil, &control.Error{Code: ce.Code, Message: fmt.Sprintf("%s\nthe egress entries are not up to date: %v", ce.Message, werr)}
}

// change runs one add or remove. It takes the lock, refuses a session with
// open egress, parses the payload and lets build work out the new list. The new
// list becomes current when it names entries in res.Done. On an error from
// build or from Apply the old list stays.
func (k *egressKind) change(ctx context.Context, op string, args json.RawMessage,
	build func(list []config.EgressEntry) (entries []config.EgressEntry, added []bool, res EgressResult, err error)) (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.cfg.Apply == nil {
		fmt.Fprintf(k.cfg.Log, "control: fail %s egress reason=open\n", op)
		return nil, control.FailedError("egress is open in this session, it started with \"egress\": [\"*\"]")
	}
	list, err := parseEgressArgs(args, op)
	if err != nil {
		fmt.Fprintf(k.cfg.Log, "control: fail %s egress reason=bad-request\n", op)
		return nil, err
	}
	entries, added, res, err := build(list)
	if err != nil {
		return nil, err
	}
	if len(res.Done) > 0 {
		done := strings.Join(res.Done, " ")
		if err := k.apply(ctx, entries, added); err != nil {
			fmt.Fprintf(k.cfg.Log, "control: fail %s egress %s reason=apply\n", op, done)
			return nil, control.FailedError("%v", err)
		}
		fmt.Fprintf(k.cfg.Log, "egress: list %s\n", egressWords(entries))
		fmt.Fprintf(k.cfg.Log, "control: %s egress %s\n", op, done)
		res.Services = k.auto.services
	}
	return json.Marshal(res)
}

// Add appends the new entries to the list. Duplicates in the payload count
// once.
func (k *egressKind) Add(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	return k.change(ctx, control.OpAdd, args, func(list []config.EgressEntry) ([]config.EgressEntry, []bool, EgressResult, error) {
		var res EgressResult
		entries, added := slices.Clone(k.entries), slices.Clone(k.added)
		for _, e := range list {
			if i := findEgress(entries, e); i >= 0 {
				// An index below the old length is an entry of the session.
				if i < len(k.entries) {
					res.Already = append(res.Already, egressString(e))
				}
				continue
			}
			entries, added = append(entries, e), append(added, true)
			res.Done = append(res.Done, egressString(e))
		}
		return entries, added, res, nil
	})
}

// Remove takes entries away. An entry that the session does not have is a
// usage error, and nothing changes.
func (k *egressKind) Remove(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	return k.change(ctx, control.OpRemove, args, func(list []config.EgressEntry) ([]config.EgressEntry, []bool, EgressResult, error) {
		drop := map[int]bool{}
		for _, e := range list {
			i := findEgress(k.entries, e)
			if s := k.auto.services[e.Key()]; i < 0 && s != "" {
				fmt.Fprintf(k.cfg.Log, "control: fail remove egress reason=automatic\n")
				if first, _, _ := strings.Cut(s, ", "); first == "claude" || first == "gitlab" {
					return nil, nil, EgressResult{}, control.UsageError("egress entry %s is open for %s, which cannot be removed from a session. To keep it closed, start one with \"auto_egress\": false", egressString(e), first)
				}
				return nil, nil, EgressResult{}, control.UsageError("egress entry %s is open for %s, remove that instead", egressString(e), s)
			}
			if i < 0 {
				fmt.Fprintf(k.cfg.Log, "control: fail remove egress reason=not-found\n")
				return nil, nil, EgressResult{}, control.UsageError("the session does not have egress entry %s", egressString(e))
			}
			drop[i] = true
		}
		var res EgressResult
		var entries []config.EgressEntry
		var added []bool
		for i, e := range k.entries {
			if drop[i] {
				res.Done = append(res.Done, egressString(e))
			} else {
				entries, added = append(entries, e), append(added, k.added[i])
			}
		}
		return entries, added, res, nil
	})
}

// List returns the entries in list order, then the automatic ones, and the
// deny log.
func (k *egressKind) List() (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	l := EgressList{Entries: []EgressItem{}, DenyLog: k.cfg.DenyLog}
	for i, e := range withAuto(k.entries, k.auto.list) {
		src := "config"
		if i >= len(k.entries) {
			src = SourceAuto
		} else if k.added[i] {
			src = "added"
		}
		l.Entries = append(l.Entries, EgressItem{Entry: egressString(e), Source: src, Services: k.auto.services[e.Key()]})
	}
	return json.Marshal(l)
}

// Count returns nothing, ps has no column for the list.
func (k *egressKind) Count() (int, bool) { return 0, false }
