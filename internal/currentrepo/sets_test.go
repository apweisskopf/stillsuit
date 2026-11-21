package currentrepo

import (
	"reflect"
	"testing"

	"stillsuit/internal/config"
)

func TestSets(t *testing.T) {
	type sets = map[Forge]map[string][]string
	cfg := config.Config{GitLab: testGitLabRoot}
	for _, tc := range []struct {
		name    string
		remotes []Remote
		cfg     config.Config
		want    sets
	}{
		{"fetch and push URLs", []Remote{
			{Name: "origin", URLs: []string{"https://github.com/me/app.git", "git@github.com:me/push.git"}},
		}, cfg, sets{
			GitHub: {"@origin": {"me/app", "me/push"}, "@remotes": {"me/app", "me/push"}},
			GitLab: {"@origin": nil, "@remotes": nil},
		}},
		{"several remotes", []Remote{
			{Name: "upstream", URLs: []string{"https://github.com/up/app.git"}},
			// Behind origin and another remote: in @remotes once, and in
			// @origin.
			{Name: "mirror", URLs: []string{"https://github.com/me/app.git"}},
			{Name: "origin", URLs: []string{"https://github.com/Me/App.git"}},
			// The GitLab path has no context root.
			{Name: "gl", URLs: []string{"https://gitlab.example.com/Git/Sub/g/sub/p.git"}},
		}, cfg, sets{
			GitHub: {"@origin": {"me/app"}, "@remotes": {"me/app", "up/app"}},
			GitLab: {"@origin": nil, "@remotes": {"g/sub/p"}},
		}},
		{"origin with case", []Remote{
			{Name: "Origin", URLs: []string{"https://github.com/me/app.git"}},
		}, cfg, sets{
			GitHub: {"@origin": nil, "@remotes": {"me/app"}},
			GitLab: {"@origin": nil, "@remotes": nil},
		}},
		{"other forge", []Remote{
			{Name: "origin", URLs: []string{"git@gitlab.example.com:g/p.git", "/srv/local", "https://other.example/a/b"}},
		}, cfg, sets{
			GitHub: {"@origin": nil, "@remotes": nil},
			GitLab: {"@origin": {"g/p"}, "@remotes": {"g/p"}},
		}},
		{"gitlab without section", []Remote{
			{Name: "origin", URLs: []string{"git@gitlab.example.com:g/p.git"}},
		}, config.Config{}, sets{
			GitHub: {"@origin": nil, "@remotes": nil},
			GitLab: {"@origin": nil, "@remotes": nil},
		}},
		// No repo, no git or a failed git: no remotes at all.
		{"no remotes", nil, cfg, sets{
			GitHub: {"@origin": nil, "@remotes": nil},
			GitLab: {"@origin": nil, "@remotes": nil},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repos, _ := Repos(tc.remotes, tc.cfg.GitLab)
			if got := Sets(repos); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}
