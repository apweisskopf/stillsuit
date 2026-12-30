package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
)

// A fake adapter on a real control channel. Each change reaches the
// adapter with the whole policy. A refused change leaves the list as it was.
func TestEgressKind(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ek")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	var applied []string
	var fail error
	var log bytes.Buffer
	k := newEgressKind(egressKindConfig{
		List: egressList(t, "github.com", "api.github.com", "localhost:3128"),
		Apply: func(_ context.Context, e []config.EgressEntry) error {
			if fail != nil {
				return fail
			}
			applied = append(applied, egressWords(e))
			return nil
		},
		DenyLog: "/logs/x-egress",
		Log:     &log,
	})
	reg := control.NewRegistry()
	reg.Register(control.KindEgress, k)
	srv, err := control.Start(control.Config{Dir: dir, Version: "test", Kinds: reg, Log: &log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	c := &control.Client{Version: "test", Timeout: 5 * time.Second}
	do := func(op string, entries ...string) (EgressResult, error) {
		var raw json.RawMessage
		var err error
		if op == control.OpAdd {
			raw, err = c.Add(t.Context(), dir, control.KindEgress, EgressArgs{entries})
		} else {
			raw, err = c.Remove(t.Context(), dir, control.KindEgress, EgressArgs{entries})
		}
		var r EgressResult
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		return r, err
	}
	list := func() EgressList {
		ls, err := c.List(t.Context(), dir, control.KindEgress)
		if err != nil || len(ls) != 1 {
			t.Fatal(ls, err)
		}
		var l EgressList
		if err := json.Unmarshal(ls[0].Items, &l); err != nil {
			t.Fatal(err)
		}
		return l
	}

	// A new entry and an entry the session has, in one add.
	r, err := do(control.OpAdd, "Db.example.com:5432", "127.0.0.1:3128")
	if err != nil || !reflect.DeepEqual(r, EgressResult{Done: []string{"db.example.com:5432"}, Already: []string{"127.0.0.1:3128"}}) {
		t.Fatalf("add: %+v %v", r, err)
	}
	if want := []string{"github.com api.github.com localhost:3128 db.example.com:5432"}; !reflect.DeepEqual(applied, want) {
		t.Errorf("policy %v", applied)
	}
	if l := list(); l.DenyLog != "/logs/x-egress" || l.Entries[3] != (EgressItem{Entry: "db.example.com:5432", Source: "added"}) || l.Entries[0].Source != "config" {
		t.Errorf("list %+v", l)
	}
	// A bad entry and a missing entry are usage errors.
	for _, e := range []string{"*.example.com", "gone.example.com"} {
		_, err = do(control.OpRemove, e)
		var ce *control.Error
		if !errors.As(err, &ce) || ce.Code != control.CodeUsage {
			t.Errorf("remove %s: %v", e, err)
		}
	}
	if len(applied) != 1 || len(list().Entries) != 4 {
		t.Errorf("a refused remove changed the list: %+v", list())
	}
	// A failed Apply keeps the list.
	fail = errors.New("podman failed")
	if _, err = do(control.OpRemove, "db.example.com:5432"); err == nil || len(list().Entries) != 4 {
		t.Errorf("remove with failing adapter: %v", err)
	}
	fail = nil
	if r, err = do(control.OpRemove, "db.example.com:5432", "localhost:3128"); err != nil || len(r.Done) != 2 || len(list().Entries) != 2 {
		t.Errorf("remove: %+v %v", r, err)
	}
	// The list can become empty and grow again.
	if _, err = do(control.OpRemove, "github.com", "api.github.com"); err != nil || len(list().Entries) != 0 || list().DenyLog == "" {
		t.Errorf("remove all: %v", err)
	}
	if _, err = do(control.OpAdd, "github.com"); err != nil || len(list().Entries) != 1 {
		t.Errorf("add to an empty list: %v", err)
	}
	for _, w := range []string{"egress: list (empty)\n", "control: add egress db.example.com:5432\n", "control: remove egress localhost:3128 db.example.com:5432\n", "egress: list github.com api.github.com\n"} {
		if !strings.Contains(log.String(), w) {
			t.Errorf("log lacks %q:\n%s", w, log.String())
		}
	}
}

// A session with open egress refuses changes with exit code 1.
func TestEgressKindOpen(t *testing.T) {
	k := newEgressKind(egressKindConfig{Log: &bytes.Buffer{}})
	var l EgressList
	if raw, err := k.List(); err != nil || json.Unmarshal(raw, &l) != nil || len(l.Entries) != 0 || l.DenyLog != "" {
		t.Errorf("list %s %v", raw, err)
	}
	args, _ := json.Marshal(EgressArgs{[]string{"example.com"}})
	for _, f := range []func(context.Context, json.RawMessage) (json.RawMessage, error){k.Add, k.Remove} {
		_, err := f(t.Context(), args)
		var ce *control.Error
		if !errors.As(err, &ce) || ce.Code != control.CodeFailed || !strings.Contains(ce.Message, "egress is open") {
			t.Errorf("err %v", err)
		}
	}
}

// stubKind is an ssh or tfc kind. A change makes next its list, also when it
// returns err.
type stubKind struct {
	fakeKind
	list, next string
	err        error
}

func (k *stubKind) Add(context.Context, json.RawMessage) (json.RawMessage, error) {
	k.list = k.next
	return json.RawMessage(`"done"`), k.err
}
func (k *stubKind) Remove(ctx context.Context, a json.RawMessage) (json.RawMessage, error) {
	return k.Add(ctx, a)
}
func (k *stubKind) List() (json.RawMessage, error) { return json.RawMessage(k.list), nil }

const sshGit = `[{"entry":"git@git.example.com"}]`

// autoEnv is an egress kind with automatic entries that follows two stubs.
type autoEnv struct {
	t        *testing.T
	k        *egressKind
	ssh, tfc *stubKind
	// sshKind and tfcKind are what the session registers.
	sshKind, tfcKind control.Kind
	// policy is the last policy, writes the number of writes.
	policy string
	writes int
	fail   error
	log    bytes.Buffer
}

// newAutoEnv starts with a GitLab host, an SSH host and the list.
func newAutoEnv(t *testing.T, list ...string) *autoEnv {
	gl := &config.GitLab{Host: "gitlab.example.com"}
	e := &autoEnv{t: t, ssh: &stubKind{list: sshGit}, tfc: &stubKind{list: "[]"}}
	e.k = newEgressKind(egressKindConfig{
		List: egressList(t, list...),
		Auto: autoEgress(gl, sshHosts(t, "git@git.example.com"), false),
		Apply: func(_ context.Context, l []config.EgressEntry) error {
			e.writes++
			if e.fail == nil {
				e.policy = egressWords(l)
			}
			return e.fail
		},
		DenyLog: "/logs/x-egress",
		Log:     &e.log,
	})
	e.sshKind, e.tfcKind = e.k.follow(gl, e.ssh, e.tfc)
	return e
}

// want checks the policy and the list, each item as entry=source=services.
func (e *autoEnv) want(policy string, items ...string) {
	e.t.Helper()
	if e.policy != policy {
		e.t.Errorf("policy %q, want %q", e.policy, policy)
	}
	raw, _ := e.k.List()
	var l EgressList
	json.Unmarshal(raw, &l)
	var got []string
	for _, i := range l.Entries {
		got = append(got, i.Entry+"="+i.Source+"="+i.Services)
	}
	if !reflect.DeepEqual(got, items) {
		e.t.Errorf("list %q, want %q", got, items)
	}
}

func egressArgs(entries ...string) json.RawMessage {
	b, _ := json.Marshal(EgressArgs{entries})
	return b
}

func TestEgressKindAuto(t *testing.T) {
	const claudeItem, gitlabItem = "api.anthropic.com:443=auto=claude", "gitlab.example.com:443=auto=gitlab"
	e := newAutoEnv(t, "git.example.com:22", "git.example.com", "db.example.com:5432")
	// An automatic entry is not removed, and nothing else of the command is.
	for entry, msg := range map[string]string{
		"API.anthropic.com:443":  `egress entry api.anthropic.com:443 is open for claude, which cannot be removed from a session. To keep it closed, start one with "auto_egress": false`,
		"gitlab.example.com:443": `egress entry gitlab.example.com:443 is open for gitlab, which cannot be removed from a session. To keep it closed, start one with "auto_egress": false`,
		"api.anthropic.com":      "the session does not have egress entry api.anthropic.com",
	} {
		_, err := e.k.Remove(t.Context(), egressArgs("db.example.com:5432", entry))
		var ce *control.Error
		if !errors.As(err, &ce) || ce.Code != control.CodeUsage || ce.Message != msg || e.writes != 0 {
			t.Errorf("remove %s: %v, %d writes", entry, err, e.writes)
		}
	}
	// A listed and automatic entry leaves the list and stays open.
	raw, err := e.k.Remove(t.Context(), egressArgs("git.example.com:22", "db.example.com:5432"))
	var r EgressResult
	if json.Unmarshal(raw, &r); err != nil || len(r.Done) != 2 || r.Services["git.example.com:22"] != "ssh git@git.example.com" || r.Services["db.example.com:5432"] != "" {
		t.Errorf("remove: %+v %v", r, err)
	}
	e.want("git.example.com api.anthropic.com:443 gitlab.example.com:443 git.example.com:22",
		"git.example.com=config=", claudeItem, gitlabItem, "git.example.com:22=auto=ssh git@git.example.com")
	if _, err = e.k.Remove(t.Context(), egressArgs("git.example.com:22")); err == nil || err.Error() != "egress entry git.example.com:22 is open for ssh git@git.example.com, remove that instead" {
		t.Errorf("remove of an automatic entry: %v", err)
	}
	// Listed again it stays open when its service goes.
	raw, err = e.k.Add(t.Context(), egressArgs("git.example.com:22"))
	if json.Unmarshal(raw, &r); err != nil || len(r.Done) != 1 {
		t.Errorf("add: %+v %v", r, err)
	}
	e.ssh.next = "[]"
	if _, err = e.sshKind.Remove(t.Context(), nil); err != nil {
		t.Error(err)
	}
	e.want("git.example.com git.example.com:22 api.anthropic.com:443 gitlab.example.com:443", "git.example.com=config=", "git.example.com:22=added=", claudeItem, gitlabItem)
	for _, w := range []string{"control: fail remove egress reason=automatic\n", "egress: auto api.anthropic.com:443 gitlab.example.com:443\n"} {
		if !strings.Contains(e.log.String(), w) {
			t.Errorf("log lacks %q:\n%s", w, e.log.String())
		}
	}
}

func TestFollowedKind(t *testing.T) {
	const claude, claudeItem = "api.anthropic.com:443 gitlab.example.com:443", "api.anthropic.com:443=auto=claude"
	const gitlabItem = "gitlab.example.com:443=auto=gitlab"
	const git, gitItem = " git.example.com:22", "git.example.com:22=auto=ssh git@git.example.com"
	e := newAutoEnv(t)
	do := func(f func(context.Context, json.RawMessage) (json.RawMessage, error), code, msg string) {
		t.Helper()
		_, err := f(t.Context(), nil)
		var ce *control.Error
		if code == "" && err != nil || code != "" && (!errors.As(err, &ce) || ce.Code != code || ce.Message != msg) {
			t.Errorf("err %v, want %q", err, msg)
		}
	}
	// A failed remove tfc still takes the team out.
	e.tfc.next = `[{"team":"o/t"}]`
	do(e.tfcKind.Add, "", "")
	if !strings.HasPrefix(e.policy, claude+git+" app.terraform.io:443 ") {
		t.Errorf("policy after add tfc %q", e.policy)
	}
	e.tfc.next, e.tfc.err = "[]", control.FailedError("no delete")
	do(e.tfcKind.Remove, control.CodeFailed, "no delete")
	e.want(claude+git, claudeItem, gitlabItem, gitItem)

	// A failed write keeps the change and the shown entries.
	e.fail, e.ssh.next = errors.New("no podman"), "[]"
	do(e.sshKind.Remove, control.CodeFailed, "the ssh change stands, but its egress entries are not up to date: no podman. Any add or remove of ssh or tfc tries again")
	e.want(claude+git, claudeItem, gitlabItem, gitItem)
	if !strings.Contains(e.log.String(), "control: fail remove ssh reason=egress\n") {
		t.Errorf("log:\n%s", e.log.String())
	}
	// The same command again fails, and its error comes first.
	e.ssh.err = control.UsageError("not there")
	do(e.sshKind.Remove, control.CodeUsage, "not there\nthe egress entries are not up to date: no podman")
	// It writes again once the write works.
	e.fail = nil
	do(e.sshKind.Remove, control.CodeUsage, "not there")
	e.want(claude, claudeItem, gitlabItem)

	// An ending session writes nothing.
	n := e.writes
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	e.ssh.err = ctx.Err()
	if _, err := e.sshKind.Add(ctx, nil); err != ctx.Err() || e.writes != n {
		t.Errorf("ending: %v, %d writes", err, e.writes-n)
	}
}
