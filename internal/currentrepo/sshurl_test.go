package currentrepo

import (
	"strings"
	"testing"

	"stillsuit/internal/config"
)

// sshRemote is a remote whose URLs are the same on the host and in the
// container.
func sshRemote(name string, urls ...string) Remote {
	return Remote{Name: name, URLs: urls, ContainerURLs: urls}
}

func TestSSHWarnings(t *testing.T) {
	gl := &config.GitLab{Host: "gitlab.example.test", Root: "git"}
	hosts := []config.SSHHost{{User: "deploy", Host: "Build.Example.test"}}
	cases := []struct {
		name string
		url  string
		cfg  config.Config
		warn bool
	}{
		// git in the container rewrites some SSH URLs, see
		// TestReadContainerURLs. What is left is still SSH.
		{"github scp", "git@github.com:me/app.git", config.Config{}, true},
		// Not SSH.
		{"https", "https://github.com/me/app.git", config.Config{}, false},
		{"http", "http://other.example.test/g/p", config.Config{GitLab: gl}, false},
		{"git scheme", "git://other.example.test/g/p", config.Config{GitLab: gl}, false},
		{"file", "file:///srv/app.git", config.Config{GitLab: gl}, false},
		{"local path", "/srv/repos/app.git", config.Config{GitLab: gl}, false},
		{"relative path with colon", "../a:b", config.Config{GitLab: gl}, false},
		{"no host", ":g/p", config.Config{GitLab: gl}, false},
		// In the SSH allowlist.
		{"allowed", "deploy@build.example.test:app.git", config.Config{GitLab: gl}, false},
		{"allowed git+ssh", "git+ssh://deploy@build.example.test/app.git", config.Config{GitLab: gl}, false},
		// Not rewritten and not allowed.
		{"github other user", "me@github.com:me/app.git", config.Config{}, true},
		{"github no user", "github.com:me/app.git", config.Config{}, true},
		{"github host case", "git@GitHub.com:me/app.git", config.Config{}, true},
		{"github port", "ssh://git@github.com:22/me/app.git", config.Config{}, true},
		{"github over 443", "ssh://git@ssh.github.com:443/me/app.git", config.Config{GitLab: gl}, true},
		{"gitlab other user", "gitlab@gitlab.example.test:g/p.git", config.Config{GitLab: gl}, true},
		{"gitlab other ssh host", "git@ssh.gitlab.example.test:g/p.git", config.Config{GitLab: gl}, true},
		{"gitlab host case", "git@GitLab.example.test:g/p.git", config.Config{GitLab: gl}, true},
		{"ssh+git", "ssh+git://git@gitlab.example.test/g/p.git", config.Config{GitLab: gl}, true},
		{"git+ssh upper", "GIT+SSH://git@other.example.test/g/p.git", config.Config{GitLab: gl}, true},
		{"allowed user other host", "deploy@other.example.test:app.git", config.Config{GitLab: gl}, true},
		{"allowed host other user", "root@build.example.test:app.git", config.Config{GitLab: gl}, true},
		{"allowed host no user", "build.example.test:app.git", config.Config{GitLab: gl}, true},
		// Without a gitlab section the hint covers other hosts.
		{"no section other host", "gitlab@gitlab.example.test:g/p.git", config.Config{}, false},
		{"no section hint off", "gitlab@gitlab.example.test:g/p.git", levelsConfig("", "", "no", "no", nil), true},
		// Without a gitlab section, a URL that gets no hint warns.
		{"no section git+ssh", "git+ssh://git@git.example.test/g/p", config.Config{}, true},
		{"no section ssh+git", "ssh+git://git@git.example.test/g/p", config.Config{}, true},
		{"no section query", "git@git.example.test:g/p?x", config.Config{}, true},
		{"no section fragment", "git@git.example.test:g/p#x", config.Config{}, true},
		{"no section percent", "git@git.example.test:g/%70", config.Config{}, true},
		{"no section bad port", "ssh://git@git.example.test:99999/g/p", config.Config{}, true},
		{"no section odd byte", "git@git.example.test:g/p\x1b", config.Config{}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := SSHWarnings([]Remote{sshRemote("origin", c.url)}, c.cfg, hosts)
			if c.warn != (len(got) == 1) || len(got) > 1 {
				t.Fatalf("SSHWarnings(%q) = %+v, want warn %v", c.url, got, c.warn)
			}
			if c.warn && (got[0].Remote != "origin" || got[0].URL != c.url) {
				t.Errorf("got %+v", got[0])
			}
		})
	}
}

func TestSSHWarningsPort(t *testing.T) {
	// The container known_hosts holds only the name form of the entry, so
	// the port must match. No port and the scp-like form mean 22.
	gl := &config.GitLab{Host: "gitlab.example.test"}
	cases := []struct {
		entry int
		url   string
		warn  bool
	}{
		{2222, "ssh://git@gitlab.example.test:2222/g/p.git", false},
		{2222, "ssh://git@gitlab.example.test:2200/g/p.git", true},
		{2222, "ssh://git@gitlab.example.test:22/g/p.git", true},
		{2222, "git+ssh://deploy@gitlab.example.test/g/p.git", true},
		{2222, "deploy@gitlab.example.test:g/p.git", true},
		{0, "deploy@gitlab.example.test:g/p.git", false},
		{0, "ssh://deploy@gitlab.example.test/g/p.git", false},
		{0, "ssh://deploy@gitlab.example.test:22/g/p.git", false},
		{22, "deploy@gitlab.example.test:g/p.git", false},
		{0, "ssh://deploy@gitlab.example.test:2222/g/p.git", true},
		{0, "ssh://deploy@gitlab.example.test:022/g/p.git", true},
	}
	for _, c := range cases {
		user := "deploy"
		if strings.HasPrefix(c.url, "ssh://git@") {
			user = "git"
		}
		hosts := []config.SSHHost{{User: user, Host: "gitlab.example.test", Port: c.entry}}
		got := SSHWarnings([]Remote{sshRemote("origin", c.url)}, config.Config{GitLab: gl}, hosts)
		if c.warn != (len(got) == 1) {
			t.Errorf("entry port %d, %q: got %+v, want warn %v", c.entry, c.url, got, c.warn)
		}
	}
}

// The warning looks at the URLs as the container sees them, not at the
// URLs after the host insteadOf rewrites.
func TestSSHWarningsContainerURLs(t *testing.T) {
	hosts := []config.SSHHost{{User: "git", Host: "git.example.test", Port: 2222}}
	remotes := []Remote{
		{Name: "short", URLs: []string{"https://github.com/me/app"}, ContainerURLs: []string{"gh:me/app"}},
		{Name: "works", URLs: []string{"ssh://me@git.example.test:2222/g/p"}, ContainerURLs: []string{"https://git.example.test/g/p"}},
	}
	gl := &config.GitLab{Host: "git.example.test"}
	got := SSHWarnings(remotes, config.Config{GitLab: gl}, hosts)
	if len(got) != 1 || got[0] != (SSHRemote{"short", "gh:me/app"}) {
		t.Errorf("got %+v", got)
	}
	// Without a gitlab section, the hint comes from the host URLs.
	hinted := []Remote{{Name: "o", URLs: []string{"https://git.example.test/g/p"}, ContainerURLs: []string{"git@git.example.test:g/p"}}}
	if got := SSHWarnings(hinted, config.Config{}, nil); len(got) != 0 {
		t.Errorf("hinted: got %+v", got)
	}
}

// The levels play no part in the warning.
func TestSSHWarningsAllLevelsNo(t *testing.T) {
	no := levelsConfig("no", "no", "no", "no", nil)
	if got := SSHWarnings([]Remote{sshRemote("origin", "me@github.com:me/app.git")}, no, nil); len(got) != 1 {
		t.Errorf("got %+v", got)
	}
}

func TestSSHWarningsOrder(t *testing.T) {
	remotes := []Remote{
		sshRemote("origin", "https://github.com/me/app.git", "me@github.com:me/app.git"),
		sshRemote("up", "https://github.com/up/app.git", "ssh://me@github.com/up/app.git"),
	}
	got := SSHWarnings(remotes, config.Config{}, nil)
	want := []SSHRemote{{"origin", "me@github.com:me/app.git"}, {"up", "ssh://me@github.com/up/app.git"}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
