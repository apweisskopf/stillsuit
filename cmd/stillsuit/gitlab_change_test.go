package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/control"
	"stillsuit/internal/gitlab"
)

var gitlabRules = gitlab.ListItems{Section: true, Rules: []gitlab.ListRule{
	{Match: "team/app", Permissions: "write", Source: gitlab.SourceAdded},
	{Match: "team/**", Permissions: "read", Source: gitlab.SourceConfig},
}}

func glAdd(match, perm string, last bool) gitlab.AddArgs {
	return gitlab.AddArgs{Match: match, Permissions: perm, Last: last}
}

func TestGitLabAddArgs(t *testing.T) {
	h := newHarness(t)
	e := h.env.kindEnv(context.Background(), control.Info{})
	for _, tc := range []struct {
		name   string
		values []string
		last   bool
		want   any
		msg    string
	}{
		{name: "both", values: []string{"g/p", "write"}, want: glAdd("g/p", "write", false)},
		{name: "last", values: []string{"g/**", "read"}, last: true, want: glAdd("g/**", "read", true)},
		{name: "deep path", values: []string{"a/b/c", "read"}, want: glAdd("a/b/c", "read", false)},
		{name: "all projects", values: []string{"**", "read"}, want: glAdd("**", "read", false)},
		{name: "nothing", msg: "add gitlab needs MATCH and PERMISSIONS"},
		{name: "no permissions", values: []string{"g/p"}, msg: "add gitlab needs PERMISSIONS after MATCH"},
		{name: "too many", values: []string{"g/p", "read", "x"}, msg: "add gitlab takes MATCH and PERMISSIONS"},
		{name: "bad match", values: []string{"onlyone", "read"}},
		{name: "bad match alone", values: []string{"g//p"}},
		{name: "bad permissions", values: []string{"g/p", "admin"}, msg: "unknown permissions"},
		{name: "permissions case", values: []string{"g/p", "Read"}, msg: "unknown permissions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := gitlabCmd{}.AddArgs(e, tc.values, tc.last)
			if tc.want == nil {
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

func TestGitLabRemoveArgs(t *testing.T) {
	got, err := gitlabCmd{}.RemoveArgs(nil, []string{"g/p", "x/**"})
	if err != nil || !reflect.DeepEqual(got, gitlab.RemoveArgs{Matches: []string{"g/p", "x/**"}}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := (gitlabCmd{}).RemoveArgs(nil, []string{"g/p", "bad"}); err == nil || err.(*cmdError).code != 2 {
		t.Errorf("bad match: %v", err)
	}
}

// The line of add gitlab reaches the session as given, --last included.
func TestGitLabAddCommand(t *testing.T) {
	h := newHarness(t)
	k := &gitlabSessionKind{list: gitlabRules}
	h.startKindSession(control.KindGitLab, k)
	for _, args := range [][]string{
		{"add", "gitlab", "--last", "g/p", "write"},
		{"add", "gitlab", "g/p", "--last", "write"},
		{"add", "--last", "gitlab", "g/p", "write"},
	} {
		if code := h.run("", args...); code != 0 {
			t.Fatalf("%v: code %d, %s", args, code, h.errb.String())
		}
		want := "Added gitlab g/p write rule=3\nIt replaces T/App read (config)\nThe new token covers 3 read and 2 write projects\n"
		if !strings.Contains(h.errb.String(), want) || h.out.Len() != 0 {
			t.Errorf("%v: out %q err %q", args, h.out.String(), h.errb.String())
		}
	}
	if code := h.run("", "add", "gitlab", "g/p", "read"); code != 0 || !strings.Contains(h.errb.String(), "Added gitlab g/p read rule=1\n") {
		t.Errorf("front: %d %q", code, h.errb.String())
	}
	want := []gitlab.AddArgs{glAdd("g/p", "write", true), glAdd("g/p", "write", true), glAdd("g/p", "write", true), glAdd("g/p", "read", false)}
	if !reflect.DeepEqual(k.adds, want) {
		t.Errorf("adds %+v", k.adds)
	}

	// Without a terminal a missing or bad value is exit 2, nothing is sent.
	for _, args := range [][]string{
		{"add", "gitlab"},
		{"add", "gitlab", "--last"},
		{"add", "gitlab", "g/p"},
		{"add", "gitlab", "g/p", "write", "extra"},
		{"add", "gitlab", "bad", "write"},
		{"add", "gitlab", "g/p", "admin"},
	} {
		if code := h.run("", args...); code != 2 {
			t.Errorf("%v: code %d", args, code)
		}
	}
	if len(k.adds) != len(want) {
		t.Errorf("sent %d adds", len(k.adds))
	}
}

// In a terminal add gitlab asks for the match, then shows the menu of the
// permission sets.
func TestGitLabAddAsks(t *testing.T) {
	h := newHarness(t)
	h.env.Interactive = true
	k := &gitlabSessionKind{list: gitlabRules}
	h.startKindSession(control.KindGitLab, k)
	if code := h.run("g/p\n2\n", "add", "gitlab", "--last"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if !strings.Contains(h.errb.String(), "Match (group/project): Permissions for g/p?\n1  read\n2  write\n") {
		t.Errorf("stderr %q", h.errb.String())
	}
	// Only the permission set is missing.
	if code := h.run("1\n", "add", "gitlab", "x/**"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if strings.Contains(h.errb.String(), "Match") {
		t.Errorf("asked for the match: %q", h.errb.String())
	}
	// A bad entry at the menu is asked again.
	if code := h.run("9\nx\n2\n", "add", "gitlab", "y/z"); code != 0 {
		t.Fatalf("bad entry: code %d, %s", code, h.errb.String())
	}
	want := []gitlab.AddArgs{glAdd("g/p", "write", true), glAdd("x/**", "read", false), glAdd("y/z", "write", false)}
	if !reflect.DeepEqual(k.adds, want) {
		t.Errorf("adds %+v", k.adds)
	}
	// A bad match is exit 2, empty input and end of input abort with 1.
	if code := h.run("bad\n", "add", "gitlab"); code != 2 {
		t.Errorf("bad match: %d", code)
	}
	for _, in := range []string{"\n", "", "g/p\n", "g/p\n\n"} {
		if code := h.run(in, "add", "gitlab"); code != 1 {
			t.Errorf("%q: %d", in, code)
		}
	}
	if len(k.adds) != len(want) {
		t.Errorf("sent %d adds", len(k.adds))
	}
}

func TestGitLabRemove(t *testing.T) {
	h := newHarness(t)
	k := &gitlabSessionKind{list: gitlabRules}
	h.startKindSession(control.KindGitLab, k)
	if code := h.run("", "remove", "gitlab", "team/app", "team/**"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	want := "Removed gitlab team/app write source=added\nThe new token covers 1 read and 1 write projects\n"
	if !strings.Contains(h.errb.String(), want) {
		t.Errorf("stderr %q", h.errb.String())
	}
	if code := h.run("", "remove", "gitlab", "bad"); code != 2 {
		t.Errorf("bad match: %d", code)
	}
	// Without a terminal no values is exit 2.
	if code := h.run("", "remove", "gitlab"); code != 2 {
		t.Errorf("no values: %d", code)
	}

	// The menu shows the rules and no default grant, a choice sends its match.
	k.list.Defaults = []gitlab.ListDefault{{Path: "g/app", Permissions: "read", Remote: "origin"}}
	h.env.Interactive = true
	if code := h.run("2\n", "remove", "gitlab"); code != 0 {
		t.Fatalf("menu: code %d, %s", code, h.errb.String())
	}
	if !strings.Contains(h.errb.String(), "1  team/app  write\n2  team/**   read\n") || strings.Contains(h.errb.String(), "g/app") {
		t.Errorf("menu %q", h.errb.String())
	}
	wantRm := []gitlab.RemoveArgs{{Matches: []string{"team/app", "team/**"}}, {Matches: []string{"team/**"}}}
	if !reflect.DeepEqual(k.removes, wantRm) {
		t.Errorf("removes %+v", k.removes)
	}
	// Only default grants: nothing to choose, exit 1.
	k.list.Rules = nil
	if code := h.run("", "remove", "gitlab"); code != 1 || !strings.Contains(h.errb.String(), "no item to choose") {
		t.Errorf("only defaults: %d %q", code, h.errb.String())
	}
}

// Without a gitlab section add and remove fail with exit 1 before they ask
// for anything.
func TestGitLabNoSection(t *testing.T) {
	h := newHarness(t)
	k := &gitlabSessionKind{}
	h.startKindSession(control.KindGitLab, k)
	for _, interactive := range []bool{false, true} {
		h.env.Interactive = interactive
		for _, args := range [][]string{
			{"add", "gitlab"},
			{"add", "gitlab", "g/p"},
			{"add", "gitlab", "g/p", "read"},
			{"add", "gitlab", "bad", "read"},
			{"remove", "gitlab"},
			{"remove", "gitlab", "g/p"},
		} {
			if code := h.run("g/p\n1\n", args...); code != 1 || !strings.Contains(h.errb.String(), "no gitlab section") {
				t.Errorf("%v interactive=%v: code %d %q", args, interactive, code, h.errb.String())
			}
			if strings.Contains(h.errb.String(), "Match") || strings.Contains(h.errb.String(), "Permissions") {
				t.Errorf("%v: asked %q", args, h.errb.String())
			}
		}
	}
	if len(k.adds) != 0 || len(k.removes) != 0 {
		t.Errorf("sent %+v %+v", k.adds, k.removes)
	}
}

// startKindsSession starts a session with these kinds.
func (h *harness) startKindsSession(kinds map[string]control.Kind) {
	h.t.Helper()
	s := h.startSession(sessionOpts{noServer: true})
	reg := control.NewRegistry()
	for _, name := range listKinds {
		if k := kinds[name]; k != nil {
			reg.Register(name, k)
		}
	}
	srv, err := control.Start(control.Config{Dir: s.Dir, Version: testVersion, Kinds: reg, Log: s.Log})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { srv.Close() })
}

// The kind menu has gitlab only when the session has a section. The
// remove menu numbers items across kinds and leaves default grants out.
func TestGitLabMenus(t *testing.T) {
	useFakeCmds(t)
	kindCmds[control.KindGitLab] = gitlabCmd{}
	h := newHarness(t)
	h.env.Interactive = true
	aws := &sessionKind{items: []string{"dev"}}
	gl := &gitlabSessionKind{list: gitlab.ListItems{Section: true, Rules: gitlabRules.Rules,
		Defaults: []gitlab.ListDefault{{Path: "g/app", Permissions: "read", Remote: "origin"}}}}
	h.startKindsSession(map[string]control.Kind{
		control.KindAWS: aws, control.KindGitHub: &sessionKind{}, control.KindGitLab: gl, control.KindSSH: &sessionKind{items: []string{"u@h"}}})

	h.run("\n", "add")
	if menu := h.errb.String(); !strings.Contains(menu, "1  aws\n2  github\n3  gitlab\n4  ssh\n5  dir\n") {
		t.Errorf("add menu with section %q", menu)
	}
	// gitlab is the third kind: the match, then the permission set.
	if code := h.run("3\ng/p\n2\n", "add"); code != 0 {
		t.Fatalf("add through the menu: %d %s", code, h.errb.String())
	}
	if !reflect.DeepEqual(gl.adds, []gitlab.AddArgs{glAdd("g/p", "write", false)}) {
		t.Errorf("adds %+v", gl.adds)
	}
	h.run("\n", "remove")
	menu := h.errb.String()
	want := "1  aws     dev\n2  gitlab  team/app  write\n3  gitlab  team/**   read\n4  ssh     u@h\n"
	if !strings.Contains(menu, want) || strings.Contains(menu, "g/app") {
		t.Errorf("remove menu %q", menu)
	}
	if code := h.run("3\n", "remove"); code != 0 {
		t.Fatalf("remove through the menu: %d %s", code, h.errb.String())
	}
	if !reflect.DeepEqual(gl.removes, []gitlab.RemoveArgs{{Matches: []string{"team/**"}}}) {
		t.Errorf("removes %+v", gl.removes)
	}

	// Without a section the kind menu has three kinds.
	gl.list = gitlab.ListItems{}
	h.run("\n", "add")
	if menu := h.errb.String(); !strings.Contains(menu, "1  aws\n2  github\n3  ssh\n4  dir\n") || strings.Contains(menu, "gitlab") {
		t.Errorf("add menu without section %q", menu)
	}
	// Without a terminal the missing kind is still exit 2.
	h.env.Interactive = false
	if code := h.run("", "add"); code != 2 {
		t.Errorf("no kind without terminal: %d", code)
	}
}

// A failed remove exits 1 with the error of the session, which holds the
// note about the token. The command adds nothing. A failed add exits 1 with
// the error of the session.
func TestGitLabFailures(t *testing.T) {
	h := newHarness(t)
	k := &gitlabSessionKind{list: gitlabRules,
		removeErr: control.FailedError("revoke of token stillsuit-x (id 7) failed: 500. The session has no GitLab token until the next change"),
		addErr:    control.FailedError("gitlab answered 503: down")}
	h.startKindSession(control.KindGitLab, k)
	if code := h.run("", "remove", "gitlab", "team/app"); code != 1 {
		t.Errorf("remove: %d", code)
	}
	if e := h.errb.String(); !strings.Contains(e, "revoke of token stillsuit-x (id 7) failed: 500") || strings.Count(e, "no GitLab token") != 1 || h.out.Len() != 0 {
		t.Errorf("remove stderr %q", e)
	}
	if code := h.run("", "add", "gitlab", "g/p", "read"); code != 1 {
		t.Errorf("add: %d", code)
	}
	if e := h.errb.String(); !strings.Contains(e, "stillsuit: gitlab answered 503: down") || strings.Contains(e, "no GitLab token") {
		t.Errorf("add stderr %q", e)
	}
	// A rule that matches nothing is exit 1 with the match named.
	k.addErr = control.FailedError("no gitlab project matches g/none")
	if code := h.run("", "add", "gitlab", "g/none", "read"); code != 1 || !strings.Contains(h.errb.String(), "g/none") {
		t.Errorf("no project: %d %q", code, h.errb.String())
	}
	// A bad rule the session refuses with a usage error is exit 2.
	k.removeErr = control.UsageError("the session has no rule g/x")
	if code := h.run("", "remove", "gitlab", "g/x"); code != 2 || strings.Contains(h.errb.String(), "no GitLab token") {
		t.Errorf("unknown rule: %d %q", code, h.errb.String())
	}
}

func TestGitLabDone(t *testing.T) {
	for _, tc := range []struct {
		name, op, result, want string
	}{
		{"add", control.OpAdd, `{"number":2,"rule":{"match":"g/p","permissions":"read"},"read":4,"write":0}`,
			"Added gitlab g/p read rule=2\nThe new token covers 4 read and 0 write projects\n"},
		{"add warning", control.OpAdd, `{"number":1,"rule":{"match":"g/p","permissions":"read"},"read":1,"warnings":["revoke of the old token stillsuit-a (id 3) failed: 500\n"]}`,
			"Added gitlab g/p read rule=1\nThe new token covers 1 read and 0 write projects\nstillsuit: warning: revoke of the old token stillsuit-a (id 3) failed: 500\n"},
		{"remove", control.OpRemove, `{"removed":[{"match":"g/p","permissions":"read","source":"config"}],"read":2,"write":1}`,
			"Removed gitlab g/p read source=config\nThe new token covers 2 read and 1 write projects\n"},
		{"remove no project", control.OpRemove, `{"removed":[{"match":"g/p","permissions":"read","source":"added"}],"no_project":true}`,
			"Removed gitlab g/p read source=added\nNo gitlab project is left, the session has no GitLab token\n"},
		{"remove warning", control.OpRemove, `{"removed":[],"read":1,"warnings":["w"]}`,
			"The new token covers 1 read and 0 write projects\nstillsuit: warning: w\n"},
	} {
		var b strings.Builder
		if err := (gitlabCmd{}).Done(&b, tc.op, json.RawMessage(tc.result)); err != nil || b.String() != tc.want {
			t.Errorf("%s: %q, %v, want %q", tc.name, b.String(), err, tc.want)
		}
	}
	var b strings.Builder
	if err := (gitlabCmd{}).Done(&b, control.OpAdd, json.RawMessage(`"bad"`)); err == nil || b.Len() != 0 {
		t.Errorf("bad result: %q, %v", b.String(), err)
	}
}

// A GitLab change waits 3 minutes, other changes 30 seconds.
func TestGitLabChangeTimeout(t *testing.T) {
	h := newHarness(t)
	h.env.Client.Timeout = 30 * time.Second
	if got := h.env.changeClient(control.KindGitLab).Timeout; got != 3*time.Minute {
		t.Errorf("gitlab %v", got)
	}
	if got := h.env.changeClient(control.KindSSH).Timeout; got != 30*time.Second {
		t.Errorf("ssh %v", got)
	}
	h.env.GitLabTimeout = time.Second
	if got := h.env.changeClient(control.KindGitLab).Timeout; got != time.Second {
		t.Errorf("setting %v", got)
	}
	if h.env.Client.Timeout != 30*time.Second {
		t.Error("the client of the env changed")
	}
}

// A wait that runs out after the send exits 1 and points to list. The
// wait of the other requests stays short.
func TestGitLabTimeoutAfterSend(t *testing.T) {
	for _, op := range []string{"add", "remove"} {
		t.Run(op, func(t *testing.T) {
			h := newHarness(t)
			k := &gitlabSessionKind{list: gitlabRules, block: make(chan struct{}), entered: make(chan struct{}, 1)}
			h.startKindSession(control.KindGitLab, k)
			t.Cleanup(func() { close(k.block) })
			h.env.Client.Timeout = 5 * time.Second
			h.env.GitLabTimeout = 300 * time.Millisecond
			args := []string{op, "gitlab", "g/p", "read"}
			if op == "remove" {
				args = args[:3]
			}
			start := time.Now()
			code := h.run("", args...)
			if code != 1 {
				t.Errorf("code %d, stderr %q", code, h.errb.String())
			}
			if d := time.Since(start); d > 3*time.Second {
				t.Errorf("waited %v, more than the setting", d)
			}
			e := h.errb.String()
			if !strings.Contains(e, "does not answer") || !strings.Contains(e, "Run stillsuit list to see it") {
				t.Errorf("stderr %q", e)
			}
		})
	}
}

// The hint for a wait that ran out is the same for every kind.
func TestTimeoutHintOtherKind(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	kinds := allKinds()
	kinds["aws"].block = make(chan struct{})
	kinds["aws"].entered = make(chan struct{}, 1)
	h.startSession(sessionOpts{kinds: kinds})
	t.Cleanup(func() { close(kinds["aws"].block) })
	h.env.Client.Timeout = 300 * time.Millisecond
	if code := h.run("", "add", "aws", "dev"); code != 1 {
		t.Errorf("code %d, stderr %q", code, h.errb.String())
	}
	e := h.errb.String()
	if !strings.Contains(e, "does not answer") || !strings.Contains(e, "The change may have been applied. Run stillsuit list to see it") {
		t.Errorf("stderr %q", e)
	}
}

func TestGitLabCtrlCAfterSend(t *testing.T) {
	for _, op := range []string{"add", "remove"} {
		t.Run(op, func(t *testing.T) {
			h := newHarness(t)
			k := &gitlabSessionKind{list: gitlabRules, block: make(chan struct{}), entered: make(chan struct{}, 1)}
			h.startKindSession(control.KindGitLab, k)
			t.Cleanup(func() { close(k.block) })
			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				<-k.entered
				cancel()
			}()
			args := []string{op, "gitlab", "g/p", "read"}
			if op == "remove" {
				args = args[:3]
			}
			if code := h.runCtx(ctx, "", args...); code != 130 {
				t.Errorf("code %d", code)
			}
			if e := h.errb.String(); !strings.Contains(e, "result is unknown") || !strings.Contains(e, "stillsuit list") {
				t.Errorf("stderr %q", e)
			}
		})
	}
}

// warnKind fails every change with warnings.
type warnKind struct {
	*sessionKind
	err error
}

func (k warnKind) Add(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, k.err
}

func (k warnKind) Remove(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, k.err
}

// The warnings of a failed change come before the error, one prefixed line
// each, for any kind. Other errors print no warnings.
func TestFailedChangeWarnings(t *testing.T) {
	useFakeCmds(t)
	for _, kind := range []string{"aws", control.KindGitLab} {
		for _, op := range []string{"add", "remove"} {
			t.Run(kind+" "+op, func(t *testing.T) {
				h := newHarness(t)
				h.startKindSession(kind, warnKind{sessionKind: &sessionKind{}, err: &control.Error{
					Code: control.CodeFailed, Message: "mint failed",
					Warnings: []string{"retry of token a failed", "revoke of token b (id 3) failed\nsecond line"}}})
				args := []string{op, kind, "dev"}
				if kind == control.KindGitLab {
					args = []string{op, kind, "g/p", "read"}[:map[string]int{"add": 4, "remove": 3}[op]]
				}
				if code := h.run("", args...); code != 1 {
					t.Fatalf("code %d, stderr %q", code, h.errb.String())
				}
				want := "stillsuit: warning: retry of token a failed\nstillsuit: warning: revoke of token b (id 3) failed\nstillsuit: warning: second line\nstillsuit: mint failed\n"
				if got := h.errb.String(); !strings.HasSuffix(got, "\n"+want) {
					t.Errorf("stderr %q, want %q", got, want)
				}
			})
		}
	}
}

func TestGitLabCtrlCBeforeSend(t *testing.T) {
	h := newHarness(t)
	k := &gitlabSessionKind{list: gitlabRules}
	h.startKindSession(control.KindGitLab, k)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code := h.runCtx(ctx, "", "add", "gitlab", "g/p", "read"); code != 130 {
		t.Errorf("code %d, stderr %q", code, h.errb.String())
	}
	if len(k.adds) != 0 {
		t.Errorf("sent %+v", k.adds)
	}
}
