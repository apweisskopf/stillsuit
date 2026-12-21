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
	if l := list(); l.DenyLog != "/logs/x-egress" || l.Entries[3] != (EgressItem{"db.example.com:5432", "added"}) || l.Entries[0].Source != "config" {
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
