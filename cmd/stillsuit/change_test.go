package main

import (
	"encoding/json"
	"strings"
	"testing"

	"stillsuit/internal/control"
)

func TestList(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	kinds := allKinds()
	kinds["aws"].items = []string{"dev", "production"}
	kinds["ssh"].items = []string{"u@h"}
	h.startSession(sessionOpts{kinds: kinds})
	if code := h.run("", "list"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	want := "aws\n  dev         item\n  production  item\ngithub\n  none\ngitlab\n  none\nssh\n  u@h  item\ndir\n  none\n"
	if h.out.String() != want {
		t.Errorf("got %q, want %q", h.out.String(), want)
	}
	// The result is on stdout. stderr has only the session note.
	if strings.Contains(h.errb.String(), "item") {
		t.Errorf("stderr %q", h.errb.String())
	}
	if code := h.run("", "list", "ssh"); code != 0 || h.out.String() != "ssh\n  u@h  item\n" {
		t.Errorf("list ssh: %d %q", code, h.out.String())
	}
}

func TestListKindTheSessionDoesNotHave(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.startSession(sessionOpts{kinds: map[string]*sessionKind{"aws": {}}})
	if code := h.run("", "list", "ssh"); code != 2 {
		t.Errorf("code %d, %s", code, h.errb.String())
	}
}

func TestAddWithValues(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	s := h.startSession(sessionOpts{kinds: allKinds()})
	if code := h.run("", "add", "aws", "dev", "prod"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if got := s.Kinds["aws"].Items(); strings.Join(got, ",") != "dev,prod" {
		t.Errorf("items %v", got)
	}
	// Success goes to stderr, nothing to stdout, no prompt.
	if !strings.Contains(h.errb.String(), "add aws done: 2") || h.out.Len() != 0 || strings.Contains(h.errb.String(), "Choose 1-") {
		t.Errorf("out %q err %q", h.out.String(), h.errb.String())
	}
	// --last reaches the hook.
	if code := h.run("", "add", "github", "--last", "x"); code != 0 {
		t.Fatal(h.errb.String())
	}
	if got := s.Kinds["github"].Items(); strings.Join(got, ",") != "x,(last)" {
		t.Errorf("items %v", got)
	}
}

func TestDoneCannotReadAnswer(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	kinds := allKinds()
	kinds["aws"].answer = json.RawMessage(`"bad"`)
	h.startSession(sessionOpts{kinds: kinds})
	// The session applied the change, so the exit code is 0.
	if code := h.run("", "add", "aws", "dev"); code != 0 {
		t.Fatalf("add: code %d, %s", code, h.errb.String())
	}
	want := "stillsuit: add aws done, cannot read the answer: bad result\n"
	if !strings.Contains(h.errb.String(), want) {
		t.Errorf("add: %q", h.errb.String())
	}
	h.errb.Reset()
	if code := h.run("", "remove", "aws", "dev"); code != 0 {
		t.Fatalf("remove: code %d, %s", code, h.errb.String())
	}
	if want := "stillsuit: remove aws done, cannot read the answer: bad result\n"; !strings.Contains(h.errb.String(), want) {
		t.Errorf("remove: %q", h.errb.String())
	}
}

func TestAddAsksForWhatIsMissing(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.env.Interactive = true
	s := h.startSession(sessionOpts{kinds: allKinds()})
	// The kind menu, then the value.
	if code := h.run("2\nmyvalue\n", "add"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if got := s.Kinds["github"].Items(); strings.Join(got, ",") != "myvalue" {
		t.Errorf("github: %v", got)
	}
	e := h.errb.String()
	if !strings.Contains(e, "Add what?\n1  aws\n2  github\n3  gitlab\n4  ssh\n5  dir\n") || !strings.Contains(e, "Value: ") {
		t.Errorf("stderr %q", e)
	}
	// The kind is given, the value is asked.
	if code := h.run("dev\n", "add", "aws"); code != 0 {
		t.Fatal(h.errb.String())
	}
	if got := s.Kinds["aws"].Items(); strings.Join(got, ",") != "dev" {
		t.Errorf("aws: %v", got)
	}
	if strings.Contains(h.errb.String(), "Add what?") {
		t.Errorf("asked for the kind: %q", h.errb.String())
	}
}

func TestAddAborted(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.env.Interactive = true
	s := h.startSession(sessionOpts{kinds: allKinds()})
	for _, in := range []string{"", "\n", "1\n", "1\n\n"} {
		if code := h.run(in, "add"); code != 1 {
			t.Errorf("%q: code %d", in, code)
		}
		if !strings.Contains(h.errb.String(), "aborted") {
			t.Errorf("%q: stderr %q", in, h.errb.String())
		}
	}
	for k, sk := range s.Kinds {
		if len(sk.Items()) != 0 {
			t.Errorf("%s changed: %v", k, sk.Items())
		}
	}
}

func TestAddWithoutTerminal(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	s := h.startSession(sessionOpts{kinds: allKinds()})
	// No kind.
	if code := h.run("1\n", "add"); code != 2 || !strings.Contains(h.errb.String(), "add needs a kind: aws, github, gitlab, ssh") {
		t.Errorf("no kind: %d %q", code, h.errb.String())
	}
	// No value.
	if code := h.run("dev\n", "add", "aws"); code != 2 || !strings.Contains(h.errb.String(), "add aws needs a value") {
		t.Errorf("no value: %d %q", code, h.errb.String())
	}
	if len(s.Kinds["aws"].Items()) != 0 {
		t.Error("changed")
	}
}

func TestRemoveWithValues(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	kinds := allKinds()
	kinds["ssh"].items = []string{"a", "b", "c"}
	s := h.startSession(sessionOpts{kinds: kinds})
	if code := h.run("", "remove", "ssh", "a", "c"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if got := s.Kinds["ssh"].Items(); strings.Join(got, ",") != "b" {
		t.Errorf("items %v", got)
	}
	if !strings.Contains(h.errb.String(), "remove ssh done") {
		t.Errorf("stderr %q", h.errb.String())
	}
	// A value the session does not have: 2.
	if code := h.run("", "remove", "ssh", "zzz"); code != 2 {
		t.Errorf("code %d", code)
	}
}

func TestRemoveMenuAcrossKinds(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.env.Interactive = true
	kinds := allKinds()
	kinds["aws"].items = []string{"dev"}
	kinds["github"].items = []string{"myorg/app"}
	kinds["ssh"].items = []string{"deploy@build.example.com"}
	s := h.startSession(sessionOpts{kinds: kinds})
	if code := h.run("2\n", "remove"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	want := "1  aws     dev\n2  github  myorg/app\n3  ssh     deploy@build.example.com\n"
	if !strings.Contains(h.errb.String(), want) {
		t.Errorf("menu: %q", h.errb.String())
	}
	if len(s.Kinds["github"].Items()) != 0 || len(s.Kinds["aws"].Items()) != 1 || len(s.Kinds["ssh"].Items()) != 1 {
		t.Errorf("wrong item removed")
	}
	// A kind is given: the menu has its items only, without the kind.
	if code := h.run("1\n", "remove", "ssh"); code != 0 {
		t.Fatal(h.errb.String())
	}
	if strings.Contains(h.errb.String(), "ssh     ") || len(s.Kinds["ssh"].Items()) != 0 {
		t.Errorf("remove ssh: %q %v", h.errb.String(), s.Kinds["ssh"].Items())
	}
}

func TestRemoveOneChoiceIsTaken(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.env.Interactive = true
	kinds := allKinds()
	kinds["aws"].items = []string{"dev"}
	s := h.startSession(sessionOpts{kinds: kinds})
	if code := h.run("", "remove"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if !strings.Contains(h.errb.String(), "Using item aws     dev\n") || strings.Contains(h.errb.String(), "Choose 1-") {
		t.Errorf("stderr %q", h.errb.String())
	}
	if len(s.Kinds["aws"].Items()) != 0 {
		t.Error("not removed")
	}
}

func TestRemoveNothingToChoose(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.env.Interactive = true
	h.startSession(sessionOpts{kinds: allKinds()})
	for _, args := range [][]string{{"remove"}, {"remove", "aws"}} {
		if code := h.run("1\n", args...); code != 1 {
			t.Errorf("%v: code %d", args, code)
		}
		if !strings.Contains(h.errb.String(), "no item to choose") || strings.Contains(h.errb.String(), "Choose 1-") {
			t.Errorf("%v: stderr %q", args, h.errb.String())
		}
	}
}

func TestRemoveWithoutTerminal(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	kinds := allKinds()
	kinds["aws"].items = []string{"dev"}
	s := h.startSession(sessionOpts{kinds: kinds})
	// Also with a single choice.
	for _, args := range [][]string{{"remove"}, {"remove", "aws"}} {
		if code := h.run("1\n", args...); code != 2 {
			t.Errorf("%v: code %d", args, code)
		}
	}
	if !strings.Contains(h.errb.String(), "remove aws needs values") {
		t.Errorf("stderr %q", h.errb.String())
	}
	if len(s.Kinds["aws"].Items()) != 1 {
		t.Error("changed")
	}
}

// The real kinds return an error for an answer they cannot read, so
// the command prints the fallback line.
func TestDoneUnreadableAnswer(t *testing.T) {
	for _, k := range []string{"aws", "github", "ssh"} {
		for _, op := range []string{control.OpAdd, control.OpRemove} {
			var b strings.Builder
			if err := kindCmds[k].Done(&b, op, json.RawMessage(`"bad"`)); err == nil {
				t.Errorf("%s %s: no error", op, k)
			}
		}
	}
}
