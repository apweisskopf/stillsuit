package currentrepo

import (
	"reflect"
	"testing"

	"stillsuit/internal/config"
)

func levelsConfig(ghOrigin, ghOther, glOrigin, glOther string, gl *config.GitLab) config.Config {
	return config.Config{
		GitLab: gl,
		CurrentRepo: config.CurrentRepo{
			GitHub: config.ForgeLevels{Origin: ghOrigin, OtherRemotes: ghOther},
			GitLab: config.ForgeLevels{Origin: glOrigin, OtherRemotes: glOther},
		},
	}
}

func TestLevel(t *testing.T) {
	l := config.ForgeLevels{Origin: config.PermWrite, OtherRemotes: config.LevelNo}
	for remote, want := range map[string]string{
		"origin":   config.PermWrite,
		"Origin":   config.LevelNo,
		"ORIGIN":   config.LevelNo,
		"origin ":  config.LevelNo,
		"upstream": config.LevelNo,
		"":         config.LevelNo,
	} {
		if got := Level(l, remote); got != want {
			t.Errorf("Level(%q) = %s, want %s", remote, got, want)
		}
	}
	if got := Level(config.ForgeLevels{}, "origin"); got != config.PermRead {
		t.Errorf("empty level = %s, want read", got)
	}
}

func TestGrants(t *testing.T) {
	cfg := levelsConfig(config.PermWrite, config.PermRead, config.PermRead, config.LevelNo, testGitLab)
	remotes := []Remote{
		{Name: "Origin", URLs: []string{"git@github.com:cap/app.git"}},
		{Name: "fork", URLs: []string{"https://github.com/me/fork.git"}},
		// A repo behind origin and other remotes gets the origin level and
		// is named after origin.
		{Name: "a-mirror", URLs: []string{"https://github.com/Me/App"}},
		{Name: "origin", URLs: []string{"https://github.com/me/app.git", "git@gitlab.example.com:g/p.git", "/srv/local"}},
		// Behind two other remotes: the first name in byte order.
		{Name: "up2", URLs: []string{"https://github.com/up/app.git"}},
		{Name: "Up1", URLs: []string{"ssh://git@github.com/up/app.git"}},
		{Name: "gl", URLs: []string{"https://gitlab.example.com/g/other", "https://gitlab.other.example/g/p"}},
	}
	grants, ignored := Grants(remotes, cfg)
	want := []Grant{
		{Repo: ForgeRepo{GitHub, "cap/app"}, Level: config.PermRead, Remote: "Origin"},
		{Repo: ForgeRepo{GitHub, "Me/App"}, Level: config.PermWrite, Remote: "origin"},
		{Repo: ForgeRepo{GitHub, "me/fork"}, Level: config.PermRead, Remote: "fork"},
		{Repo: ForgeRepo{GitHub, "up/app"}, Level: config.PermRead, Remote: "Up1"},
		{Repo: ForgeRepo{GitLab, "g/other"}, Level: config.LevelNo, Remote: "gl"},
		{Repo: ForgeRepo{GitLab, "g/p"}, Level: config.PermRead, Remote: "origin"},
	}
	if !reflect.DeepEqual(grants, want) {
		t.Errorf("grants =\n%+v\nwant\n%+v", grants, want)
	}
	if len(ignored) != 2 || ignored[0].Remote != "origin" || ignored[0].URL != "/srv/local" ||
		ignored[1].Remote != "gl" || ignored[0].Reason == "" {
		t.Errorf("ignored = %+v", ignored)
	}
}

func TestGrantsOriginLevelWins(t *testing.T) {
	// origin no, other read: the repo behind both gets no.
	cfg := levelsConfig(config.LevelNo, config.PermRead, config.PermRead, config.PermRead, nil)
	grants, _ := Grants([]Remote{
		{Name: "upstream", URLs: []string{"https://github.com/me/app"}},
		{Name: "origin", URLs: []string{"git@github.com:me/app.git"}},
	}, cfg)
	if len(grants) != 1 || grants[0].Level != config.LevelNo || grants[0].Remote != "origin" {
		t.Errorf("grants = %+v", grants)
	}
}

func TestGrantsGitLabNeedsSection(t *testing.T) {
	cfg := levelsConfig(config.PermRead, config.PermRead, config.PermWrite, config.PermWrite, nil)
	grants, ignored := Grants([]Remote{{Name: "origin", URLs: []string{"https://gitlab.example.com/g/p"}}}, cfg)
	if len(grants) != 0 || len(ignored) != 1 {
		t.Errorf("grants = %+v, ignored = %+v", grants, ignored)
	}
}

func TestGrantsEmpty(t *testing.T) {
	grants, ignored := Grants(nil, config.Config{})
	if len(grants) != 0 || len(ignored) != 0 {
		t.Errorf("grants = %+v, ignored = %+v", grants, ignored)
	}
}
