package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/control"
	"stillsuit/internal/tfc"
)

// tfcStub is a tfc kind that counts the changes it gets.
type tfcStub struct{ calls int }

func (k *tfcStub) Add(context.Context, json.RawMessage) (json.RawMessage, error) {
	k.calls++
	return json.Marshal(tfc.ListItem{Team: "example-org/team-a", Expires: time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)})
}

func (k *tfcStub) Remove(context.Context, json.RawMessage) (json.RawMessage, error) {
	k.calls++
	return json.Marshal(tfc.ListItem{Team: "example-org/team-a"})
}

func (k *tfcStub) List() (json.RawMessage, error) {
	return json.Marshal([]tfc.ListItem{
		{Team: "example-org/team-a", Expires: time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)},
		{Team: "example-org/team-b", Expires: time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC), Default: true},
	})
}

func (k *tfcStub) Count() (int, bool) { return 0, false }

// A missing, extra or bad value exits 2 before anything is sent, also in
// a terminal. A good value is sent.
func TestTFCArgs(t *testing.T) {
	useFakeCmds(t)
	for _, op := range []string{"add", "remove"} {
		for _, tc := range []struct {
			name string
			args []string
			code int
		}{
			{"none", nil, 2},
			{"two", []string{"example-org/team-a", "example-org/team-b"}, 2},
			{"bad", []string{"example-org"}, 2},
			{"good", []string{"example-org/team-a"}, 0},
		} {
			terms := []bool{false}
			if tc.name == "none" {
				terms = append(terms, true)
			}
			for _, term := range terms {
				h := newHarness(t)
				h.env.Interactive = term
				k := &tfcStub{}
				h.startKindSession(control.KindTFC, k)
				code := h.run("", append([]string{op, "tfc"}, tc.args...)...)
				if code != tc.code || (k.calls == 1) != (tc.code == 0) || len(h.menus) != 0 {
					t.Errorf("%s %s terminal=%v: code %d, calls %d, menus %d, stderr %q", op, tc.name, term, code, k.calls, len(h.menus), h.errb.String())
				}
				want := "stillsuit: tfc team example-org/team-a valid until " + tfc.Clock(time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC))
				if tc.name == "good" && op == "add" && !strings.Contains(h.errb.String(), want) {
					t.Errorf("add line: stderr %q lacks %q", h.errb.String(), want)
				}
			}
		}
	}
}

// tfc is in no kind menu, and list shows the local expiry and default.
func TestTFCMenusAndList(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.env.Interactive = true
	h.startKindSession(control.KindTFC, &tfcStub{})
	h.steps = []pickStep{pickErr(errors.New("stop"))}
	h.run("", "add")
	if len(h.menus) != 1 {
		t.Fatalf("%d menus", len(h.menus))
	}
	h.steps = []pickStep{pickErr(errors.New("stop"))}
	h.run("", "remove")
	for _, m := range h.menus {
		if strings.Contains(strings.Join(m.Items, " "), "tfc") {
			t.Errorf("menu %q has tfc", m.Items)
		}
	}
	h.run("", "list", "tfc")
	want := "tfc\n  example-org/team-a  expires " + tfc.Clock(time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)) +
		"\n  example-org/team-b  expires " + tfc.Clock(time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC)) + "  default\n"
	if h.out.String() != want {
		t.Errorf("list %q, want %q", h.out.String(), want)
	}
}
