package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func loadString(t *testing.T, body string) (Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(body), 0o600)
	return Load(p, false)
}

func TestLoadRejects(t *testing.T) {
	for name, body := range map[string]string{
		"unknown field":  `{"aws_profile":["a"]}`,
		"current_repo":   `{"current_repo":{}}`,
		"empty profile":  `{"aws_profiles":["a",""]}`,
		"dup profile":    `{"aws_profiles":["a","a"]}`,
		"relative proxy": `{"proxy_ca_file":"ca.pem"}`,
		"trailing data":  `{} {}`,
		"trailing brace": `{}}`,
		"trailing brack": `{}]`,
	} {
		_, err := loadString(t, body)
		if err == nil || !strings.Contains(err.Error(), "config.json") {
			t.Errorf("%s: err = %v, want error naming the file", name, err)
		}
	}
}

func TestLoadExpandsHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	c, err := loadString(t, `{"proxy_ca_file":"~/certs/ca.pem"}`)
	if err != nil || c.ProxyCAFile != filepath.Join(home, "certs", "ca.pem") {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestLoadMissing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "nope.json")
	c, err := Load(p, false)
	if err != nil || len(c.AWSProfiles) != 0 || c.Path != p {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{"aws_profiles":["a","b"]}`), 0o600)
	c, err := Load(p, false)
	if err != nil || !reflect.DeepEqual(c.AWSProfiles, []string{"a", "b"}) || c.Path != p {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestLoadProxyCAFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{"proxy_ca_file":"/x/ca.pem"}`), 0o600)
	c, err := Load(p, false)
	if err != nil || c.ProxyCAFile != "/x/ca.pem" {
		t.Fatalf("got %+v, %v", c, err)
	}
}

func TestLoadInvalid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{`), 0o600)
	if _, err := Load(p, false); err == nil {
		t.Fatal("want error")
	}
}

func TestLoadGitHub(t *testing.T) {
	c, err := loadString(t, `{"github":[
		{"match":"myorg/secret-repo","permissions":"read"},
		{"match":"my-org/*","permissions":"write"},
		{"match":"*/*","permissions":"read"},
		{"match":"A_bc/x*y.Z9","permissions":"read"}
	]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []GitHubRule{
		{Match: "myorg/secret-repo", Permissions: PermRead},
		{Match: "my-org/*", Permissions: PermWrite},
		{Match: "*/*", Permissions: PermRead},
		{Match: "A_bc/x*y.Z9", Permissions: PermRead},
	}
	if !c.HasGitHub || !reflect.DeepEqual(c.GitHub, want) {
		t.Fatalf("got %+v", c)
	}
}

func TestLoadGitHubMissingVsEmpty(t *testing.T) {
	c, err := loadString(t, `{"aws_profiles":["a"]}`)
	if err != nil || c.HasGitHub || len(c.GitHub) != 0 {
		t.Fatalf("missing: got %+v, %v", c, err)
	}
	c, err = loadString(t, `{"github":[]}`)
	if err != nil || !c.HasGitHub || len(c.GitHub) != 0 {
		t.Fatalf("empty: got %+v, %v", c, err)
	}
	c, err = Load(filepath.Join(t.TempDir(), "nope.json"), false)
	if err != nil || c.HasGitHub {
		t.Fatalf("no file: got %+v, %v", c, err)
	}
}

func TestLoadGitHubRejects(t *testing.T) {
	for name, tc := range map[string]struct{ body, msg string }{
		"null section":    {`{"github":null}`, "github"},
		"not a list":      {`{"github":{"match":"a/b","permissions":"read"}}`, "github"},
		"null rule":       {`{"github":[null]}`, "rule 1"},
		"rule not object": {`{"github":["a/b"]}`, "rule 1"},
		"unknown key":     {`{"github":[{"match":"a/b","permissions":"read","x":1}]}`, "rule 1"},
		"missing match":   {`{"github":[{"permissions":"read"}]}`, "missing match"},
		"missing perms":   {`{"github":[{"match":"a/b"}]}`, "missing permissions"},
		"null match":      {`{"github":[{"match":null,"permissions":"read"}]}`, "missing match"},
		"bad perm":        {`{"github":[{"match":"a/b","permissions":"admin"}]}`, "admin"},
		"perm case":       {`{"github":[{"match":"a/b","permissions":"Read"}]}`, "Read"},
		"empty perm":      {`{"github":[{"match":"a/b","permissions":""}]}`, "permissions"},
		"perm not string": {`{"github":[{"match":"a/b","permissions":1}]}`, "rule 1"},
		"second rule bad": {`{"github":[{"match":"a/b","permissions":"read"},{"match":"a","permissions":"read"}]}`, "rule 2"},
		"no slash":        {`{"github":[{"match":"repo","permissions":"read"}]}`, "owner/repo"},
		"two slashes":     {`{"github":[{"match":"a/b/c","permissions":"read"}]}`, "owner/repo"},
		"empty match":     {`{"github":[{"match":"","permissions":"read"}]}`, "owner/repo"},
		"empty owner":     {`{"github":[{"match":"/b","permissions":"read"}]}`, "empty part"},
		"empty repo":      {`{"github":[{"match":"a/","permissions":"read"}]}`, "empty part"},
		"space":           {`{"github":[{"match":"a/b c","permissions":"read"}]}`, "character"},
		"question mark":   {`{"github":[{"match":"a/b?","permissions":"read"}]}`, "character"},
		"non ascii":       {`{"github":[{"match":"a/é","permissions":"read"}]}`, "character"},
		"backslash":       {`{"github":[{"match":"a\\b/c","permissions":"read"}]}`, "character"},
		"owner dot":       {`{"github":[{"match":"a/b","permissions":"read"},{"match":"secret./*","permissions":"write"}]}`, "rule 2"},
		"owner inner dot": {`{"github":[{"match":"se.cret/b","permissions":"read"}]}`, "owner part"},
		"owner dot star":  {`{"github":[{"match":"*.*/b","permissions":"read"}]}`, "owner part"},
	} {
		_, err := loadString(t, tc.body)
		if err == nil || !strings.Contains(err.Error(), "config.json") || !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%s: err = %v, want error naming the file and %q", name, err, tc.msg)
		}
	}
}

func TestLoadRequired(t *testing.T) {
	p := filepath.Join(t.TempDir(), "nope.json")
	_, err := Load(p, true)
	if err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("missing: err = %v, want error naming %s", err, p)
	}
	d := t.TempDir()
	_, err = Load(d, true)
	if err == nil || !strings.Contains(err.Error(), d) {
		t.Fatalf("dir: err = %v, want error naming %s", err, d)
	}
	p = filepath.Join(t.TempDir(), "ok.json")
	os.WriteFile(p, []byte(`{"github":[]}`), 0o600)
	c, err := Load(p, true)
	if err != nil || !c.HasGitHub {
		t.Fatalf("existing: got %+v, %v", c, err)
	}
}

func TestLoadUnreadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read any file")
	}
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{}`), 0o000)
	for _, required := range []bool{false, true} {
		_, err := Load(p, required)
		if err == nil || !strings.Contains(err.Error(), p) {
			t.Errorf("required=%v: err = %v, want error naming %s", required, err, p)
		}
	}
}

func TestExpandPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"~/x/c.json":  filepath.Join(home, "x", "c.json"),
		"c.json":      filepath.Join(wd, "c.json"),
		"../c.json":   filepath.Join(filepath.Dir(wd), "c.json"),
		"/abs/c.json": "/abs/c.json",
		"~x/c.json":   filepath.Join(wd, "~x", "c.json"),
	} {
		got, err := ExpandPath(in)
		if err != nil || got != want {
			t.Errorf("%s: got %q, %v, want %q", in, got, err, want)
		}
	}
}

func TestLoadDuplicateKeys(t *testing.T) {
	for name, tc := range map[string]struct{ body, key string }{
		"top level":   {`{"proxy_ca_file":"/a","proxy_ca_file":"/b"}`, "proxy_ca_file"},
		"top case":    {`{"github":[],"GitHub":[]}`, "GitHub"},
		"rule":        {`{"github":[{"match":"a/b","permissions":"read","match":"c/d"}]}`, "match"},
		"rule case":   {`{"github":[{"match":"a/b","Match":"c/d","permissions":"read"}]}`, "Match"},
		"long s":      {`{"github":[{"match":"a/b","permissions":"read","permiſſions":"write"}]}`, "permiſſions"},
		"kelvin":      {`{"github":[{"match":"a/b","permissions":"read"}],"aws_profiles":[],"proxy_ca_file":"/a","Key":1,"key":2}`, "key"},
		"escaped key": {`{"github":[{"match":"a/b","\u006datch":"c/d","permissions":"read"}]}`, "match"},
		"second rule": {`{"github":[{"match":"a/b","permissions":"read"},{"match":"a/b","permissions":"read","PERMISSIONS":"write"}]}`, "PERMISSIONS"},
	} {
		_, err := loadString(t, tc.body)
		if err == nil || !strings.Contains(err.Error(), "config.json") || !strings.Contains(err.Error(), "duplicate key \""+tc.key+"\"") {
			t.Errorf("%s: err = %v, want duplicate key %q naming the file", name, err, tc.key)
		}
	}
}

func TestLoadKeyTextInValue(t *testing.T) {
	c, err := loadString(t, `{"proxy_ca_file":"/x/\"proxy_ca_file\":/match","github":[{"match":"a/b","permissions":"read"}],"aws_profiles":["match","permissions"]}`)
	if err != nil || len(c.GitHub) != 1 || c.ProxyCAFile != `/x/"proxy_ca_file":/match` {
		t.Fatalf("got %+v, %v", c, err)
	}
}
