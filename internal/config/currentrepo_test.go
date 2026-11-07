package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadCurrentRepoDefaults(t *testing.T) {
	want := ForgeLevels{Origin: PermRead, OtherRemotes: PermRead}
	check := func(name string, c Config, err error) {
		t.Helper()
		if err != nil || c.CurrentRepo.GitHub != want || c.CurrentRepo.GitLab != want {
			t.Errorf("%s: got %+v, %v", name, c.CurrentRepo, err)
		}
	}
	c, err := Load(filepath.Join(t.TempDir(), "nope.json"), false)
	check("missing file", c, err)
	for _, body := range []string{
		`{}`,
		`{"current_repo":{}}`,
		`{"current_repo":{"github":{},"gitlab":{}}}`,
	} {
		c, err := loadString(t, body)
		check(body, c, err)
	}
}

func TestLoadCurrentRepo(t *testing.T) {
	c, err := loadString(t, `{"current_repo":{
		"github":{"origin":"write","other_remotes":"no"},
		"gitlab":{"other_remotes":"write"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.CurrentRepo.GitHub; got != (ForgeLevels{Origin: PermWrite, OtherRemotes: LevelNo}) {
		t.Errorf("github = %+v", got)
	}
	if got := c.CurrentRepo.GitLab; got != (ForgeLevels{Origin: PermRead, OtherRemotes: PermWrite}) {
		t.Errorf("gitlab = %+v", got)
	}
	// The gitlab levels load without a gitlab section. They have no effect
	// there, which is up to the caller.
	if c.GitLab != nil {
		t.Errorf("gitlab section = %+v", c.GitLab)
	}
}

func TestLoadCurrentRepoRejects(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"null":              {`{"current_repo":null}`, "must be an object"},
		"list":              {`{"current_repo":[]}`, "must be an object"},
		"string":            {`{"current_repo":"read"}`, "must be an object"},
		"unknown key":       {`{"current_repo":{"bitbucket":{}}}`, "unknown key"},
		"key with case":     {`{"current_repo":{"GitHub":{}}}`, "unknown key"},
		"forge null":        {`{"current_repo":{"github":null}}`, "must be an object"},
		"forge string":      {`{"current_repo":{"gitlab":"read"}}`, "must be an object"},
		"forge unknown key": {`{"current_repo":{"github":{"upstream":"read"}}}`, "unknown key"},
		"level key case":    {`{"current_repo":{"github":{"Origin":"read"}}}`, "unknown key"},
		"level case":        {`{"current_repo":{"github":{"origin":"Write"}}}`, "must be"},
		"level unknown":     {`{"current_repo":{"github":{"origin":"admin"}}}`, "must be"},
		"level empty":       {`{"current_repo":{"github":{"origin":""}}}`, "must be"},
		"level null":        {`{"current_repo":{"github":{"other_remotes":null}}}`, "must be"},
		"level bool":        {`{"current_repo":{"github":{"other_remotes":false}}}`, "must be"},
		"dup forge":         {`{"current_repo":{"github":{},"GITHUB":{}}}`, "duplicate key"},
		"dup level":         {`{"current_repo":{"github":{"origin":"no","origin":"write"}}}`, "duplicate key"},
		"dup section":       {`{"current_repo":{},"Current_Repo":{}}`, "duplicate key"},
	} {
		_, err := loadString(t, tc.body)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "config.json") {
			t.Errorf("%s: err = %v, want %q and the file name", name, err, tc.want)
		}
	}
}
