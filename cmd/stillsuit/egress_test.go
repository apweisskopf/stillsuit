package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"stillsuit/internal/app"
	"stillsuit/internal/control"
)

// egressStub is an egress kind that records the entries it gets.
type egressStub struct {
	list  app.EgressList
	adds  []string
	drops []string
}

func (k *egressStub) Add(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	var a app.EgressArgs
	json.Unmarshal(args, &a)
	k.adds = append(k.adds, a.Entries...)
	return json.Marshal(app.EgressResult{Done: a.Entries[1:], Already: a.Entries[:1]})
}

func (k *egressStub) Remove(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	var a app.EgressArgs
	json.Unmarshal(args, &a)
	k.drops = append(k.drops, a.Entries...)
	return json.Marshal(app.EgressResult{Done: a.Entries, Services: map[string]string{"both.example.com:22": "ssh git@both.example.com"}})
}

func (k *egressStub) List() (json.RawMessage, error) { return json.Marshal(k.list) }
func (k *egressStub) Count() (int, bool)             { return 0, false }

func TestEgressCmd(t *testing.T) {
	k := &egressStub{list: app.EgressList{
		Entries: []app.EgressItem{{Entry: "github.com", Source: "config"}, {Entry: "db.example.com:5432", Source: "added"}, {Entry: "api.example.com", Source: "added"},
			{Entry: "both.example.com:22", Source: "config", Services: "ssh git@both.example.com"}, {Entry: "api.anthropic.com:443", Source: "auto", Services: "claude"}},
		DenyLog: "/logs/x-egress",
	}}
	h := newHarness(t)
	h.startKindSession(control.KindEgress, k)

	// A bad entry exits 2 before anything is sent, without a terminal.
	if code := h.run("", "add", "egress", "a.example.com", "*"); code != 2 || len(k.adds) != 0 {
		t.Errorf("bad add: code %d, sent %v", code, k.adds)
	}
	if code := h.run("", "add", "egress"); code != 2 || !strings.Contains(h.errb.String(), "add egress needs an entry") {
		t.Errorf("add without value: code %d, %q", code, h.errb.String())
	}
	if code := h.run("", "add", "egress", "github.com", "a.example.com"); code != 0 ||
		!strings.Contains(h.errb.String(), "egress github.com is already allowed") || !strings.Contains(h.errb.String(), "Added egress a.example.com") {
		t.Errorf("add: code %d, %q", code, h.errb.String())
	}
	// A terminal asks for one entry.
	h.env.Interactive = true
	k.adds = nil
	if code := h.run("x.example.com\n", "add", "egress"); code != 0 || len(k.adds) != 1 {
		t.Errorf("add prompt: code %d, sent %v", code, k.adds)
	}
	// The remove menu has the listed entries, no kind in front when the kind is given.
	h.script(pickItem(0))
	if code := h.run("", "remove", "egress"); code != 0 || len(k.drops) != 1 || k.drops[0] != "github.com" {
		t.Errorf("remove menu: code %d, sent %v", code, k.drops)
	}
	h.wantMenu(0, "Remove what?", "github.com", "db.example.com:5432", "api.example.com", "both.example.com:22")

	// An entry that a service needs stays open.
	if h.run("", "remove", "egress", "both.example.com:22", "a.example.com"); !strings.Contains(h.errb.String(), "Removed egress both.example.com:22 from the list, it stays open for ssh git@both.example.com\nRemoved egress a.example.com\n") {
		t.Errorf("remove: %q", h.errb.String())
	}

	h.out.Reset()
	h.run("", "list", "egress")
	want := `egress
  github.com             config
  db.example.com:5432    added
  api.example.com        added
  both.example.com:22    config  ssh git@both.example.com
  api.anthropic.com:443  auto    claude
  deny log: /logs/x-egress
`
	if h.out.String() != want {
		t.Errorf("list %q, want %q", h.out.String(), want)
	}
	for denyLog, want := range map[string]string{
		"":               "egress\n  egress is open\n",
		"/logs/x-egress": "egress\n  none, all network access is blocked\n  deny log: /logs/x-egress\n",
	} {
		k.list = app.EgressList{Entries: []app.EgressItem{}, DenyLog: denyLog}
		h.out.Reset()
		if h.run("", "list", "egress"); h.out.String() != want {
			t.Errorf("list %q, want %q", h.out.String(), want)
		}
	}
}
