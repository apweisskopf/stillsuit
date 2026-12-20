package tfc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/control"
)

// kindEnv is a control server with the tfc kind of e, and its client.
type kindEnv struct {
	*env
	dir string
	c   *control.Client
}

func setupKind(t *testing.T) *kindEnv {
	t.Helper()
	e := setup(t, credsFor(personal))
	// A short dir keeps the socket path within the limit.
	dir, err := os.MkdirTemp("", "k")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	reg := control.NewRegistry()
	reg.Register(control.KindTFC, e.s.Kind())
	srv, err := control.Start(control.Config{Dir: dir, Version: "test", Kinds: reg, Log: &e.log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return &kindEnv{e, dir, &control.Client{Version: "test", Timeout: 5 * time.Second}}
}

// noSecret fails if an answer holds a token or a token ID, whatever the
// shape of the answer.
func noSecret(t *testing.T, answer []byte) {
	t.Helper()
	if s := string(answer); strings.Contains(s, "at-") || strings.Contains(s, "token") {
		t.Errorf("answer %s", s)
	}
}

func (k *kindEnv) change(t *testing.T, op, team string) error {
	t.Helper()
	send := k.c.Add
	if op == control.OpRemove {
		send = k.c.Remove
	}
	answer, err := send(context.Background(), k.dir, control.KindTFC, team)
	noSecret(t, answer)
	return err
}

func (k *kindEnv) list(t *testing.T) []ListItem {
	t.Helper()
	l, err := k.c.List(context.Background(), k.dir, control.KindTFC)
	if err != nil || len(l) != 1 {
		t.Fatal(l, err)
	}
	var items []ListItem
	if err := json.Unmarshal(l[0].Items, &items); err != nil {
		t.Fatal(err)
	}
	noSecret(t, l[0].Items)
	return items
}

// wantCode checks the code of a control error and, if msg is not empty,
// its text.
func wantCode(t *testing.T, err error, code, msg string) {
	t.Helper()
	var ce *control.Error
	if !errors.As(err, &ce) || ce.Code != code {
		t.Errorf("got %v, want code %s", err, code)
	}
	if msg != "" {
		wantErr(t, err, msg)
	}
}

func TestKindAddRemove(t *testing.T) {
	k := setupKind(t)
	if err := k.change(t, "add", teamA.String()); err != nil {
		t.Fatal(err)
	}
	if l := k.list(t); len(l) != 1 || l[0].Team != "example-org/team-a" || !l[0].Default || !l[0].Expires.Equal(expires) {
		t.Errorf("one team: %+v", l)
	}
	if err := k.change(t, "add", teamB.String()); err != nil {
		t.Fatal(err)
	}
	if l := k.list(t); len(l) != 2 || l[0].Default || l[1].Default {
		t.Errorf("two teams: %+v", l)
	}
	// A duplicate fails and makes no call.
	calls := len(k.f.requests())
	err := k.change(t, "add", teamA.String())
	wantCode(t, err, control.CodeFailed, "Run stillsuit remove tfc example-org/team-a first")
	if len(k.f.requests()) != calls {
		t.Error("a duplicate made a call")
	}
	if err := k.change(t, "remove", teamA.String()); err != nil {
		t.Fatal(err)
	}
	if l := k.list(t); len(l) != 1 || !l[0].Default {
		t.Errorf("after remove: %+v", l)
	}
	for _, want := range []string{
		"control: add tfc example-org/team-a expires=2026-12-20T20:00:00Z\n",
		"control: fail add tfc example-org/team-a reason=tfc-api\n",
		"control: remove tfc example-org/team-a\n",
	} {
		if !strings.Contains(k.log.String(), want) {
			t.Errorf("log lacks %q: %q", want, k.log.String())
		}
	}
}

func TestKindFailures(t *testing.T) {
	for _, tc := range []struct{ key, msg string }{
		{"GET /api/v2/account/details", "TFC rejected your login (401). Run terraform login"},
		{"POST /api/v2/teams/id-team-a/authentication-tokens", ""},
	} {
		k := setupKind(t)
		k.f.fail[tc.key] = 401
		wantCode(t, k.change(t, "add", teamA.String()), control.CodeFailed, tc.msg)
		if want := "control: fail add tfc example-org/team-a reason=tfc-api\n"; !strings.Contains(k.log.String(), want) {
			t.Errorf("log lacks %q: %q", want, k.log.String())
		}
	}
}

func TestKindRemoveErrors(t *testing.T) {
	k := setupKind(t)
	// A team the session lacks is a usage error.
	wantCode(t, k.change(t, "remove", teamA.String()), control.CodeUsage, "")
	if err := k.change(t, "add", teamA.String()); err != nil {
		t.Fatal(err)
	}
	// A failed delete names the token ID. The team is gone anyway.
	k.f.fail["DELETE /api/v2/authentication-tokens/at-3"] = 500
	err := k.change(t, "remove", teamA.String())
	wantCode(t, err, control.CodeFailed, "tfc: team example-org/team-a: delete of token at-3 failed, it stays valid until "+
		Clock(expires)+": DELETE /api/v2/authentication-tokens/at-3: 500")
	k.check(t, err.Error(), k.log.String())
	if !strings.Contains(k.log.String(), "tfc: token delete failed team=example-org/team-a id=at-3 err=") {
		t.Errorf("log %q", k.log.String())
	}
	if l := k.list(t); len(l) != 0 {
		t.Errorf("after failed remove: %+v", l)
	}
	wantCode(t, k.change(t, "add", "bad"), control.CodeUsage, "")
}
