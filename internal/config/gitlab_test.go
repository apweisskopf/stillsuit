package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestLoadGitLab(t *testing.T) {
	c, err := loadString(t, `{"gitlab":{"host":"GitLab.Example.com","rules":[
		{"match":"team/secret","permissions":"read"},
		{"match":"team/**","permissions":"write"},
		{"match":"**","permissions":"read"}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	want := &GitLab{Host: "gitlab.example.com", Rules: []GitLabRule{
		{"team/secret", PermRead},
		{"team/**", PermWrite},
		{"**", PermRead},
	}}
	if !reflect.DeepEqual(c.GitLab, want) {
		t.Fatalf("got %+v, want %+v", c.GitLab, want)
	}
}

func TestLoadGitLabNone(t *testing.T) {
	c, err := loadString(t, `{}`)
	if err != nil || c.GitLab != nil {
		t.Fatalf("got %+v, %v", c.GitLab, err)
	}
}

func TestLoadGitLabMissingRules(t *testing.T) {
	c, err := loadString(t, `{"gitlab":{"host":"GitLab.example.com/Git"}}`)
	if err != nil || c.GitLab == nil || c.GitLab.Rules == nil || len(c.GitLab.Rules) != 0 {
		t.Fatalf("got %+v, %v", c.GitLab, err)
	}
	if c.GitLab.Host != "gitlab.example.com" || c.GitLab.Root != "Git" {
		t.Fatalf("got %+v", c.GitLab)
	}
	// A missing list still gets the host checks.
	if _, err := loadString(t, `{"gitlab":{"host":"github.com"}}`); err == nil {
		t.Fatal("github.com accepted without rules")
	}
}

func TestLoadGitLabEmptyRules(t *testing.T) {
	c, err := loadString(t, `{"gitlab":{"host":"gitlab.example.com","rules":[]}}`)
	if err != nil || c.GitLab == nil || len(c.GitLab.Rules) != 0 {
		t.Fatalf("got %+v, %v", c.GitLab, err)
	}
}

func TestLoadGitLabRejects(t *testing.T) {
	rule := func(m string) string {
		return `{"gitlab":{"host":"gitlab.example.com","rules":[{"match":"` + m + `","permissions":"read"}]}}`
	}
	host := func(h string) string {
		return `{"gitlab":{"host":"` + h + `","rules":[]}}`
	}
	for name, tc := range map[string]struct{ body, want string }{
		"null":              {`{"gitlab":null}`, "must be an object"},
		"list":              {`{"gitlab":[]}`, "must be an object"},
		"string":            {`{"gitlab":"gitlab.example.com"}`, "must be an object"},
		"unknown key":       {`{"gitlab":{"host":"h.example","rules":[],"token":"x"}}`, "unknown field"},
		"unknown rule key":  {`{"gitlab":{"host":"h.example","rules":[{"match":"a/b","permissions":"read","x":1}]}}`, "unknown field"},
		"missing host":      {`{"gitlab":{"rules":[]}}`, "missing host"},
		"null rules":        {`{"gitlab":{"host":"h.example","rules":null}}`, "not null"},
		"rules not list":    {`{"gitlab":{"host":"h.example","rules":{}}}`, "list of rules"},
		"null rule":         {`{"gitlab":{"host":"h.example","rules":[null]}}`, "not null"},
		"missing match":     {`{"gitlab":{"host":"h.example","rules":[{"permissions":"read"}]}}`, "missing match"},
		"missing perms":     {`{"gitlab":{"host":"h.example","rules":[{"match":"a/b"}]}}`, "missing permissions"},
		"bad permissions":   {`{"gitlab":{"host":"h.example","rules":[{"match":"a/b","permissions":"admin"}]}}`, "unknown permissions"},
		"empty permissions": {`{"gitlab":{"host":"h.example","rules":[{"match":"a/b","permissions":""}]}}`, "unknown permissions"},
		"scheme":            {host("https://gitlab.example.com"), "has a scheme"},
		"port":              {host("gitlab.example.com:443"), "host"},
		"root slashes":      {host("gitlab.example.com//"), "empty segment"},
		"root double":       {host("gitlab.example.com/git//"), "empty segment"},
		"root inner double": {host("gitlab.example.com/a//b"), "empty segment"},
		"root dot":          {host("gitlab.example.com/."), "the segment"},
		"root dotdot alone": {host("gitlab.example.com/.."), "the segment"},
		"root dotdot":       {host("gitlab.example.com/a/../b"), "the segment"},
		"root unicode":      {host("gitlab.example.com/g\u00eft"), "character"},
		"root query":        {host("gitlab.example.com/git?x"), "character"},
		"root hash":         {host("gitlab.example.com/git#x"), "character"},
		"root percent":      {host("gitlab.example.com/g%2Fit"), "character"},
		"root space":        {host("gitlab.example.com/a b"), "character"},
		"root colon":        {host("gitlab.example.com/a:b"), "character"},
		"root bad host":     {host("https://gitlab.example.com/git"), "has a scheme"},
		"root port":         {host("gitlab.example.com:443/git"), "host"},
		"root ip":           {host("192.0.2.1/git"), "IP address"},
		"root github":       {host("GitHub.com/git"), "GitHub"},
		"root sub github":   {host("api.github.com/git"), "GitHub"},
		"ip":                {host("192.0.2.1"), "IP address"},
		"empty host":        {host(""), "host"},
		"wildcard host":     {host("*.example.com"), "host"},
		"kelvin sign":       {host("\u212aexample.com"), "host"},
		"github":            {host("github.com"), "GitHub"},
		"github upper":      {host("GitHub.com"), "GitHub"},
		"api github":        {host("api.github.com"), "GitHub"},
		"uploads github":    {host("uploads.github.com"), "GitHub"},
		"sub github":        {host("x.y.github.com"), "GitHub"},
		"sub github upper":  {host("API.GitHub.COM"), "GitHub"},
		"a**":               {rule("a**/b"), "whole segment"},
		"**b":               {rule("a/**b"), "whole segment"},
		"***":               {rule("a/***"), "whole segment"},
		"*** alone":         {rule("***"), "at least two segments"},
		"one segment":       {rule("team"), "at least two segments"},
		"one star":          {rule("*"), "at least two segments"},
		"empty match":       {rule(""), "at least two segments"},
		"empty segment":     {rule("a//b"), "empty segment"},
		"leading slash":     {rule("/a/b"), "empty segment"},
		"trailing slash":    {rule("a/b/"), "empty segment"},
		"bad character":     {rule("a/b c"), "character"},
		"question mark":     {rule("a/b?"), "character"},
	} {
		_, err := loadString(t, tc.body)
		if err == nil || !strings.Contains(err.Error(), "config.json") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want error naming the file and %q", name, err, tc.want)
		}
	}
}

func TestLoadGitLabHostAccepted(t *testing.T) {
	for _, h := range []string{"gitlab.example.com", "gitlab", "my-git.corp.example", "notgithub.com", "github.com.example.org", "1a.example.com"} {
		c, err := loadString(t, `{"gitlab":{"host":"`+h+`","rules":[]}}`)
		if err != nil || c.GitLab.Host != h {
			t.Errorf("%s: got %+v, %v", h, c.GitLab, err)
		}
	}
}

func TestLoadGitLabRoot(t *testing.T) {
	for _, tc := range []struct{ in, host, root, loaded string }{
		{"GitLab.Example.com", "gitlab.example.com", "", "gitlab.example.com"},
		{"GitLab.Example.com/", "gitlab.example.com", "", "gitlab.example.com"},
		{"GitLab.Example.com/Git", "gitlab.example.com", "Git", "gitlab.example.com/Git"},
		{"gitlab.example.com/git/", "gitlab.example.com", "git", "gitlab.example.com/git"},
		{"gitlab.example.com/a/B/c-d_e.f", "gitlab.example.com", "a/B/c-d_e.f", "gitlab.example.com/a/B/c-d_e.f"},
		{"gitlab.example.com/github.com", "gitlab.example.com", "github.com", "gitlab.example.com/github.com"},
		{"gitlab.example.com/192.0.2.1", "gitlab.example.com", "192.0.2.1", "gitlab.example.com/192.0.2.1"},
		{"gitlab.example.com/.git", "gitlab.example.com", ".git", "gitlab.example.com/.git"},
		{"gitlab.example.com/a..b/...", "gitlab.example.com", "a..b/...", "gitlab.example.com/a..b/..."},
	} {
		c, err := loadString(t, `{"gitlab":{"host":"`+tc.in+`","rules":[]}}`)
		if err != nil {
			t.Errorf("%s: %v", tc.in, err)
			continue
		}
		if c.GitLab.Host != tc.host || c.GitLab.Root != tc.root || c.GitLab.Loaded() != tc.loaded {
			t.Errorf("%s: got %q, %q, %q", tc.in, c.GitLab.Host, c.GitLab.Root, c.GitLab.Loaded())
		}
	}
}

func TestLoadGitLabMatchAccepted(t *testing.T) {
	for _, m := range []string{"**", "a/b", "a/b/c", "a/*", "*/*", "**/b", "a/**", "a/**/b", "a-b/c_d.e", "A/B*", "**/**"} {
		_, err := loadString(t, `{"gitlab":{"host":"gitlab.example.com","rules":[{"match":"`+m+`","permissions":"write"}]}}`)
		if err != nil {
			t.Errorf("%s: %v", m, err)
		}
	}
}

func TestLoadGitLabDupKey(t *testing.T) {
	_, err := loadString(t, `{"gitlab":{"host":"a.example","Host":"b.example","rules":[]}}`)
	if err == nil || !strings.Contains(err.Error(), "duplicate key") {
		t.Fatalf("err = %v", err)
	}
}

// The exported check is the one the config uses, so a rule added in a
// running session follows the same rules.
func TestCheckGitLabRule(t *testing.T) {
	for _, tc := range []struct {
		match, perm string
		ok          bool
	}{
		{"team/app", "read", true},
		{"team/sub/**", "write", true},
		{"**", "read", true},
		{"team", "read", false},
		{"team/a**", "read", false},
		{"team/app", "admin", false},
		{"team/app", "", false},
	} {
		err := CheckGitLabRule(tc.match, tc.perm)
		if (err == nil) != tc.ok {
			t.Errorf("CheckGitLabRule(%q, %q) = %v, want ok=%v", tc.match, tc.perm, err, tc.ok)
		}
	}
	if err := CheckGitLabMatch("a/b"); err != nil {
		t.Error(err)
	}
	if err := CheckGitLabMatch("a"); err == nil {
		t.Error("one segment accepted")
	}
}
