package logscrub

import (
	"bytes"
	"testing"
)

func TestWriter(t *testing.T) {
	var buf bytes.Buffer
	s := NewWriter(&buf)
	s.Add("")
	s.Add("glpat-fake-one")
	s.Add("glpat-fake-one")
	line := "a glpat-fake-one b glpat-fake-two\n"
	s.Write([]byte(line))
	s.Add("glpat-fake-two")
	s.Write([]byte(line))
	want := "a [redacted] b glpat-fake-two\na [redacted] b [redacted]\n"
	if buf.String() != want {
		t.Errorf("got %q", buf.String())
	}
	if got := s.Scrub("x glpat-fake-two"); got != "x [redacted]" {
		t.Errorf("Scrub %q", got)
	}
}

func TestWriterOverlap(t *testing.T) {
	var buf bytes.Buffer
	s := NewWriter(&buf)
	s.Add("fake")
	s.Add("glpat-fake-one")
	s.Write([]byte("a glpat-fake-one b fake\n"))
	if want := "a [redacted] b [redacted]\n"; buf.String() != want {
		t.Errorf("got %q, want %q", buf.String(), want)
	}
}

func TestWriterSplitWrites(t *testing.T) {
	var buf bytes.Buffer
	s := NewWriter(&buf)
	s.Add("glpat-fake-one")
	for _, part := range []string{"a glpat-fa", "ke-one b\nc glpat-", "fake-o", "ne"} {
		if n, err := s.Write([]byte(part)); n != len(part) || err != nil {
			t.Fatalf("write %q: %d %v", part, n, err)
		}
	}
	if want := "a [redacted] b\n"; buf.String() != want {
		t.Errorf("before flush %q, want %q", buf.String(), want)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if want := "a [redacted] b\nc [redacted]"; buf.String() != want {
		t.Errorf("after flush %q, want %q", buf.String(), want)
	}
	s.Write([]byte("d\n"))
	if want := "a [redacted] b\nc [redacted]d\n"; buf.String() != want {
		t.Errorf("after write %q, want %q", buf.String(), want)
	}
}
