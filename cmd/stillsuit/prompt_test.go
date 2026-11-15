package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/control"
	"stillsuit/internal/picker"
)

// Input read ahead for one prompt stays for the next.
func TestPrompterKeepsInputBetweenPrompts(t *testing.T) {
	var w bytes.Buffer
	p := newPrompter(strings.NewReader("first\nvalue\n"), &w)
	if s, err := p.ask(context.Background(), "One: "); err != nil || s != "first" {
		t.Fatal(s, err)
	}
	if s, err := p.ask(context.Background(), "Value: "); err != nil || s != "value" {
		t.Fatal(s, err)
	}
}

func TestPrompterCtrlC(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	var w bytes.Buffer
	p := newPrompter(pr, &w)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	_, err := p.ask(ctx, "Value: ")
	if err != context.Canceled {
		t.Errorf("got %v", err)
	}
}

func TestPick(t *testing.T) {
	ctx := context.Background()
	t.Run("none", func(t *testing.T) {
		h := newHarness(t)
		h.env.Interactive = true
		_, err := h.env.pick(ctx, "item", "t", nil)
		if ce, ok := err.(*cmdError); !ok || ce.code != 1 || !strings.Contains(ce.msg, "no item to choose") {
			t.Errorf("got %v", err)
		}
		if h.errb.Len() != 0 {
			t.Errorf("a menu was shown: %q", h.errb.String())
		}
	})
	t.Run("one", func(t *testing.T) {
		h := newHarness(t)
		h.env.Interactive = true
		n, err := h.env.pick(ctx, "kind", "t", []string{"ssh"})
		if err != nil || n != 0 || h.errb.String() != "Using kind ssh\n" {
			t.Errorf("got %d, %v, %q", n, err, h.errb.String())
		}
	})
	t.Run("several", func(t *testing.T) {
		h := newHarness(t)
		h.env.Interactive = true
		h.script(pickItem(1))
		n, err := h.env.pick(ctx, "kind", "Title", []string{"aws", "ssh"})
		if err != nil || n != 1 {
			t.Errorf("got %d, %v", n, err)
		}
		h.wantMenu(0, "Title", "aws", "ssh")
		if h.errb.String() != "Title ssh\n" {
			t.Errorf("collapsed line: %q", h.errb.String())
		}
	})
	t.Run("errors", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			err  error
			code int
			msg  string
		}{
			{"esc and ctrl-d", picker.ErrAborted, 1, "aborted, nothing changed"},
			{"ctrl-c", picker.ErrInterrupted, 130, ""},
		} {
			h := newHarness(t)
			h.env.Interactive = true
			h.script(pickErr(tc.err))
			_, err := h.env.pick(ctx, "kind", "Title", []string{"aws", "ssh"})
			ce, ok := err.(*cmdError)
			if !ok || ce.code != tc.code || ce.msg != tc.msg {
				t.Errorf("%s: got %#v", tc.name, err)
			}
			// report prints the message only when there is one.
			code := h.env.report("add", err)
			if code != tc.code || (tc.msg == "") != (h.errb.Len() == 0) {
				t.Errorf("%s: report gave %d, %q", tc.name, code, h.errb.String())
			}
		}
	})
	t.Run("several without terminal", func(t *testing.T) {
		h := newHarness(t)
		_, err := h.env.pick(ctx, "kind", "t", []string{"aws", "ssh"})
		if ce, ok := err.(*cmdError); !ok || ce.code != 2 {
			t.Errorf("got %v", err)
		}
	})
}

func TestKindEnvChoose(t *testing.T) {
	h := newHarness(t)
	e := h.env.kindEnv(context.Background(), control.Info{})
	// Without a terminal even one item is a usage error.
	for _, items := range [][]string{{"a"}, {"a", "b"}} {
		_, err := e.Choose("item", "Pick one", items)
		if ce, ok := err.(*cmdError); !ok || ce.code != 2 {
			t.Errorf("%v: got %v", items, err)
		}
	}
	// Nothing to choose is still exit code 1.
	_, err := e.Choose("item", "Pick one", nil)
	if ce, ok := err.(*cmdError); !ok || ce.code != 1 {
		t.Errorf("none: got %v", err)
	}
	h.env.Interactive = true
	if n, err := e.Choose("item", "Pick one", []string{"a"}); err != nil || n != 0 {
		t.Errorf("interactive: %d, %v", n, err)
	}
}

func TestColumns(t *testing.T) {
	got := columns([][]string{{"dev", "expires", "x"}, {"production", "a", "y"}})
	want := []string{"dev         expires  x", "production  a        y"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q", got)
	}
	if columns(nil) != nil {
		t.Error("columns of nothing")
	}
}
