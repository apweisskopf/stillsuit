package currentrepo

import "testing"

func TestStripURL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://me:secret@github.com/me/app.git", "https://github.com/me/app.git"},
		{"https://me@github.com/me/app.git", "https://github.com/me/app.git"},
		{"https://a@b:c@github.com:443/me/app", "https://github.com:443/me/app"},
		{"https://github.com/me/app.git", "https://github.com/me/app.git"},
		{"https://github.com/me/a@b", "https://github.com/me/a@b"},
		{"https://me:secret@github.com", "https://github.com"},
		{"https://host?x@evil/me/app", "https://host?x@evil/me/app"},
		{"ssh://git@github.com:22/me/app.git", "ssh://github.com:22/me/app.git"},
		{"ssh://git@gitlab.example.com/g/p", "ssh://gitlab.example.com/g/p"},
		{"http://me:secret@example.com/x", "http://example.com/x"},
		{"git+ssh://me@example.com/x", "git+ssh://example.com/x"},
		{"HTTPS://me:secret@github.com/me/app", "HTTPS://github.com/me/app"},
		{"git@github.com:up/app.git", "github.com:up/app.git"},
		{"a@b@github.com:me/app", "github.com:me/app"},
		{"git@github.com:me/a@b", "github.com:me/a@b"},
		{"git@host:a://b", "host:a://b"},
		{"github.com:up/app.git", "github.com:up/app.git"},
		{"/srv/me@x/app", "/srv/me@x/app"},
		{"./me@x:app", "./me@x:app"},
		{"me@x", "me@x"},
		{"", ""},
	} {
		if got := StripURL(tc.in); got != tc.want {
			t.Errorf("StripURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// The stripped URL parses to the same repo as the raw one, so a pinned URL
// compares like the URL it came from.
func TestStripURLKeepsRepo(t *testing.T) {
	for _, u := range []string{
		"https://me:secret@github.com/me/app.git",
		"https://a@b:c@github.com:443/me/app",
		"ssh://git@github.com:2222/me/app",
		"git@github.com:me/app.git",
		"a@b@github.com:me/app",
		"me:secret@github.com:me/app",
		"https://me:secret@gitlab.example.com/Git/Sub/g/p",
		"git@gitlab.example.com:g/sub/p.git",
		"https://me@evil.example/github.com/me/app",
	} {
		want, werr := ParseURL(u, testGitLabRoot)
		got, gerr := ParseURL(StripURL(u), testGitLabRoot)
		if got != want || (werr == nil) != (gerr == nil) {
			t.Errorf("%q: stripped %+v, %v, raw %+v, %v", u, got, gerr, want, werr)
		}
	}
}
