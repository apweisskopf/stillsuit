package main

import (
	"strings"
	"testing"
	"time"
)

func TestPSColumns(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	t1 := time.Date(2026, 11, 3, 9, 12, 0, 0, time.Local)
	t2 := time.Date(2026, 11, 3, 8, 40, 0, 0, time.Local)
	k1 := allKinds()
	k1["aws"].items = []string{"a", "b"}
	k1["github"].items = []string{"r", "s", "t"}
	k1["gitlab"].items = []string{"x", "y"}
	k1["ssh"].items = []string{"h"}
	k1["dir"].items = []string{"d1", "d2"}
	k2 := allKinds()
	k2["aws"].noCount = true
	k2["gitlab"].noCount = true
	k2["ssh"].noCount = true
	k2["dir"].noCount = true
	a := h.startSession(sessionOpts{project: h.home + "/src/app", started: t1, kinds: k1})
	b := h.startSession(sessionOpts{project: h.home + "/src/infra", started: t2, kinds: k2})
	// Older than both, so it is the last line. Its project is outside the
	// home dir.
	c := h.startSession(sessionOpts{project: "/srv/x", started: t2.Add(-time.Hour), kinds: map[string]*sessionKind{}})
	if code := h.run("", "ps"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	lines := strings.Split(strings.TrimRight(h.out.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("output %q", h.out.String())
	}
	if h.errb.Len() != 0 {
		t.Errorf("stderr %q", h.errb.String())
	}
	// Columns start at the same place in every line.
	col := strings.Index(lines[0], "AWS")
	for i, l := range lines[1:3] {
		if len(l) < col || l[col-2:col] != "  " {
			t.Errorf("line %d: %q", i+1, l)
		}
	}
	checks := []struct {
		line int
		want []string
	}{
		{0, []string{"ID", "STARTED", "PROJECT", "AWS", "GITHUB", "GITLAB", "SSH", "DIRS"}},
		{1, []string{a.ID, "2026-11-03", "09:12", "~/src/app", "2", "3", "2", "1", "2"}},
		{2, []string{b.ID, "2026-11-03", "08:40", "~/src/infra", "-", "0", "-", "-", "-"}},
		{3, []string{c.ID, "2026-11-03", "07:40", "/srv/x", "-", "-", "-", "-", "-"}},
	}
	for _, ck := range checks {
		if got := strings.Fields(lines[ck.line]); strings.Join(got, "|") != strings.Join(ck.want, "|") {
			t.Errorf("line %d: %q", ck.line, lines[ck.line])
		}
	}
	// The other columns align too.
	for _, name := range []string{"GITHUB", "GITLAB", "SSH", "DIRS"} {
		i := strings.Index(lines[0], name)
		for _, l := range lines[1:] {
			if len(l) <= i || l[i] == ' ' {
				t.Errorf("%s column: %q", name, l)
			}
		}
	}
}

func TestPSNoSession(t *testing.T) {
	h := newHarness(t)
	if code := h.run("", "ps"); code != 0 {
		t.Fatal(code)
	}
	if h.out.Len() != 0 || h.errb.String() != "no running sessions\n" {
		t.Errorf("out %q err %q", h.out.String(), h.errb.String())
	}
	// A dead session is not listed.
	h.deadSession("4242")
	h.run("", "ps")
	if h.out.Len() != 0 || h.errb.String() != "no running sessions\n" {
		t.Errorf("dead: out %q err %q", h.out.String(), h.errb.String())
	}
}

func TestPSStates(t *testing.T) {
	useFakeCmds(t)
	h := newHarness(t)
	h.env.PSTimeout = 400 * time.Millisecond
	base := time.Date(2026, 11, 3, 12, 0, 0, 0, time.Local)
	slow := allKinds()
	slow["aws"].countDelay = time.Second
	ok := h.startSession(sessionOpts{started: base, kinds: allKinds()})
	noAnswer := h.startSession(sessionOpts{started: base.Add(-1 * time.Hour), kinds: slow})
	// Three slow sessions, so asking them one after the other would take
	// 1.2 s.
	noAnswer2 := h.startSession(sessionOpts{started: base.Add(-5 * time.Hour), kinds: slow})
	noAnswer3 := h.startSession(sessionOpts{started: base.Add(-6 * time.Hour), kinds: slow})
	other := h.startSession(sessionOpts{started: base.Add(-2 * time.Hour), version: "other", kinds: allKinds()})
	starting := h.startSession(sessionOpts{started: base.Add(-3 * time.Hour), noServer: true})
	ending := h.startSession(sessionOpts{started: base.Add(-4 * time.Hour), noServer: true, stopping: true})
	start := time.Now()
	if code := h.run("", "ps"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	// All sessions are asked at once.
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Errorf("ps took %v", d)
	}
	lines := strings.Split(strings.TrimRight(h.out.String(), "\n"), "\n")
	if len(lines) != 8 {
		t.Fatalf("output %q", h.out.String())
	}
	want := map[string]string{
		ok.ID:        "0 0 0 0 0",
		noAnswer.ID:  "no answer",
		other.ID:     "other version",
		starting.ID:  "starting",
		ending.ID:    "ending",
		noAnswer2.ID: "no answer",
		noAnswer3.ID: "no answer",
	}
	for i, id := range []string{ok.ID, noAnswer.ID, other.ID, starting.ID, ending.ID, noAnswer2.ID, noAnswer3.ID} {
		l := lines[i+1]
		if !strings.HasPrefix(l, id) {
			t.Errorf("line %d: %q", i+1, l)
			continue
		}
		f := strings.Fields(l)
		if got := strings.Join(f[4:], " "); got != want[id] {
			t.Errorf("%s: %q, want %q", id, got, want[id])
		}
	}
	// The AWS column is as wide as its header and counts, not as the text.
	if i := strings.Index(lines[0], "AWS"); lines[1][i] != '0' {
		t.Errorf("the state widened a column: %q", h.out.String())
	}
}

func TestPSNoControl(t *testing.T) {
	useFakeCmds(t)
	h := newHarnessIn(t, strings.Repeat("d", 90))
	s := h.startSession(sessionOpts{noServer: true})
	if code := h.run("", "ps"); code != 0 {
		t.Fatalf("code %d, %s", code, h.errb.String())
	}
	if f := strings.Fields(strings.Split(h.out.String(), "\n")[1]); f[0] != s.ID || strings.Join(f[4:], " ") != "no control" {
		t.Errorf("output %q", h.out.String())
	}
}

func TestPSDefaultTimeout(t *testing.T) {
	if psTimeout != 2*time.Second {
		t.Errorf("psTimeout %v", psTimeout)
	}
}
