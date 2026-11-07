package awscreds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"stillsuit/internal/control"
)

// RemoveRequest is the remove payload of the control channel. The add
// payload is AddRequest.
type RemoveRequest struct {
	Names []string `json:"names"`
}

// AddRequest is the add payload of the control channel. The command
// exports the profiles on the host and sends them with their secrets.
type AddRequest struct {
	Profiles []Profile `json:"profiles"`
}

// Item is one profile as list shows it. It holds no secret.
type Item struct {
	Name       string `json:"name"`
	Expiration string `json:"expiration"`
	Region     string `json:"region,omitempty"`
	Default    bool   `json:"default,omitempty"`
}

// ChangeResult is the answer to an add or a remove.
type ChangeResult struct {
	// Names are the profiles of the request, in its order.
	Names []string `json:"names"`
	// Refreshed are the added profiles the session had before.
	Refreshed []string `json:"refreshed,omitempty"`
	// Default is the default profile after the change, or "".
	Default string `json:"default"`
	// Count is the number of profiles after the change.
	Count int `json:"count"`
}

// Live is the aws kind of a running session. It keeps the profiles in
// memory and writes both files in place on every change. It implements
// control.Kind.
type Live struct {
	mu       sync.Mutex
	dir      string
	log      io.Writer
	profiles []Profile
}

// NewLive returns the kind for the files in dir, which hold profiles.
// log is the session log, nil writes nothing.
func NewLive(dir string, profiles []Profile, log io.Writer) *Live {
	return &Live{dir: dir, log: log, profiles: unique(profiles)}
}

var _ control.Kind = (*Live)(nil)

// Add adds or replaces the profiles of an AddRequest. It checks every
// value first. A refused value or a failed write changes nothing.
func (l *Live) Add(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var req AddRequest
	if err := json.Unmarshal(args, &req); err != nil || len(req.Profiles) == 0 {
		l.logf("fail add aws reason=bad-request")
		return nil, control.FailedError("the session got no AWS profile it can read")
	}
	for _, p := range req.Profiles {
		if err := Check(p); err != nil {
			l.logf("fail add aws reason=bad-value")
			return nil, control.FailedError("the session refuses the AWS profile: %v", err)
		}
	}
	add := unique(req.Profiles)
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	next := append([]Profile(nil), l.profiles...)
	var refreshed []string
	for _, p := range add {
		if i := index(next, p.Name); i >= 0 {
			next[i] = p
			refreshed = append(refreshed, p.Name)
		} else {
			next = append(next, p)
		}
	}
	if err := l.write(next); err != nil {
		l.logf("fail add aws %s reason=write", logNames(add))
		return nil, control.FailedError("cannot write the AWS files: %v", err)
	}
	l.profiles = next
	for _, p := range add {
		l.logf("add aws %s expires=%s", logWord(p.Name), p.Expiration)
	}
	return l.result(add, refreshed)
}

// Remove takes the profiles of a RemoveRequest out of both files. A
// profile the session does not have is a usage error, nothing changes.
func (l *Live) Remove(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var req RemoveRequest
	if err := json.Unmarshal(args, &req); err != nil || len(req.Names) == 0 {
		l.logf("fail remove aws reason=bad-request")
		return nil, control.UsageError("remove aws needs profile names")
	}
	var gone []Profile
	seen := map[string]bool{}
	for _, n := range req.Names {
		if seen[n] {
			continue
		}
		seen[n] = true
		i := index(l.profiles, n)
		if i < 0 {
			l.logf("fail remove aws reason=not-found")
			return nil, control.UsageError("the session has no AWS profile %q", n)
		}
		gone = append(gone, l.profiles[i])
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var next []Profile
	for _, p := range l.profiles {
		if !seen[p.Name] {
			next = append(next, p)
		}
	}
	if err := l.write(next); err != nil {
		l.logf("fail remove aws %s reason=write", logNames(gone))
		return nil, control.FailedError("cannot write the AWS files: %v", err)
	}
	l.profiles = next
	for _, p := range gone {
		l.logf("remove aws %s", logWord(p.Name))
	}
	return l.result(gone, nil)
}

// List returns one Item per profile, never a secret.
func (l *Live) List() (json.RawMessage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	def := Default(l.profiles)
	items := []Item{}
	for _, p := range l.profiles {
		items = append(items, Item{Name: p.Name, Expiration: p.Expiration, Region: p.Region, Default: p.Name == def})
	}
	return json.Marshal(items)
}

// Count returns the number of profiles. None shows "-".
func (l *Live) Count() (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.profiles), len(l.profiles) > 0
}

func (l *Live) result(changed []Profile, refreshed []string) (json.RawMessage, error) {
	r := ChangeResult{Refreshed: refreshed, Default: Default(l.profiles), Count: len(l.profiles)}
	for _, p := range changed {
		r.Names = append(r.Names, p.Name)
	}
	return json.Marshal(r)
}

// write renders profiles and writes both files in place. When a write
// fails, it writes the old content back, so the files change together or
// not at all.
func (l *Live) write(profiles []Profile) error {
	oldCreds, oldConf := Render(l.profiles)
	creds, conf := Render(profiles)
	credsPath, confPath := filepath.Join(l.dir, "credentials"), filepath.Join(l.dir, "config")
	if err := writeInPlace(credsPath, creds); err != nil {
		return errors.Join(err, restore(credsPath, oldCreds))
	}
	if err := writeInPlace(confPath, conf); err != nil {
		return errors.Join(err, restore(credsPath, oldCreds), restore(confPath, oldConf))
	}
	return nil
}

// restore writes the old content back after a failed write.
func restore(path string, data []byte) error {
	if err := writeInPlace(path, data); err != nil {
		return fmt.Errorf("restore %s: %w", filepath.Base(path), err)
	}
	return nil
}

func (l *Live) logf(format string, args ...any) {
	if l.log != nil {
		fmt.Fprintf(l.log, "control: "+format+"\n", args...)
	}
}

// Check refuses a profile that could break the ini files: a bad name, a
// value with a line break, another control character or "[", and a
// missing key, token or expiry. The error never shows a value.
func Check(p Profile) error {
	if err := CheckName(p.Name); err != nil {
		return errors.New("awscreds: a profile name that does not fit an ini section")
	}
	fields := []struct {
		name, value string
		need        bool
	}{
		{"access key id", p.AccessKeyID, true},
		{"secret access key", p.SecretAccessKey, true},
		{"session token", p.SessionToken, true},
		{"expiration", p.Expiration, true},
		{"region", p.Region, false},
	}
	for _, f := range fields {
		if f.need && f.value == "" {
			return fmt.Errorf("awscreds: profile %s has no %s", p.Name, f.name)
		}
		if strings.Contains(f.value, "[") || strings.ContainsFunc(f.value, badRune) {
			return fmt.Errorf("awscreds: profile %s: the %s has a line break, a control character or [", p.Name, f.name)
		}
	}
	if _, err := time.Parse(time.RFC3339, p.Expiration); err != nil {
		return fmt.Errorf("awscreds: profile %s: the expiration is not an RFC 3339 time", p.Name)
	}
	return nil
}

// badRune is a control character or a line break, also a Unicode one.
func badRune(r rune) bool {
	return unicode.IsControl(r) || r == 0x2028 || r == 0x2029
}

// unique drops later profiles of the same name.
func unique(profiles []Profile) []Profile {
	var out []Profile
	for _, p := range profiles {
		if index(out, p.Name) < 0 {
			out = append(out, p)
		}
	}
	return out
}

func index(profiles []Profile, name string) int {
	for i, p := range profiles {
		if p.Name == name {
			return i
		}
	}
	return -1
}

// logWord returns a name as it is when it is a plain word, quoted
// otherwise, so it cannot add a field to the log line.
func logWord(w string) string {
	if w == "" || strings.ContainsFunc(w, func(r rune) bool {
		return r <= ' ' || r == '"' || r == '\\' || r == '=' || r >= 0x7f
	}) {
		return strconv.Quote(w)
	}
	return w
}

func logNames(profiles []Profile) string {
	var out []string
	for _, p := range profiles {
		out = append(out, logWord(p.Name))
	}
	return strings.Join(out, " ")
}
