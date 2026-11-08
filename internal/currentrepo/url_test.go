package currentrepo

import (
	"strings"
	"testing"

	"stillsuit/internal/config"
)

var testGitLab = &config.GitLab{Host: "gitlab.example.com"}
var testGitLabRoot = &config.GitLab{Host: "gitlab.example.com", Root: "Git/Sub"}

func TestParseURLGitHub(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://github.com/me/app", "me/app"},
		{"https://github.com/me/app.git", "me/app"},
		{"https://github.com/me/app/", "me/app"},
		{"https://github.com/me/app.git/", "me/app"},
		{"https://GitHub.COM/Me/App.git", "Me/App"},
		{"https://github.com:443/me/app", "me/app"},
		{"https://me@github.com/me/app", "me/app"},
		{"https://me:secret@github.com/me/app", "me/app"},
		{"https://github.com/me/.github", "me/.github"},
		{"ssh://github.com/me/app.git", "me/app"},
		{"ssh://git@github.com/me/app.git", "me/app"},
		{"ssh://git@github.com:22/me/app.git", "me/app"},
		{"ssh://git@GITHUB.com:2222/me/app", "me/app"},
		{"github.com:me/app.git", "me/app"},
		{"git@github.com:me/app.git", "me/app"},
		{"git@github.com:me/app", "me/app"},
		{"a@b@github.com:me/app", "me/app"},
		{"git@github.com:me/app.git/", "me/app"},
	} {
		got, err := ParseURL(tc.in, nil)
		if err != nil || got != (ForgeRepo{Forge: GitHub, Path: tc.want}) {
			t.Errorf("ParseURL(%q) = %+v, %v, want %s", tc.in, got, err, tc.want)
		}
	}
}

func TestParseURLIgnored(t *testing.T) {
	for _, in := range []string{
		// Known limits: not github.com.
		"ssh://git@ssh.github.com:443/me/app",
		"https://www.github.com/me/app",
		"https://api.github.com/me/app",
		"github.com.:me/app",
		// Other schemes and local paths.
		"http://github.com/me/app",
		"git://github.com/me/app",
		"git+ssh://git@github.com/me/app",
		"HTTPS://github.com/me/app",
		"file:///srv/me/app",
		"/srv/github.com:me/app",
		"./github.com:me/app",
		"../app",
		"app",
		"",
		// Ports.
		"https://github.com:8443/me/app",
		"https://github.com:/me/app",
		"ssh://github.com:/me/app",
		"ssh://github.com:0/me/app",
		"ssh://github.com:65536/me/app",
		"ssh://github.com:x/me/app",
		// Query, fragment, %.
		"https://github.com/me/app?x=1",
		"https://github.com/me/app#x",
		"https://github.com/me/%61pp",
		// Odd bytes.
		"https://github.com/me/a pp",
		"https://github.com/me/app\n",
		"https://github.com/me\\app",
		"https://github.com/me/äpp",
		// Paths.
		"https://github.com",
		"https://github.com/",
		"https://github.com/me",
		"https://github.com/me/",
		"https://github.com/me/app/x",
		"https://github.com//me/app",
		"https://github.com/me//app",
		"github.com:/me/app",
		"github.com:me",
		"https://github.com/me.x/app",
		"https://github.com/me/app.git.git",
		"https://github.com/me/app.GIT",
		"https://github.com/me/app.wiki",
		"https://github.com/me/app.",
		"https://github.com/me/..app",
		"https://github.com/me/...",
		"https://github.com/me/a~b",
		// User part that hides another host.
		"https://github.com@evil.example/me/app",
		"https://github.com:443@evil.example/me/app",
		// GitLab URLs without a gitlab section.
		"https://gitlab.example.com/g/p",
	} {
		if got, err := ParseURL(in, nil); err == nil {
			t.Errorf("ParseURL(%q) = %+v, want ignored", in, got)
		}
	}
}

func TestParseURLErrorHidesURL(t *testing.T) {
	for _, in := range []string{
		"https://me:secret@evil.example/a/b",
		"https://me:secret@github.com/a",
		"https://me:secret@github.com/a/b?x",
	} {
		_, err := ParseURL(in, testGitLab)
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("ParseURL(%q) err = %v", in, err)
		}
	}
}

func TestParseURLGitLab(t *testing.T) {
	for _, tc := range []struct {
		in   string
		gl   *config.GitLab
		want string
	}{
		{"https://gitlab.example.com/g/p", testGitLab, "g/p"},
		{"https://GitLab.Example.com:443/G/sub/P.git/", testGitLab, "G/sub/P"},
		{"https://me:tok@gitlab.example.com/g/p.git", testGitLab, "g/p"},
		{"ssh://git@gitlab.example.com:2222/g/p.git", testGitLab, "g/p"},
		{"git@gitlab.example.com:g/a.b/p_-x.git", testGitLab, "g/a.b/p_-x"},
		{"gitlab.example.com:g/p", testGitLab, "g/p"},
		// The context root only applies to HTTPS and matches with case.
		{"https://gitlab.example.com/Git/Sub/g/p.git", testGitLabRoot, "g/p"},
		{"git@gitlab.example.com:g/p.git", testGitLabRoot, "g/p"},
		{"ssh://git@gitlab.example.com/g/p.git", testGitLabRoot, "g/p"},
		// GitHub still parses with a gitlab section.
		{"git@github.com:me/app.git", testGitLab, "me/app"},
	} {
		got, err := ParseURL(tc.in, tc.gl)
		if err != nil || got.Path != tc.want {
			t.Errorf("ParseURL(%q) = %+v, %v, want %s", tc.in, got, err, tc.want)
		}
		if strings.Contains(tc.in, "github.com") {
			if got.Forge != GitHub {
				t.Errorf("ParseURL(%q) forge = %s", tc.in, got.Forge)
			}
		} else if got.Forge != GitLab {
			t.Errorf("ParseURL(%q) forge = %s", tc.in, got.Forge)
		}
	}
}

func TestParseURLGitLabIgnored(t *testing.T) {
	for _, tc := range []struct {
		in string
		gl *config.GitLab
	}{
		{"https://gitlab.example.com/p", testGitLab},
		{"https://gitlab.example.com/g/", testGitLab},
		{"https://gitlab.example.com/g//p", testGitLab},
		{"https://gitlab.example.com/g/./p", testGitLab},
		{"https://gitlab.example.com/g/../p", testGitLab},
		{"https://gitlab.example.com/g/p*", testGitLab},
		{"https://gitlab.example.com/g/p?x", testGitLab},
		{"https://gitlab.example.com:8443/g/p", testGitLab},
		{"http://gitlab.example.com/g/p", testGitLab},
		{"git@gitlab.example.com:p.git", testGitLab},
		// Known limit: an SSH host that differs from gitlab.host.
		{"git@ssh.gitlab.example.com:g/p.git", testGitLab},
		{"git@gitlab.other.example:g/p.git", testGitLab},
		// Context root missing, with other case, or only partly there.
		{"https://gitlab.example.com/g/p", testGitLabRoot},
		{"https://gitlab.example.com/git/sub/g/p", testGitLabRoot},
		{"https://gitlab.example.com/Git/g/p", testGitLabRoot},
		{"https://gitlab.example.com/Git/Sub/p", testGitLabRoot},
		{"https://gitlab.example.com/Git/SubX/g/p", testGitLabRoot},
	} {
		if got, err := ParseURL(tc.in, tc.gl); err == nil {
			t.Errorf("ParseURL(%q, root %q) = %+v, want ignored", tc.in, tc.gl.Root, got)
		}
	}
}

func TestForgeRepoKey(t *testing.T) {
	a := ForgeRepo{Forge: GitHub, Path: "Me/App"}
	b := ForgeRepo{Forge: GitHub, Path: "me/app"}
	c := ForgeRepo{Forge: GitLab, Path: "me/app"}
	if a.Key() != b.Key() || a.Key() == c.Key() {
		t.Errorf("keys %s %s %s", a.Key(), b.Key(), c.Key())
	}
}

func TestHintHosts(t *testing.T) {
	rm := func(urls ...string) Remote { return Remote{Name: "r", URLs: urls} }
	for name, tc := range map[string]struct {
		in   []Remote
		want []string
	}{
		"none":         {nil, nil},
		"github only":  {[]Remote{rm("https://github.com/me/app", "git@GitHub.com:me/app.git")}, nil},
		"local":        {[]Remote{rm("/srv/app.git", "../app", "file:///srv/app.git")}, nil},
		"http and git": {[]Remote{rm("http://git.example.test/g/p", "git://git.example.test/g/p")}, nil},
		"one host": {[]Remote{rm("https://me:secret@Git.Example.test:8443/g/p.git", "git@git.example.test:g/p.git", "ssh://git@git.example.test:2222/g/p")},
			[]string{"git.example.test"}},
		"sorted": {[]Remote{rm("https://zeta.example.test/g/p"), rm("https://alpha.example.test/g/p")}, []string{"alpha.example.test", "zeta.example.test"}},
		"mixed":  {[]Remote{rm("https://github.com/me/app", "https://git.example.test/g/p")}, []string{"git.example.test"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := HintHosts(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("HintHosts = %q, want %q", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("HintHosts = %q, want %q", got, tc.want)
				}
			}
		})
	}
}
