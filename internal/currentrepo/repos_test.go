package currentrepo

import (
	"reflect"
	"testing"
)

func TestRepos(t *testing.T) {
	remotes := []Remote{
		{Name: "Origin", URLs: []string{"git@github.com:cap/app.git"}},
		{Name: "fork", URLs: []string{"https://github.com/me/fork.git"}},
		// A repo behind origin and other remotes is named after origin.
		{Name: "a-mirror", URLs: []string{"https://github.com/Me/App"}},
		{Name: "origin", URLs: []string{"https://github.com/me/app.git", "git@gitlab.example.com:g/p.git", "/srv/local"}},
		// Behind two other remotes: the first name in byte order.
		{Name: "up2", URLs: []string{"https://github.com/up/app.git"}},
		{Name: "Up1", URLs: []string{"ssh://git@github.com/up/app.git"}},
		{Name: "gl", URLs: []string{"https://gitlab.example.com/g/other", "https://gitlab.other.example/g/p"}},
	}
	repos, ignored := Repos(remotes, testGitLab)
	want := []RemoteRepo{
		{Repo: ForgeRepo{GitHub, "cap/app"}, Remote: "Origin"},
		{Repo: ForgeRepo{GitHub, "Me/App"}, Remote: "origin"},
		{Repo: ForgeRepo{GitHub, "me/fork"}, Remote: "fork"},
		{Repo: ForgeRepo{GitHub, "up/app"}, Remote: "Up1"},
		{Repo: ForgeRepo{GitLab, "g/other"}, Remote: "gl"},
		{Repo: ForgeRepo{GitLab, "g/p"}, Remote: "origin"},
	}
	if !reflect.DeepEqual(repos, want) {
		t.Errorf("repos =\n%+v\nwant\n%+v", repos, want)
	}
	if len(ignored) != 2 || ignored[0].Remote != "origin" || ignored[0].URL != "/srv/local" ||
		ignored[1].Remote != "gl" || ignored[0].Reason == "" {
		t.Errorf("ignored = %+v", ignored)
	}
}

func TestReposGitLabNeedsSection(t *testing.T) {
	repos, ignored := Repos([]Remote{{Name: "origin", URLs: []string{"https://gitlab.example.com/g/p"}}}, nil)
	if len(repos) != 0 || len(ignored) != 1 {
		t.Errorf("repos = %+v, ignored = %+v", repos, ignored)
	}
}

func TestReposEmpty(t *testing.T) {
	repos, ignored := Repos(nil, nil)
	if len(repos) != 0 || len(ignored) != 0 {
		t.Errorf("repos = %+v, ignored = %+v", repos, ignored)
	}
}
