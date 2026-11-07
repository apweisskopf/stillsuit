package sshagent

// The ssh kind of the control channel: add ssh, remove ssh and list ssh
// change and show the allowlist of a running session. See
// docs/spec/control.md#ssh and docs/spec/ssh.md#changes-during-a-session.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/sshagent/rules"
)

// Sources of an entry in KindItem.
const (
	SourceConfig = "config"
	SourceAdded  = "added"
)

// KindArgs is the payload of add ssh and remove ssh.
type KindArgs struct {
	// Entries are user@host or user@host:port, as written.
	Entries []string `json:"entries"`
}

// KindResult is the result of add ssh and remove ssh.
type KindResult struct {
	// Done are the entries added or removed, in the order given.
	Done []KindItem `json:"done"`
	// Already are the entries of an add that the session already has.
	Already []string `json:"already,omitempty"`
	// Warnings of the checks, for example a host agent without keys.
	Warnings []string `json:"warnings,omitempty"`
}

// KindItem is one entry. The list of the kind is a []KindItem in list
// order.
type KindItem struct {
	Entry  string `json:"entry"`
	Source string `json:"source"`
	Keys   int    `json:"keys"`
	CAs    int    `json:"cas"`
}

// Checker runs the checks of the start for new entries: the host agent of
// the start, ssh -G, the known_hosts paths and files and a usable key. It
// returns the entries with their keys in the order given, and the revoked
// keys of every file it read. known are the revoked keys the session has.
// They never count as a key of a new entry. A failed check returns a
// *CheckError. A cancelled ctx returns an error that wraps ctx.Err().
type Checker func(ctx context.Context, hosts []config.SSHHost, known []ssh.PublicKey) (Checked, error)

// Checked is what a Checker found.
type Checked struct {
	Hosts    []HostKeys
	Revoked  []ssh.PublicKey
	Warnings []string
}

// CheckError is a failed check. Reason is short, for the fail line of
// the log, for example "no-usable-key". Err holds the lines for the
// developer, the same as at start.
type CheckError struct {
	Reason string
	Err    error
}

func (e *CheckError) Error() string { return e.Err.Error() }
func (e *CheckError) Unwrap() error { return e.Err }

// KindConfig is the input to NewKind.
type KindConfig struct {
	// Hosts and Revoked are the entries and the revoked keys of the
	// start, the same that the filter and the ssh/ dir got.
	Hosts   []HostKeys
	Revoked []ssh.PublicKey
	// Update makes a new allowlist current in the filter, see
	// Filter.Update.
	Update func(hosts []HostKeys, revoked []ssh.PublicKey) error
	// KnownHosts is the path of the session known_hosts, see
	// KnownHostsFile. It is rewritten in place for every change.
	KnownHosts string
	// Check runs the checks for new entries.
	Check Checker
	// Log is the session log.
	Log io.Writer
}

// Kind is the session side of the ssh kind. It implements control.Kind.
type Kind struct {
	cfg KindConfig

	mu sync.Mutex
	// entries are the allowed entries in list order. Each keeps the
	// keys read for it, at start or at its add.
	entries []kindEntry
	// revoked only grows. Every revoked key of every file read applies
	// to every host.
	revoked []ssh.PublicKey
}

type kindEntry struct {
	hk    HostKeys
	added bool
}

var _ control.Kind = (*Kind)(nil)

// NewKind returns the ssh kind with the entries of the start.
func NewKind(cfg KindConfig) *Kind {
	k := &Kind{cfg: cfg}
	if k.cfg.Log == nil {
		k.cfg.Log = io.Discard
	}
	for _, hk := range cfg.Hosts {
		k.entries = append(k.entries, kindEntry{hk: hk})
	}
	k.revoked = mergeRevoked(nil, cfg.Revoked)
	return k
}

// mergeRevoked returns a new list with the keys of have, then those of
// more that are not in it yet.
func mergeRevoked(have, more []ssh.PublicKey) []ssh.PublicKey {
	out := append([]ssh.PublicKey(nil), have...)
	seen := map[string]bool{}
	for _, key := range have {
		seen[string(key.Marshal())] = true
	}
	for _, key := range more {
		if blob := string(key.Marshal()); !seen[blob] {
			seen[blob] = true
			out = append(out, key)
		}
	}
	return out
}

// parseEntries parses the payload. A bad entry is a usage error. The
// value is not logged, it comes from outside the session. Duplicates
// count once.
func parseEntries(args json.RawMessage, op string) ([]config.SSHHost, error) {
	var a KindArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, control.UsageError("bad %s ssh payload", op)
	}
	if len(a.Entries) == 0 {
		return nil, control.UsageError("%s ssh needs USER@HOST[:PORT]", op)
	}
	var hosts []config.SSHHost
	for _, e := range a.Entries {
		h, err := config.ParseSSHHost(e)
		if err != nil {
			return nil, control.UsageError("ssh entry %q: %v", e, err)
		}
		hosts = append(hosts, h)
	}
	return config.DedupSSHHosts(hosts), nil
}

// find returns the index of the entry equal to h by the duplicate rule,
// or -1.
func (k *Kind) find(h config.SSHHost) int {
	for i, e := range k.entries {
		if e.hk.Host.Same(h) {
			return i
		}
	}
	return -1
}

// Add checks the new entries like at start and appends them to the
// list. All entries pass the checks, or nothing changes.
func (k *Kind) Add(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	hosts, err := parseEntries(args, control.OpAdd)
	if err != nil {
		k.logf("fail add ssh reason=bad-request")
		return nil, err
	}
	var res KindResult
	var fresh []config.SSHHost
	for _, h := range hosts {
		if k.find(h) >= 0 {
			res.Already = append(res.Already, h.String())
		} else {
			fresh = append(fresh, h)
		}
	}
	if len(fresh) == 0 {
		return json.Marshal(res)
	}
	words := entryWords(fresh)

	checked, err := k.cfg.Check(ctx, fresh, k.revoked)
	if ctx.Err() != nil {
		k.logf("fail add ssh %s reason=ending", words)
		return nil, ctx.Err()
	}
	if err != nil {
		reason := "check"
		var ce *CheckError
		if errors.As(err, &ce) && ce.Reason != "" {
			reason = ce.Reason
		}
		k.logf("fail add ssh %s reason=%s", words, reason)
		return nil, control.FailedError("%v", err)
	}
	if len(checked.Hosts) != len(fresh) {
		k.logf("fail add ssh %s reason=check", words)
		return nil, control.FailedError("the SSH checks returned %d entries for %d", len(checked.Hosts), len(fresh))
	}
	for i, hk := range checked.Hosts {
		if hk.Host != (config.SSHHost{}) && !hk.Host.Same(fresh[i]) {
			k.logf("fail add ssh %s reason=check", words)
			return nil, control.FailedError("the SSH checks returned %s for %s", hk.Host, fresh[i])
		}
	}

	// Added entries go to the end of the list.
	before := len(k.entries)
	entries := append([]kindEntry(nil), k.entries...)
	for i, hk := range checked.Hosts {
		// The entry as the developer wrote it.
		hk.Host = fresh[i]
		entries = append(entries, kindEntry{hk: hk, added: true})
	}
	if err := k.apply(entries, mergeRevoked(k.revoked, checked.Revoked)); err != nil {
		k.logf("fail add ssh %s reason=apply", words)
		return nil, control.FailedError("%v", err)
	}

	// Host lines for each name form that is new to the list.
	known := map[string]bool{}
	for _, e := range k.entries[:before] {
		known[rules.LowerASCII(KnownHostsName(e.hk.Host))] = true
	}
	var newHosts []HostKeys
	for _, e := range k.entries[before:] {
		if !known[rules.LowerASCII(KnownHostsName(e.hk.Host))] {
			newHosts = append(newHosts, e.hk)
		}
	}
	for _, l := range hostLines(newHosts) {
		fmt.Fprintf(k.cfg.Log, "sshagent: %s\n", l)
	}
	for _, e := range k.entries[before:] {
		item := e.item()
		k.logf("add ssh %s keys=%d cas=%d", item.Entry, item.Keys, item.CAs)
		res.Done = append(res.Done, item)
	}
	res.Warnings = checked.Warnings
	return json.Marshal(res)
}

// Remove takes entries away. An entry that the session does not have is
// a usage error, and nothing changes.
func (k *Kind) Remove(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	hosts, err := parseEntries(args, control.OpRemove)
	if err != nil {
		k.logf("fail remove ssh reason=bad-request")
		return nil, err
	}
	drop := map[int]bool{}
	var missing []string
	for _, h := range hosts {
		if i := k.find(h); i >= 0 {
			drop[i] = true
		} else {
			missing = append(missing, h.String())
		}
	}
	if len(missing) > 0 {
		k.logf("fail remove ssh %s reason=not-found", entryWords(hosts))
		return nil, control.UsageError("the session does not allow %s", strings.Join(missing, ", "))
	}
	var entries []kindEntry
	var res KindResult
	for i, e := range k.entries {
		if drop[i] {
			res.Done = append(res.Done, e.item())
		} else {
			entries = append(entries, e)
		}
	}
	if err := k.apply(entries, k.revoked); err != nil {
		k.logf("fail remove ssh %s reason=apply", entryWords(hosts))
		return nil, control.FailedError("%v", err)
	}
	for _, it := range res.Done {
		k.logf("remove ssh %s", it.Entry)
	}
	return json.Marshal(res)
}

// apply writes known_hosts in place and makes the new list current in
// the filter. On an error it puts the old known_hosts back and keeps the
// old state.
func (k *Kind) apply(entries []kindEntry, revoked []ssh.PublicKey) error {
	hosts := hostKeysOf(entries)
	if err := WriteKnownHosts(k.cfg.KnownHosts, hosts, revoked); err != nil {
		k.restore()
		return fmt.Errorf("write known_hosts: %w", err)
	}
	if err := k.cfg.Update(hosts, revoked); err != nil {
		k.restore()
		return err
	}
	k.entries, k.revoked = entries, revoked
	return nil
}

// restore writes known_hosts for the current state. It is best effort,
// the change already failed.
func (k *Kind) restore() {
	WriteKnownHosts(k.cfg.KnownHosts, hostKeysOf(k.entries), k.revoked)
}

// List returns the entries in list order.
func (k *Kind) List() (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	items := []KindItem{}
	for _, e := range k.entries {
		items = append(items, e.item())
	}
	return json.Marshal(items)
}

// Count returns the number of entries. None shows "-".
func (k *Kind) Count() (int, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.entries), len(k.entries) > 0
}

func (k *Kind) logf(format string, args ...any) {
	fmt.Fprintf(k.cfg.Log, "control: "+format+"\n", args...)
}

func (e kindEntry) item() KindItem {
	src := SourceConfig
	if e.added {
		src = SourceAdded
	}
	return KindItem{Entry: e.hk.Host.String(), Source: src, Keys: len(e.hk.Keys), CAs: len(e.hk.CAKeys)}
}

func hostKeysOf(entries []kindEntry) []HostKeys {
	hosts := make([]HostKeys, len(entries))
	for i, e := range entries {
		hosts[i] = e.hk
	}
	return hosts
}

// entryWords joins entries for a log line. They passed ParseSSHHost, so
// they hold no space or control character.
func entryWords(hosts []config.SSHHost) string {
	w := make([]string, len(hosts))
	for i, h := range hosts {
		w[i] = h.String()
	}
	return strings.Join(w, " ")
}
