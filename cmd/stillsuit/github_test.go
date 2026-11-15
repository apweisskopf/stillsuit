package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"stillsuit/internal/control"
	"stillsuit/internal/ghproxy"
	"stillsuit/internal/picker"
)

// githubSessionKind is the session side of github in these tests. It
// keeps the payloads it got and answers from list.
type githubSessionKind struct {
	mu      sync.Mutex
	list    ghproxy.ListItems
	adds    []ghproxy.AddArgs
	removes []ghproxy.RemoveArgs
}

func (k *githubSessionKind) Add(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var a ghproxy.AddArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, control.UsageError("bad")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.adds = append(k.adds, a)
	n := 1
	if a.Last {
		n = len(k.list.Rules) + 1
	}
	return json.Marshal(ghproxy.AddResult{Number: n, Rule: ghproxy.ListRule{Match: a.Match, Permissions: a.Permissions, Source: ghproxy.SourceAdded},
		Replaced: []ghproxy.ListRule{{Match: "O/R", Permissions: "read", Source: ghproxy.SourceConfig}}})
}

func (k *githubSessionKind) Remove(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var a ghproxy.RemoveArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, control.UsageError("bad")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.removes = append(k.removes, a)
	return json.Marshal(ghproxy.RemoveResult{Removed: []ghproxy.ListRule{{Match: a.Matches[0], Permissions: "write", Source: ghproxy.SourceAdded}}})
}

func (k *githubSessionKind) List() (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return json.Marshal(k.list)
}

func (k *githubSessionKind) Count() (int, bool) { return len(k.list.Rules), k.list.Section }

func (k *githubSessionKind) DefaultCount() int { return len(k.list.Defaults) }

// startGitHubSession starts a session whose only kind is k.
func (h *harness) startGitHubSession(k *githubSessionKind) {
	h.t.Helper()
	s := h.startSession(sessionOpts{noServer: true})
	reg := control.NewRegistry()
	reg.Register(control.KindGitHub, k)
	srv, err := control.Start(control.Config{Dir: s.Dir, Version: testVersion, Kinds: reg, Log: s.Log})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { srv.Close() })
}

func addArgs(match, perm string, last bool) ghproxy.AddArgs {
	return ghproxy.AddArgs{Match: match, Permissions: perm, Last: last}
}

var twoRules = ghproxy.ListItems{Section: true, Rules: []ghproxy.ListRule{
	{Match: "myorg/app", Permissions: "write", Source: ghproxy.SourceAdded},
	{Match: "myorg/*", Permissions: "read", Source: ghproxy.SourceConfig},
}}

func TestGitHubAddArgs(t *testing.T) {
	h := newHarness(t)
	e := h.env.kindEnv(context.Background(), control.Info{})
	for _, tc := range []struct {
		name   string
		values []string
		last   bool
		want   any
		msg    string
	}{
		{name: "both", values: []string{"o/r", "write"}, want: ghproxy.AddArgs{Match: "o/r", Permissions: "write"}},
		{name: "last", values: []string{"o/*", "read"}, last: true, want: ghproxy.AddArgs{Match: "o/*", Permissions: "read", Last: true}},
		{name: "nothing", last: true, msg: "add github needs MATCH and PERMISSIONS"},
		{name: "no permissions", values: []string{"o/r"}, msg: "add github needs PERMISSIONS after MATCH"},
		{name: "too many", values: []string{"o/r", "read", "x"}, last: true, msg: "add github takes MATCH and PERMISSIONS"},
		{name: "bad match", values: []string{"o.x/r", "read"}, msg: "owner names have no dots"},
		{name: "bad match alone", values: []string{"onlyowner"}, msg: "must be owner/repo"},
		{name: "bad permissions", values: []string{"o/r", "admin"}, msg: "unknown permissions"},
		{name: "permissions case", values: []string{"o/r", "Read"}, msg: "unknown permissions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := githubCmd{}.AddArgs(e, tc.values, tc.last)
			if tc.msg != "" {
				ce, ok := err.(*cmdError)
				if !ok || ce.code != 2 || !strings.Contains(ce.msg, tc.msg) {
					t.Errorf("got %v, want code 2 with %q", err, tc.msg)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

func TestGitHubRemoveArgs(t *testing.T) {
	got, err := githubCmd{}.RemoveArgs(nil, []string{"o/r", "x/*"})
	if err != nil || !reflect.DeepEqual(got, ghproxy.RemoveArgs{Matches: []string{"o/r", "x/*"}}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := (githubCmd{}).RemoveArgs(nil, []string{"o/r", "bad"}); err == nil || err.(*cmdError).code != 2 {
		t.Errorf("bad match: %v", err)
	}
}

// The line of add github reaches the session as given, --last included.
func TestGitHubAddCommand(t *testing.T) {
	h := newHarness(t)
	k := &githubSessionKind{list: twoRules}
	h.startGitHubSession(k)
	for _, args := range [][]string{
		{"add", "github", "--last", "o/r", "write"},
		{"add", "github", "o/r", "--last", "write"},
		{"add", "--last", "github", "o/r", "write"},
	} {
		if code := h.run("", args...); code != 0 {
			t.Fatalf("%v: code %d, %s", args, code, h.errb.String())
		}
		if !strings.Contains(h.errb.String(), "Added github o/r write rule=3\nIt replaces O/R read (config)\n") || h.out.Len() != 0 {
			t.Errorf("%v: out %q err %q", args, h.out.String(), h.errb.String())
		}
	}
	if code := h.run("", "add", "github", "o/r", "read"); code != 0 || !strings.Contains(h.errb.String(), "Added github o/r read rule=1\n") {
		t.Errorf("front: %d %q", code, h.errb.String())
	}
	want := []ghproxy.AddArgs{addArgs("o/r", "write", true), addArgs("o/r", "write", true), addArgs("o/r", "write", true), addArgs("o/r", "read", false)}
	if !reflect.DeepEqual(k.adds, want) {
		t.Errorf("adds %+v", k.adds)
	}

	// Without a terminal a missing value is exit 2 and nothing is sent.
	for _, args := range [][]string{
		{"add", "github"},
		{"add", "github", "--last"},
		{"add", "github", "o/r"},
		{"add", "github", "--last", "o/r"},
		{"add", "github", "o/r", "write", "extra"},
	} {
		if code := h.run("", args...); code != 2 {
			t.Errorf("%v: code %d", args, code)
		}
	}
	if len(k.adds) != len(want) {
		t.Errorf("sent %d adds", len(k.adds))
	}
}

// In a terminal add github asks for the match, then shows the menu of the
// permission sets.
func TestGitHubAddAsks(t *testing.T) {
	h := newHarness(t)
	h.env.Interactive = true
	k := &githubSessionKind{list: twoRules}
	h.startGitHubSession(k)
	h.script(pickItem(1))
	if code := h.run("o/r\n", "add", "github", "--last"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	h.wantMenu(0, "Permissions for o/r?", "read", "write")
	if !strings.Contains(h.errb.String(), "Match (owner/repo): ") {
		t.Errorf("stderr %q", h.errb.String())
	}
	// Only the permission set is missing.
	h.script(pickItem(0))
	if code := h.run("", "add", "github", "x/*"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if strings.Contains(h.errb.String(), "Match") {
		t.Errorf("asked for the match: %q", h.errb.String())
	}
	want := []ghproxy.AddArgs{addArgs("o/r", "write", true), addArgs("x/*", "read", false)}
	if !reflect.DeepEqual(k.adds, want) {
		t.Errorf("adds %+v", k.adds)
	}
	// A bad match is exit 2, empty input aborts with 1.
	if code := h.run("bad\n", "add", "github"); code != 2 {
		t.Errorf("bad match: %d", code)
	}
	if code := h.run("\n", "add", "github"); code != 1 {
		t.Errorf("empty: %d", code)
	}
	// Esc at the permission menu aborts.
	h.script(pickErr(picker.ErrAborted))
	if code := h.run("o/r\n", "add", "github"); code != 1 || !strings.Contains(h.errb.String(), "aborted, nothing changed") {
		t.Errorf("esc: %d, %q", code, h.errb.String())
	}
}

func TestGitHubList(t *testing.T) {
	h := newHarness(t)
	k := &githubSessionKind{list: twoRules}
	h.startGitHubSession(k)
	if code := h.run("", "list", "github"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if want := "github\n  1  myorg/app  write  added\n  2  myorg/*    read   config\n"; h.out.String() != want {
		t.Errorf("got %q, want %q", h.out.String(), want)
	}

	k.list = ghproxy.ListItems{Section: true}
	if h.run("", "list", "github"); h.out.String() != "github\n  none\n" {
		t.Errorf("empty: %q", h.out.String())
	}
	k.list = ghproxy.ListItems{}
	if h.run("", "list", "github"); h.out.String() != "github\n  no github section\n" {
		t.Errorf("no section: %q", h.out.String())
	}
}

func TestGitHubRemove(t *testing.T) {
	h := newHarness(t)
	k := &githubSessionKind{list: twoRules}
	h.startGitHubSession(k)
	if code := h.run("", "remove", "github", "myorg/app", "myorg/*"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if !strings.Contains(h.errb.String(), "Removed github myorg/app write source=added\nNo github rule is left, all GitHub access is denied\n") {
		t.Errorf("stderr %q", h.errb.String())
	}
	if code := h.run("", "remove", "github", "bad"); code != 2 {
		t.Errorf("bad match: %d", code)
	}

	// The menu shows the rules, a choice sends its match.
	h.env.Interactive = true
	h.script(pickItem(1))
	if code := h.run("", "remove", "github"); code != 0 {
		t.Fatalf("menu: code %d, %s", code, h.errb.String())
	}
	h.wantMenu(0, "Remove what?", "myorg/app  write", "myorg/*    read")
	want := []ghproxy.RemoveArgs{{Matches: []string{"myorg/app", "myorg/*"}}, {Matches: []string{"myorg/*"}}}
	if !reflect.DeepEqual(k.removes, want) {
		t.Errorf("removes %+v", k.removes)
	}
}

func TestGitHubDoneStarted(t *testing.T) {
	var b strings.Builder
	githubCmd{}.Done(&b, control.OpAdd, json.RawMessage(`{"number":1,"rule":{"match":"o/r","permissions":"read"},"started":true}`))
	if want := "Added github o/r read rule=1\nThis rule started the list. The account-level reads are open\n"; b.String() != want {
		t.Errorf("started: %q", b.String())
	}
	b.Reset()
	githubCmd{}.Done(&b, control.OpAdd, json.RawMessage(`{"number":1,"rule":{"match":"o/r","permissions":"read"}}`))
	if strings.Contains(b.String(), "started") {
		t.Errorf("not started: %q", b.String())
	}
}

// Default grants show after the rules with no number, in list and in ps.
func TestGitHubListAndPSDefaults(t *testing.T) {
	h := newHarness(t)
	k := &githubSessionKind{}
	h.startGitHubSession(k)
	def := ghproxy.ListDefault{Repo: "me/app", Permissions: "write", Remote: "origin"}
	up := ghproxy.ListDefault{Repo: "up/app", Permissions: "read", Remote: `"a\x20b"`}
	cases := []struct {
		name, list, ps string
		items          ghproxy.ListItems
	}{
		{"default only", "github\n  -  me/app  write  default for remote origin\n", "0+1",
			ghproxy.ListItems{Defaults: []ghproxy.ListDefault{def}}},
		{"rules and default", "github\n  1  myorg/app  write  added\n  2  myorg/*    read   config\n  -  me/app     write  default for remote origin\n", "2+1",
			ghproxy.ListItems{Section: true, Rules: twoRules.Rules, Defaults: []ghproxy.ListDefault{def}}},
		{"rule lowers default", "github\n  1  me/app  read   added\n  -  me/app  write  default for remote origin\n", "1+1",
			ghproxy.ListItems{Section: true, Rules: []ghproxy.ListRule{{Match: "me/app", Permissions: "read", Source: "added"}}, Defaults: []ghproxy.ListDefault{def}}},
		{"two defaults, escaped remote", "github\n  -  me/app  write  default for remote origin\n  -  up/app  read   default for remote \"a\\x20b\"\n", "0+2",
			ghproxy.ListItems{Defaults: []ghproxy.ListDefault{def, up}}},
		{"every level no", "github\n  no github section\n", "-", ghproxy.ListItems{}},
		{"section, no default", "github\n  none\n", "0", ghproxy.ListItems{Section: true}},
	}
	for _, tc := range cases {
		k.list = tc.items
		h.out.Reset()
		if code := h.run("", "list", "github"); code != 0 || h.out.String() != tc.list {
			t.Errorf("%s: list %d %q, want %q", tc.name, code, h.out.String(), tc.list)
		}
		h.out.Reset()
		if code := h.run("", "ps"); code != 0 {
			t.Fatalf("%s: ps %d %s", tc.name, code, h.errb.String())
		}
		lines := strings.Split(strings.TrimRight(h.out.String(), "\n"), "\n")
		f := strings.Fields(lines[len(lines)-1])
		if len(f) < 5 || f[len(f)-5] != "-" || f[len(f)-4] != tc.ps {
			t.Errorf("%s: ps %q, want GITHUB %s", tc.name, lines[len(lines)-1], tc.ps)
		}
	}
}

func TestGitHubDoneRemoveDefaults(t *testing.T) {
	var b strings.Builder
	githubCmd{}.Done(&b, control.OpRemove, json.RawMessage(`{"removed":[],"left":0,"defaults":1}`))
	if want := "No github rule is left, all GitHub access is denied except the default grant for the current repo\n"; b.String() != want {
		t.Errorf("with default: %q", b.String())
	}
	b.Reset()
	githubCmd{}.Done(&b, control.OpRemove, json.RawMessage(`{"removed":[],"left":0,"defaults":2}`))
	if want := "No github rule is left, all GitHub access is denied except the default grants for the current repo\n"; b.String() != want {
		t.Errorf("with two defaults: %q", b.String())
	}
	b.Reset()
	githubCmd{}.Done(&b, control.OpRemove, json.RawMessage(`{"removed":[],"left":0}`))
	if want := "No github rule is left, all GitHub access is denied\n"; b.String() != want {
		t.Errorf("without default: %q", b.String())
	}
	b.Reset()
	githubCmd{}.Done(&b, control.OpRemove, json.RawMessage(`{"removed":[],"left":1,"defaults":1}`))
	if b.String() != "" {
		t.Errorf("rules left: %q", b.String())
	}
}
