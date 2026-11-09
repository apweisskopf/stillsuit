package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"stillsuit/internal/control"
	"stillsuit/internal/gitlab"
)

// gitlabSessionKind is the session side of gitlab in these tests. It lists
// what it has, counts like the real kind and keeps the payloads it got.
type gitlabSessionKind struct {
	mu      sync.Mutex
	list    gitlab.ListItems
	adds    []gitlab.AddArgs
	removes []gitlab.RemoveArgs
	// addAnswer and removeAnswer replace the result when set.
	addAnswer, removeAnswer *json.RawMessage
	// addErr and removeErr fail the change.
	addErr, removeErr error
	// block makes a change wait until it is closed or the request ends.
	// entered gets a value when a change waits.
	block   chan struct{}
	entered chan struct{}
}

func (k *gitlabSessionKind) wait(ctx context.Context) {
	if k.block == nil {
		return
	}
	k.entered <- struct{}{}
	select {
	case <-k.block:
	case <-ctx.Done():
	}
}

func (k *gitlabSessionKind) Add(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var a gitlab.AddArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, control.UsageError("bad")
	}
	k.wait(ctx)
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.addErr != nil {
		return nil, k.addErr
	}
	k.adds = append(k.adds, a)
	if k.addAnswer != nil {
		return *k.addAnswer, nil
	}
	n := 1
	if a.Last {
		n = len(k.list.Rules) + 1
	}
	return json.Marshal(gitlab.AddResult{Number: n, Read: 3, Write: 2,
		Rule:     gitlab.ListRule{Match: a.Match, Permissions: a.Permissions, Source: gitlab.SourceAdded},
		Replaced: []gitlab.ListRule{{Match: "T/App", Permissions: "read", Source: gitlab.SourceConfig}}})
}

func (k *gitlabSessionKind) Remove(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var a gitlab.RemoveArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, control.UsageError("bad")
	}
	k.wait(ctx)
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.removeErr != nil {
		return nil, k.removeErr
	}
	k.removes = append(k.removes, a)
	if k.removeAnswer != nil {
		return *k.removeAnswer, nil
	}
	return json.Marshal(gitlab.RemoveResult{Removed: []gitlab.ListRule{{Match: a.Matches[0], Permissions: "write", Source: gitlab.SourceAdded}},
		Read: 1, Write: 1})
}

func (k *gitlabSessionKind) List() (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return json.Marshal(k.list)
}

func (k *gitlabSessionKind) Count() (int, bool) { return len(k.list.Rules), k.list.Section }

func (k *gitlabSessionKind) DefaultCount() int { return len(k.list.Defaults) }

// startKindSession starts a session whose only kind is k.
func (h *harness) startKindSession(name string, k control.Kind) {
	h.t.Helper()
	s := h.startSession(sessionOpts{noServer: true})
	reg := control.NewRegistry()
	reg.Register(name, k)
	srv, err := control.Start(control.Config{Dir: s.Dir, Version: testVersion, Kinds: reg, Log: s.Log})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { srv.Close() })
}

// Rules come numbered, default lines after them with a dash. ps counts the
// rules as N and the default lines as D.
func TestGitLabListAndPS(t *testing.T) {
	h := newHarness(t)
	k := &gitlabSessionKind{}
	h.startKindSession(control.KindGitLab, k)
	rules := []gitlab.ListRule{
		{Match: "team/**", Permissions: "write", Source: "config"},
		{Match: "x/y", Permissions: "read", Source: "config"},
	}
	def := gitlab.ListDefault{Path: "g/app", Permissions: "read", Remote: "origin"}
	up := gitlab.ListDefault{Path: "up/app", Permissions: "write", Remote: `"a\x20b"`}
	cases := []struct {
		name, list, ps string
		items          gitlab.ListItems
	}{
		{"rules and default",
			"gitlab\n  1  team/**  write  config\n  2  x/y      read   config\n  -  g/app    read   default for remote origin\n", "2+1",
			gitlab.ListItems{Section: true, Rules: rules, Defaults: []gitlab.ListDefault{def}}},
		{"rules only", "gitlab\n  1  team/**  write  config\n  2  x/y      read   config\n", "2",
			gitlab.ListItems{Section: true, Rules: rules}},
		{"default only", "gitlab\n  -  g/app  read  default for remote origin\n", "0+1",
			gitlab.ListItems{Section: true, Defaults: []gitlab.ListDefault{def}}},
		{"two defaults, escaped remote",
			"gitlab\n  -  g/app   read   default for remote origin\n  -  up/app  write  default for remote \"a\\x20b\"\n", "0+2",
			gitlab.ListItems{Section: true, Defaults: []gitlab.ListDefault{def, up}}},
		{"section, nothing else", "gitlab\n  none\n", "0", gitlab.ListItems{Section: true}},
		{"no section", "gitlab\n  no gitlab section\n", "-", gitlab.ListItems{}},
	}
	for _, tc := range cases {
		k.list = tc.items
		if code := h.run("", "list", "gitlab"); code != 0 || h.out.String() != tc.list {
			t.Errorf("%s: list %d %q, want %q", tc.name, code, h.out.String(), tc.list)
		}
		if code := h.run("", "ps"); code != 0 {
			t.Fatalf("%s: ps %d %s", tc.name, code, h.errb.String())
		}
		lines := strings.Split(strings.TrimRight(h.out.String(), "\n"), "\n")
		f := strings.Fields(lines[len(lines)-1])
		// The session has only the gitlab kind, so the other columns are "-".
		if f[len(f)-3] != tc.ps || f[len(f)-5] != "-" || f[len(f)-4] != "-" || f[len(f)-2] != "-" || f[len(f)-1] != "-" {
			t.Errorf("%s: ps %q, want GITLAB %s", tc.name, lines[len(lines)-1], tc.ps)
		}
	}
}

// list with no kind shows all five kinds in order, and add and remove
// menus have only the four kinds they can change.
func TestListAllKindsAndMenus(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	kinds := allKinds()
	kinds["aws"].items = []string{"dev"}
	kinds["github"].items = []string{"r"}
	kinds["gitlab"].items = []string{"gl"}
	kinds["ssh"].items = []string{"h"}
	kinds["dir"].items = []string{"d"}
	h.startSession(sessionOpts{kinds: kinds})
	if code := h.run("", "list"); code != 0 {
		t.Fatal(h.errb.String())
	}
	var order []string
	for _, l := range strings.Split(h.out.String(), "\n") {
		if l != "" && !strings.HasPrefix(l, " ") {
			order = append(order, l)
		}
	}
	if got := strings.Join(order, ","); got != "aws,github,gitlab,ssh,dir" {
		t.Errorf("order %s", got)
	}

	h.env.Interactive = true
	if code := h.run("1\n", "add", "aws", "x"); code != 0 {
		t.Fatal(h.errb.String())
	}
	h.run("\n", "add")
	if menu := h.errb.String(); !strings.Contains(menu, "1  aws\n2  github\n3  gitlab\n4  ssh\n") || strings.Contains(menu, "dir") {
		t.Errorf("add menu %q", menu)
	}
	h.run("\n", "remove")
	menu := h.errb.String()
	if !strings.Contains(menu, "ssh     h") || !strings.Contains(menu, "gitlab  gl") || strings.Contains(menu, "dir") {
		t.Errorf("remove menu %q", menu)
	}
}
