package currentrepo

import (
	"strings"
	"testing"
)

func TestEscapeName(t *testing.T) {
	long := strings.Repeat("a", 70)
	for _, tc := range []struct{ in, want string }{
		{"origin", "origin"},
		{"my-fork_2.x", "my-fork_2.x"},
		{"", `""`},
		{"a b", `"a\x20b"`},
		{`a"b`, `"a\x22b"`},
		{`a\b`, `"a\x5cb"`},
		{"e\x1b[31mred", `"e\x1b[31mred"`},
		{"\xff\x00", `"\xff\x00"`},
		{"ü", `"\xc3\xbc"`},
		{"a/b", `"a/b"`},
		{long, strings.Repeat("a", 64) + "..."},
		// Cut first, then escaped: 64 raw bytes of spaces become 64 escapes.
		{strings.Repeat(" ", 65), `"` + strings.Repeat(`\x20`, 64) + `"...`},
	} {
		if got := EscapeName(tc.in); got != tc.want {
			t.Errorf("EscapeName(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestEscapeURL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://github.com/me/app.git", "https://github.com/me/app.git"},
		{"git@github.com:me/app.git", "git@github.com:me/app.git"},
		{"/path with space/\"q\"\\x", `/path\x20with\x20space/\x22q\x22\x5cx`},
		{"https://h/\x1b]0;x\x07\x7f\x80\xfe", `https://h/\x1b]0;x\x07\x7f\x80\xfe`},
		{"a\nb\tc\rd", `a\x0ab\x09c\x0dd`},
	} {
		if got := EscapeURL(tc.in); got != tc.want {
			t.Errorf("EscapeURL(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
	long := "https://github.com/" + strings.Repeat("\xff", 300)
	got := EscapeURL(long)
	want := "https://github.com/" + strings.Repeat(`\xff`, 256-len("https://github.com/")) + "..."
	if got != want {
		t.Errorf("long URL = %s", got)
	}
	plain := strings.Repeat("x", 256)
	if EscapeURL(plain) != plain {
		t.Error("256 bytes were cut")
	}
	if EscapeURL(plain+"y") != plain+"..." {
		t.Error("257 bytes were not cut")
	}
}

func TestEscapePathNeverCuts(t *testing.T) {
	long := "/" + strings.Repeat("a", 400)
	if got := EscapePath(long); got != long {
		t.Errorf("cut a long path: %d bytes", len(got))
	}
	if got, want := EscapePath("/w/a b\"c\\d\n"), `/w/a\x20b\x22c\x5cd\x0a`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
