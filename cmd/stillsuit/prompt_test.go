package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/control"
)

func TestChoose(t *testing.T) {
	items := []string{"alpha", "beta", "gamma"}
	tests := []struct {
		name  string
		in    string
		want  int
		err   error
		bad   int
		lines string
	}{
		{name: "first", in: "1\n", want: 0},
		{name: "last", in: "3\n", want: 2},
		{name: "spaces", in: "  2  \n", want: 1},
		{name: "bad then good", in: "x\n0\n4\n-1\n2\n", want: 1, bad: 4},
		{name: "empty aborts", in: "\n", err: errAborted},
		{name: "spaces abort", in: "  \n", err: errAborted},
		{name: "eof aborts", in: "", err: errAborted},
		{name: "eof after bad entry", in: "x\n", err: errAborted, bad: 1},
		{name: "no line end", in: "2", want: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var w bytes.Buffer
			p := newPrompter(strings.NewReader(tc.in), &w)
			got, err := p.choose(context.Background(), "Pick one.", items)
			if err != tc.err || (err == nil && got != tc.want) {
				t.Errorf("got %d, %v, want %d, %v", got, err, tc.want, tc.err)
			}
			out := w.String()
			if !strings.HasPrefix(out, "Pick one.\n1  alpha\n2  beta\n3  gamma\nChoose 1-3: ") {
				t.Errorf("menu: %q", out)
			}
			if n := strings.Count(out, "is not a choice"); n != tc.bad {
				t.Errorf("%d bad entries shown, want %d: %q", n, tc.bad, out)
			}
		})
	}
}

func TestChooseNumbersAlign(t *testing.T) {
	items := make([]string, 10)
	for i := range items {
		items[i] = "x"
	}
	var w bytes.Buffer
	p := newPrompter(strings.NewReader("10\n"), &w)
	if n, err := p.choose(context.Background(), "", items); err != nil || n != 9 {
		t.Fatal(n, err)
	}
	if !strings.Contains(w.String(), " 1  x\n") || !strings.Contains(w.String(), "10  x\n") {
		t.Errorf("menu: %q", w.String())
	}
	if menuIndent(10) != "    " || menuIndent(9) != "   " {
		t.Errorf("indent %q %q", menuIndent(10), menuIndent(9))
	}
}

// Input read ahead for one prompt stays for the next.
func TestPrompterKeepsInputBetweenPrompts(t *testing.T) {
	var w bytes.Buffer
	p := newPrompter(strings.NewReader("2\nvalue\n"), &w)
	if n, err := p.choose(context.Background(), "", []string{"a", "b"}); err != nil || n != 1 {
		t.Fatal(n, err)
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
	_, err := p.choose(ctx, "", []string{"a", "b"})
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
		h.env.Stdin = strings.NewReader("2\n")
		n, err := h.env.pick(ctx, "kind", "Title", []string{"aws", "ssh"})
		if err != nil || n != 1 {
			t.Errorf("got %d, %v", n, err)
		}
		if !strings.Contains(h.errb.String(), "Title\n1  aws\n2  ssh\n") {
			t.Errorf("menu: %q", h.errb.String())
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
