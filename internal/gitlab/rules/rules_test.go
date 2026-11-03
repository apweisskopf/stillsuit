package rules

import (
	"reflect"
	"testing"
)

func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		pattern, path string
		want          bool
	}{
		{"team/app", "team/app", true},
		{"team/app", "team/other", false},
		{"team/app", "team/app/sub", false},
		{"team/*", "team/app", true},
		{"team/*", "team/sub/app", false},
		{"team/*", "team", false},
		{"team/app-*", "team/app-one", true},
		{"team/app-*", "team/app-", true},
		{"team/app-*", "team/app", false},
		{"team/*-app", "team/my-app", true},
		{"team/a*b*c", "team/axxbxxc", true},
		{"team/a*b*c", "team/axxbxx", false},
		{"*/app", "team/app", true},
		{"*/app", "a/b/app", false},
		{"**/app", "app", true},
		{"**/app", "team/app", true},
		{"**/app", "team/sub/app", true},
		{"**/app", "team/sub/other", false},
		{"team/**/app", "team/app", true},
		{"team/**/app", "team/a/b/app", true},
		{"team/**/app", "team/a/b/other", false},
		{"team/**/app", "other/a/app", false},
		{"team/**", "team", true},
		{"team/**", "team/app", true},
		{"team/**", "team/sub/app", true},
		{"team/**", "teamx/app", false},
		{"team/**", "x/team/app", false},
		{"**", "team/app", true},
		{"**", "a/b/c/d", true},
		{"**/**", "team/app", true},
		{"a/**/**/b", "a/b", true},
		{"Team/App", "team/app", true},
		{"team/app", "TEAM/App", true},
	} {
		if got := Match(tc.pattern, tc.path); got != tc.want {
			t.Errorf("Match(%q, %q) = %v, want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
}

func TestFind(t *testing.T) {
	rs := []Rule{
		{"team/secret", Read},
		{"team/**", Write},
		{"**", Read},
	}
	for path, want := range map[string]string{
		"team/secret":      Read,
		"Team/Secret":      Read,
		"team/app":         Write,
		"team/sub/app":     Write,
		"other/app":        Read,
		"other/sub/secret": Read,
	} {
		i, ok := Find(rs, path)
		if !ok || rs[i].Permissions != want {
			t.Errorf("Find(%q) = %d, %v, want a rule with %q", path, i, ok, want)
		}
	}
}

func TestFindFirstMatchWins(t *testing.T) {
	rs := []Rule{{"team/app", Read}, {"team/**", Write}}
	if i, ok := Find(rs, "team/app"); !ok || i != 0 {
		t.Errorf("got %d, %v, want the first rule", i, ok)
	}
	if i, ok := Find(rs, "team/lib"); !ok || i != 1 {
		t.Errorf("got %d, %v, want the second rule", i, ok)
	}
}

func TestFindNoMatch(t *testing.T) {
	if i, ok := Find([]Rule{{"team/*", Write}}, "other/app"); ok || i != -1 {
		t.Errorf("got %d, %v, want no match", i, ok)
	}
	if _, ok := Find(nil, "team/app"); ok {
		t.Error("no rules must not match")
	}
}

// GitLab answers an unknown permission name with 500, so the names are
// pinned exactly.
func TestTokenPermissions(t *testing.T) {
	for set, want := range map[string][]string{
		"read":  {"download_code"},
		"write": {"download_code", "push_code"},
	} {
		got, ok := TokenPermissions(set)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("TokenPermissions(%q) = %v, %v, want %v", set, got, ok, want)
		}
	}
	if _, ok := TokenPermissions("admin"); ok {
		t.Error("unknown set must not map")
	}
}

func TestTokenPermissionsCopy(t *testing.T) {
	p, _ := TokenPermissions(Read)
	p[0] = "changed"
	if q, _ := TokenPermissions(Read); q[0] != "download_code" {
		t.Errorf("the table was changed: %v", q)
	}
}
