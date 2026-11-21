package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestLoadPlaceholders(t *testing.T) {
	c, err := loadString(t, `{
		"github":[{"match":"@origin","permissions":"write"},{"match":"@remotes","permissions":"read"}],
		"gitlab":{"host":"gitlab.example.com","rules":[{"match":"@remotes","permissions":"read"}]}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []GitHubRule{{Match: "@origin", Permissions: PermWrite}, {Match: "@remotes", Permissions: PermRead}}
	if !reflect.DeepEqual(c.GitHub, want) {
		t.Errorf("github = %+v", c.GitHub)
	}
	if want := []GitLabRule{{Match: "@remotes", Permissions: PermRead}}; !reflect.DeepEqual(c.GitLab.Rules, want) {
		t.Errorf("gitlab = %+v", c.GitLab.Rules)
	}
}

// TestCheckPlaceholder checks the parse rules of a placeholder in both
// sections, in the config and for the commands of a session.
func TestCheckPlaceholder(t *testing.T) {
	for _, tc := range []struct{ match, err string }{
		{"@origin", ""},
		{"@remotes", ""},
		{"@Origin", `unknown placeholder "@Origin"`},
		{"@upstream", `unknown placeholder "@upstream"`},
		{"@remote:fork", `unknown placeholder "@remote:fork"`},
		{"@", `unknown placeholder "@"`},
		{"@origin/*", `unknown placeholder "@origin/*"`},
		{"me/@origin", "character"},
	} {
		for name, check := range map[string]func(string) error{"github": CheckGitHubMatch, "gitlab": CheckGitLabMatch} {
			err := check(tc.match)
			if (tc.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s %q: err = %v, want %q", name, tc.match, err, tc.err)
			}
		}
	}

	// In the config the error names the rule.
	for _, body := range []string{
		`{"github":[{"match":"a/b","permissions":"read"},{"match":"@upstream","permissions":"read"}]}`,
		`{"gitlab":{"host":"gitlab.example.com","rules":[{"match":"a/b","permissions":"read"},{"match":"@upstream","permissions":"read"}]}}`,
	} {
		_, err := loadString(t, body)
		if err == nil || !strings.Contains(err.Error(), `rule 2: unknown placeholder "@upstream"`) {
			t.Errorf("err = %v", err)
		}
	}
}
